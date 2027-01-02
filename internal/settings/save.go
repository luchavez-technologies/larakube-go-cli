package settings

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"regexp"
	"slices"
	"strings"
	"time"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/kubernetes"

	"github.com/luchavez-technologies/larakube-go-cli/internal/lifecycle"
	"github.com/luchavez-technologies/larakube-go-cli/internal/parts"
	"github.com/luchavez-technologies/larakube-go-cli/internal/registry"
	"github.com/luchavez-technologies/larakube-go-cli/internal/vault"
)

// Labels on what a save creates. The PHP LaraKube CLI writes the same ones.
const (
	managedBy = "luchtech.dev/managed-by"
	tool      = "luchtech.dev/tool"
	component = "luchtech.dev/component"
	instance  = "luchtech.dev/instance"
)

var validName = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]{0,127}$`)

// Changes is what to change about an app's settings. A setting it doesn't name stays as it is.
type Changes struct {
	// Set has the values that may be shown again.
	Set map[string]string `json:"set"`
	// Secret has the values to keep as secrets.
	Secret map[string]string `json:"secret"`
	// Unset names the settings to remove.
	Unset []string `json:"unset"`
}

// Names lists the settings the changes are about, without their values.
func (c Changes) Names() []string {
	return slices.Concat(slices.Sorted(maps.Keys(c.Set)), slices.Sorted(maps.Keys(c.Secret)), c.Unset)
}

// Check says why the changes can't be saved. It never repeats a value.
func (c Changes) Check() error {
	names := c.Names()
	if len(names) == 0 {
		return errors.New("there is nothing to change")
	}

	seen := map[string]bool{}
	for _, name := range names {
		if !validName.MatchString(name) {
			return fmt.Errorf("%q is not a setting name: use letters, numbers and underscores, and don't start with a number", name)
		}
		if seen[name] {
			return fmt.Errorf("%s is changed more than once", name)
		}
		seen[name] = true
		if strings.ContainsRune(c.Set[name]+c.Secret[name], 0) {
			return fmt.Errorf("the value of %s has a character that a setting can't hold", name)
		}
	}

	return nil
}

// Save stores the changes, makes every part of the app read them, and restarts it. A paused app stays paused and
// reads them when it is resumed. Stopped halfway, doing it again finishes it.
func Save(ctx context.Context, client kubernetes.Interface, app registry.App, changes Changes, timeout time.Duration, report lifecycle.Report) ([]lifecycle.Part, error) {
	if err := changes.Check(); err != nil {
		return nil, err
	}
	name, ok := storedAs(app)
	if !ok {
		return nil, ErrNoPackage
	}
	found, err := parts.Of(ctx, client, app)
	if err != nil {
		return nil, err
	}

	report("Saving %s", strings.Join(changes.Names(), ", "))
	if err := store(ctx, client, app, name, changes); err != nil {
		return nil, fmt.Errorf("save the settings: %w", err)
	}
	for _, part := range found {
		if err := wire(ctx, client, part, name); err != nil {
			return nil, fmt.Errorf("the settings were saved, but %s could not be told to read them: %w", part.ShortName(app), err)
		}
	}
	vaultErr := keepInVault(ctx, client, app, changes.Secret)

	done, err := lifecycle.Restart(ctx, client, app, timeout, report)
	switch {
	case errors.Is(err, lifecycle.ErrPaused):
		err = nil
	case err != nil:
		err = fmt.Errorf("the settings were saved, but the app did not restart: %w", err)
	}

	return done, errors.Join(err, vaultErr)
}

// store puts each value where it belongs. A setting lives in the ConfigMap or in the Secret. One that changes
// sides is written to the new one before it leaves the old one, so it is never missing.
func store(ctx context.Context, client kubernetes.Interface, app registry.App, name string, changes Changes) error {
	hidden, shown := map[string]any{}, map[string]any{}
	for key, value := range changes.Secret {
		hidden[key], shown[key] = []byte(value), nil
	}
	if err := patchSecret(ctx, client, app, name, hidden); err != nil {
		return err
	}

	gone := map[string]any{}
	for key, value := range changes.Set {
		shown[key], gone[key] = value, nil
	}
	for _, key := range changes.Unset {
		shown[key], gone[key] = nil, nil
	}
	if err := patchConfigMap(ctx, client, app, name, shown); err != nil {
		return err
	}

	return patchSecret(ctx, client, app, name, gone)
}

func patchSecret(ctx context.Context, client kubernetes.Interface, app registry.App, name string, data map[string]any) error {
	secrets := client.CoreV1().Secrets(app.Namespace)

	return change(data, func(patch []byte) error {
		_, err := secrets.Patch(ctx, name, types.MergePatchType, patch, metav1.PatchOptions{})

		return err
	}, func() error {
		values := map[string][]byte{}
		for key, value := range data {
			if value, ok := value.([]byte); ok {
				values[key] = value
			}
		}
		_, err := secrets.Create(ctx, &corev1.Secret{ObjectMeta: meta(app, name), Data: values}, metav1.CreateOptions{})

		return err
	})
}

func patchConfigMap(ctx context.Context, client kubernetes.Interface, app registry.App, name string, data map[string]any) error {
	configMaps := client.CoreV1().ConfigMaps(app.Namespace)

	return change(data, func(patch []byte) error {
		_, err := configMaps.Patch(ctx, name, types.MergePatchType, patch, metav1.PatchOptions{})

		return err
	}, func() error {
		values := map[string]string{}
		for key, value := range data {
			if value, ok := value.(string); ok {
				values[key] = value
			}
		}
		_, err := configMaps.Create(ctx, &corev1.ConfigMap{ObjectMeta: meta(app, name), Data: values}, metav1.CreateOptions{})

		return err
	})
}

// change patches an object's data, where nil removes a key. An object that isn't there is created, unless there
// is nothing to put in it.
func change(data map[string]any, patch func([]byte) error, create func() error) error {
	if len(data) == 0 {
		return nil
	}
	body, err := json.Marshal(map[string]any{"data": data})
	if err != nil {
		return err
	}

	err = patch(body)
	if !apierrors.IsNotFound(err) {
		return err
	}
	for _, value := range data {
		if value != nil {
			return create()
		}
	}

	return nil
}

func meta(app registry.App, name string) metav1.ObjectMeta {
	labels := map[string]string{
		managedBy: "larakube", tool: app.Name, component: strings.TrimSuffix(name, "-custom-"+app.Instance), instance: app.Instance,
	}

	return metav1.ObjectMeta{Namespace: app.Namespace, Name: name, Labels: labels}
}

// wire makes a part read the settings. Apps from a package do already. Either half may be missing.
func wire(ctx context.Context, client kubernetes.Interface, part parts.Part, name string) error {
	deployment, err := client.AppsV1().Deployments(part.Namespace).Get(ctx, part.Name, metav1.GetOptions{})
	if err != nil {
		return err
	}
	if len(deployment.Spec.Template.Spec.Containers) == 0 {
		return errors.New("it has no container")
	}
	container := deployment.Spec.Template.Spec.Containers[0]

	var configMap, secret bool
	for _, source := range container.EnvFrom {
		configMap = configMap || source.ConfigMapRef != nil && source.ConfigMapRef.Name == name
		secret = secret || source.SecretRef != nil && source.SecretRef.Name == name
	}
	if configMap && secret {
		return nil
	}

	optional, sources := true, slices.Clone(container.EnvFrom)
	reference := corev1.LocalObjectReference{Name: name}
	if !configMap {
		sources = append(sources, corev1.EnvFromSource{ConfigMapRef: &corev1.ConfigMapEnvSource{LocalObjectReference: reference, Optional: &optional}})
	}
	if !secret {
		sources = append(sources, corev1.EnvFromSource{SecretRef: &corev1.SecretEnvSource{LocalObjectReference: reference, Optional: &optional}})
	}
	patch, err := json.Marshal(map[string]any{"spec": map[string]any{"template": map[string]any{"spec": map[string]any{
		"containers": []any{map[string]any{"name": container.Name, "envFrom": sources}},
	}}}})
	if err != nil {
		return err
	}
	_, err = client.AppsV1().Deployments(part.Namespace).Patch(ctx, part.Name, types.StrategicMergePatchType, patch, metav1.PatchOptions{})

	return err
}

// keepInVault also stores the secrets in the server's vault, if it has one. A renter's stay in the rented space.
func keepInVault(ctx context.Context, client kubernetes.Interface, app registry.App, secrets map[string]string) error {
	if len(secrets) == 0 || strings.HasPrefix(app.Namespace, parts.RentedSpace) {
		return nil
	}

	server, err := vault.Open(ctx, client)
	if err == nil && server != nil {
		for _, key := range slices.Sorted(maps.Keys(secrets)) {
			if err = server.Put(ctx, "CUSTOM_"+app.Instance+"_"+key, secrets[key]); err != nil {
				break
			}
		}
	}
	if err != nil {
		return fmt.Errorf("the app has the new settings, but the server's vault does not have all of its secrets: %w", err)
	}

	return nil
}
