// Package record keeps what is known about an installed app beside the app itself: the package it was
// installed from, the owner's answers, and everything its install created.
package record

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"strings"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes"

	"github.com/luchavez-technologies/larakube-go-cli/internal/appspec"
)

// The keys of the ConfigMap. The LaraKube CLI and LaraKube Cloud read the same ones.
const (
	packageKey   = "spec.yaml"
	manifestsKey = "manifests.json"
	detailsKey   = "meta.json"
)

// Ref names one object an install created.
type Ref struct {
	Kind      string `json:"kind"`
	Name      string `json:"name"`
	Namespace string `json:"namespace"`
}

// Details is what was decided when the app was installed or last updated.
type Details struct {
	Version  string         `json:"version"`
	Inputs   map[string]any `json:"inputs"`
	Bindings map[string]any `json:"bindings"`
	// ClusterType is "vps" or "managed", and Provider the company that runs a managed one.
	ClusterType string   `json:"clusterType"`
	Provider    *string  `json:"cloudProvider"`
	Aliases     []string `json:"aliasHosts"`
	Applied     []Ref    `json:"appliedResources"`
	// DeploysFrom is "ci" when the owner's own pipeline updates the app.
	DeploysFrom string `json:"deploys_from,omitempty"`
	// Limits is the owner's, by part, and PackageLimits the package's own for the same parts.
	Limits        map[string]Limit `json:"limits,omitempty"`
	PackageLimits map[string]Limit `json:"package_limits,omitempty"`
}

// Limit is the most memory and processor time a part may use.
type Limit struct {
	Memory string `json:"memory,omitempty"`
	CPU    string `json:"cpu,omitempty"`
}

// Name is the ConfigMap with an install's record.
func Name(spec *appspec.Spec, instance string) string {
	return spec.TokenName("app-spec", instance, "")
}

// Load returns the package an app was installed from and its details. An app without a record gives nil for
// both, which is how an app that isn't installed looks.
func Load(ctx context.Context, client kubernetes.Interface, namespace, name string) (*appspec.Spec, *Details, error) {
	kept, err := client.CoreV1().ConfigMaps(namespace).Get(ctx, name, metav1.GetOptions{})
	if apierrors.IsNotFound(err) || err == nil && kept.Data[packageKey] == "" {
		return nil, nil, nil
	}
	if err != nil {
		return nil, nil, fmt.Errorf("read the app's record: %w", err)
	}

	files := map[string]string{}
	if err := decode(kept.Data[manifestsKey], &files); err != nil {
		return nil, nil, fmt.Errorf("read the files in the app's record: %w", err)
	}
	files["app.yaml"] = kept.Data[packageKey]
	spec, err := appspec.FromFiles(files)
	if err != nil {
		return nil, nil, fmt.Errorf("read the package in the app's record: %w", err)
	}
	details := &Details{}
	if err := decode(kept.Data[detailsKey], details); err != nil {
		return nil, nil, fmt.Errorf("read the details in the app's record: %w", err)
	}

	return spec, details, nil
}

// Save keeps an app's package and details. Answers the package calls secret are left out.
func Save(ctx context.Context, client kubernetes.Interface, namespace, instance string, labels map[string]string, spec *appspec.Spec, details Details) error {
	details.Inputs = maps.Clone(details.Inputs)
	if details.Inputs == nil {
		details.Inputs = map[string]any{}
	}
	for _, key := range spec.SecretInputs() {
		delete(details.Inputs, key)
	}
	app, manifests, err := spec.Files()
	if err != nil {
		return fmt.Errorf("read the package: %w", err)
	}
	data := map[string]string{packageKey: app}
	for key, value := range map[string]any{detailsKey: details, manifestsKey: manifests} {
		raw, err := json.Marshal(value)
		if err != nil {
			return fmt.Errorf("write the app's record: %w", err)
		}
		data[key] = string(raw)
	}

	wanted := &corev1.ConfigMap{ObjectMeta: metav1.ObjectMeta{Name: Name(spec, instance), Namespace: namespace, Labels: labels}, Data: data}
	_, err = client.CoreV1().ConfigMaps(namespace).Update(ctx, wanted, metav1.UpdateOptions{})
	if apierrors.IsNotFound(err) {
		_, err = client.CoreV1().ConfigMaps(namespace).Create(ctx, wanted, metav1.CreateOptions{})
	}
	if err != nil {
		return fmt.Errorf("keep the app's record: %w", err)
	}

	return nil
}

// Created names every object in a list, as the record keeps them.
func Created(objects []map[string]any, namespace string) []Ref {
	refs := []Ref{}
	for _, object := range objects {
		ref := Ref{appspec.String(object["kind"]), appspec.String(object, "metadata", "name"), appspec.String(object, "metadata", "namespace")}
		if ref.Kind == "" || ref.Name == "" {
			continue
		}
		if ref.Namespace == "" {
			ref.Namespace = namespace
		}
		refs = append(refs, ref)
	}

	return refs
}

// Leftovers is what the last install created and this one didn't. Only kinds that hold no data are ever
// returned: a volume or a Secret outlives the version that made it.
func Leftovers(before, now []Ref) []Ref {
	replaceable := []string{"Deployment", "StatefulSet", "Service", "Ingress", "ConfigMap", "Job", "Middleware"}
	var left []Ref
	for _, ref := range before {
		if slices.Contains(replaceable, ref.Kind) && !slices.Contains(now, ref) {
			left = append(left, ref)
		}
	}

	return left
}

// decode reads JSON in which PHP wrote an empty mapping as a list.
func decode(text string, into any) error {
	if text == "" {
		return nil
	}
	var value any
	decoder := json.NewDecoder(strings.NewReader(text))
	decoder.UseNumber()
	if err := decoder.Decode(&value); err != nil {
		return err
	}
	fields, ok := value.(map[string]any)
	if !ok {
		return nil
	}
	for _, key := range []string{"inputs", "bindings", "limits", "package_limits"} {
		if list, ok := fields[key].([]any); ok && len(list) == 0 {
			delete(fields, key)
		}
	}
	raw, err := json.Marshal(fields)
	if err != nil {
		return err
	}

	return json.Unmarshal(raw, into)
}
