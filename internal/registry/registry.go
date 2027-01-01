// Package registry reads the list of apps installed on a server.
package registry

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sort"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes"
)

// Where the list is kept. The PHP LaraKube CLI, LaraKube Desktop and LaraKube Cloud rely on these names.
const (
	Namespace  = "larakube-shared"
	ObjectName = "larakube-tools-registry"
	secretKey  = "registry.json"
)

// ErrAccessRefused means the server turned the caller away, which is not the same as having no apps.
var ErrAccessRefused = errors.New("the server refused this access")

// App is one installed app.
type App struct {
	Name      string   `json:"tool"`
	Instance  string   `json:"instance"`
	Host      string   `json:"host"`
	Aliases   []string `json:"aliases,omitempty"`
	Namespace string   `json:"namespace,omitempty"`
	Version   string   `json:"app_version,omitempty"`
}

// List returns the installed apps, ordered by name and then address. A server without a list has no apps.
func List(ctx context.Context, client kubernetes.Interface) ([]App, error) {
	secret, err := client.CoreV1().Secrets(Namespace).Get(ctx, ObjectName, metav1.GetOptions{})
	switch {
	case apierrors.IsNotFound(err):
		return []App{}, nil
	case apierrors.IsUnauthorized(err), apierrors.IsForbidden(err):
		return nil, fmt.Errorf("%w: %w", ErrAccessRefused, err)
	case err != nil:
		return nil, fmt.Errorf("read the list of apps: %w", err)
	}

	raw := secret.Data[secretKey]
	if len(raw) == 0 {
		return []App{}, nil
	}

	apps := []App{}
	if err := json.Unmarshal(raw, &apps); err != nil {
		return nil, fmt.Errorf("decode the list of apps: %w", err)
	}

	sort.SliceStable(apps, func(i, j int) bool {
		if apps[i].Name != apps[j].Name {
			return apps[i].Name < apps[j].Name
		}

		return apps[i].Host < apps[j].Host
	})

	return apps, nil
}
