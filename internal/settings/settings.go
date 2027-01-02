// Package settings reads and changes the values an app's owner added to it. The app gets them as environment variables.
package settings

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes"
	"sigs.k8s.io/yaml"

	"github.com/luchavez-technologies/larakube-go-cli/internal/registry"
)

// ErrNoPackage means the app has no record of what it was made from, so where its settings are isn't known.
var ErrNoPackage = errors.New("this app was not installed from a package, so it has no settings of its own")

// Setting is one value the owner added.
type Setting struct {
	Name string `json:"name"`
	// Secret means it is kept as a secret. Its value is never read out.
	Secret bool `json:"secret"`
	// Value is missing for a secret, and when values weren't asked for.
	Value *string `json:"value"`
}

// Offer is a setting the app itself suggests.
type Offer struct {
	Key     string `json:"key"`
	Label   string `json:"label"`
	Help    string `json:"help"`
	Default scalar `json:"default"`
}

// Settings is what the owner set, and what the app suggests.
type Settings struct {
	Settings []Setting `json:"settings"`
	Offered  []Offer   `json:"offered"`
}

// scalar is a text, number or yes/no, kept as it was written.
type scalar string

// UnmarshalJSON takes any single value.
func (s *scalar) UnmarshalJSON(raw []byte) error {
	var text string
	if err := json.Unmarshal(raw, &text); err == nil {
		*s = scalar(text)

		return nil
	}
	if strings.ContainsAny(string(raw), "{[") {
		return errors.New("a setting's default is not a single value")
	}
	*s = scalar(raw)

	return nil
}

// Read reads an app's settings. Values are left out unless values is true, and a secret's always is.
func Read(ctx context.Context, client kubernetes.Interface, app registry.App, values bool) (Settings, error) {
	result := Settings{Settings: []Setting{}, Offered: []Offer{}}

	name, ok := storedAs(app)
	if !ok {
		return result, ErrNoPackage
	}
	record, err := client.CoreV1().ConfigMaps(app.Namespace).Get(ctx, app.Record, metav1.GetOptions{})
	if apierrors.IsNotFound(err) {
		return result, ErrNoPackage
	}
	if err != nil {
		return result, fmt.Errorf("read what the app was made from: %w", err)
	}
	var definition struct {
		Settings []Offer `json:"settings"`
	}
	if err := yaml.Unmarshal([]byte(record.Data["spec.yaml"]), &definition); err != nil {
		return result, fmt.Errorf("decode what the app was made from: %w", err)
	}
	for _, offer := range definition.Settings {
		if offer.Label == "" {
			offer.Label = offer.Key
		}
		result.Offered = append(result.Offered, offer)
	}

	found := map[string]Setting{}
	plain, err := client.CoreV1().ConfigMaps(app.Namespace).Get(ctx, name, metav1.GetOptions{})
	if err != nil && !apierrors.IsNotFound(err) {
		return result, fmt.Errorf("read the app's settings: %w", err)
	}
	if err == nil {
		for key, value := range plain.Data {
			found[key] = Setting{Name: key}
			if values {
				found[key] = Setting{Name: key, Value: &value}
			}
		}
	}
	secret, err := client.CoreV1().Secrets(app.Namespace).Get(ctx, name, metav1.GetOptions{})
	if err != nil && !apierrors.IsNotFound(err) {
		return result, fmt.Errorf("read the app's settings: %w", err)
	}
	if err == nil {
		// A name in both places is a secret: the app reads that one.
		for key := range secret.Data {
			found[key] = Setting{Name: key, Secret: true}
		}
	}
	for _, setting := range found {
		result.Settings = append(result.Settings, setting)
	}
	slices.SortFunc(result.Settings, func(a, b Setting) int { return strings.Compare(a.Name, b.Name) })

	return result, nil
}

// storedAs names the ConfigMap and the Secret that hold an app's settings. They are named after the same
// component as the app's record: web-app-spec-blog and web-custom-blog.
func storedAs(app registry.App) (string, bool) {
	component, ok := strings.CutSuffix(app.Record, "-app-spec-"+app.Instance)
	if !ok || component == "" || app.Instance == "" {
		return "", false
	}

	return component + "-custom-" + app.Instance, true
}
