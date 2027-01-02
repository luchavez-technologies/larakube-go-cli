// Package registry reads and changes the list of apps installed on a server.
package registry

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"sort"
	"strings"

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
	// Record names the ConfigMap in the app's namespace that says what its install created.
	Record string `json:"spec_configmap,omitempty"`
}

// Label is what a person knows the app by: its address, or its name when it has none.
func (a App) Label() string {
	if a.Host != "" {
		return a.Host
	}

	return a.Name
}

// Find returns the app at an address. The app's name works too, while only one app has it.
func Find(apps []App, wanted string) (App, error) {
	wanted = normalize(wanted)

	var named []App
	for _, app := range apps {
		if app.Host != "" && app.Host == wanted || slices.Contains(app.Aliases, wanted) {
			return app, nil
		}
		if app.Name == wanted {
			named = append(named, app)
		}
	}

	switch len(named) {
	case 0:
		return App{}, fmt.Errorf("no app is installed at %q", wanted)
	case 1:
		return named[0], nil
	default:
		return App{}, fmt.Errorf("%d apps are named %q: use the address instead", len(named), wanted)
	}
}

// normalize turns what people paste, such as https://Git.example.com/login, into a bare address.
func normalize(address string) string {
	address = strings.ToLower(strings.TrimSpace(address))
	if _, rest, found := strings.Cut(address, "://"); found {
		address = rest
	}
	address, _, _ = strings.Cut(address, "/")

	return address
}

// List returns the installed apps, ordered by name and then address. A server without a list has no apps.
// With a namespace it leaves out every app outside it, so a renter's request can't reach another renter's app.
func List(ctx context.Context, client kubernetes.Interface, namespace string) ([]App, error) {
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

	if namespace != "" {
		apps = slices.DeleteFunc(apps, func(app App) bool { return app.Namespace != namespace })
	}

	sort.SliceStable(apps, func(i, j int) bool {
		if apps[i].Name != apps[j].Name {
			return apps[i].Name < apps[j].Name
		}

		return apps[i].Host < apps[j].Host
	})

	return apps, nil
}
