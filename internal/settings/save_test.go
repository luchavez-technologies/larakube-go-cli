package settings_test

import (
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/kubernetes/fake"
	corev1client "k8s.io/client-go/kubernetes/typed/core/v1"
	"k8s.io/client-go/rest"
	k8stesting "k8s.io/client-go/testing"

	"github.com/luchavez-technologies/larakube-go-cli/internal/lifecycle"
	"github.com/luchavez-technologies/larakube-go-cli/internal/registry"
	"github.com/luchavez-technologies/larakube-go-cli/internal/settings"
)

const stored = "web-custom-blog-example-com"

func quiet(string, ...any) {}

func secret(namespace, name string, data map[string]string) *corev1.Secret {
	object := &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Namespace: namespace, Name: name}, Data: map[string][]byte{}}
	for key, value := range data {
		object.Data[key] = []byte(value)
	}

	return object
}

func web(copies int32, sources ...corev1.EnvFromSource) *appsv1.Deployment {
	return &appsv1.Deployment{
		ObjectMeta: metav1.ObjectMeta{Namespace: "mine", Name: "web-blog-example-com"},
		Spec: appsv1.DeploymentSpec{Replicas: &copies, Template: corev1.PodTemplateSpec{Spec: corev1.PodSpec{
			Containers: []corev1.Container{{Name: "app", Image: "example/blog", EnvFrom: sources}, {Name: "helper"}},
		}}},
		Status: appsv1.DeploymentStatus{Replicas: copies, UpdatedReplicas: copies, AvailableReplicas: copies},
	}
}

func save(t *testing.T, client kubernetes.Interface, app registry.App, changes settings.Changes) ([]lifecycle.Part, error) {
	t.Helper()

	return settings.Save(t.Context(), client, app, changes, time.Minute, quiet)
}

// kept writes down where each value is, in the ConfigMap or in the Secret.
func kept(t *testing.T, client kubernetes.Interface) string {
	t.Helper()

	var all []string
	plain, err := client.CoreV1().ConfigMaps("mine").Get(t.Context(), stored, metav1.GetOptions{})
	if err != nil && !apierrors.IsNotFound(err) {
		t.Fatal(err)
	}
	for _, key := range slices.Sorted(maps.Keys(plain.Data)) {
		all = append(all, key+"="+plain.Data[key])
	}
	hidden, err := client.CoreV1().Secrets("mine").Get(t.Context(), stored, metav1.GetOptions{})
	if err != nil && !apierrors.IsNotFound(err) {
		t.Fatal(err)
	}
	for _, key := range slices.Sorted(maps.Keys(hidden.Data)) {
		all = append(all, "secret "+key+"="+string(hidden.Data[key]))
	}

	return strings.Join(all, ", ")
}

func TestSave(t *testing.T) {
	t.Parallel()

	tests := map[string]struct {
		before  []runtime.Object
		changes settings.Changes
		want    string
	}{
		"the first ones": {
			changes: settings.Changes{Set: map[string]string{"A": "one"}, Secret: map[string]string{"B": "two"}},
			want:    "A=one, secret B=two",
		},
		"others stay as they are": {
			before:  []runtime.Object{configMap(stored, map[string]string{"A": "one", "C": "three"}), secret("mine", stored, map[string]string{"B": "two"})},
			changes: settings.Changes{Set: map[string]string{"A": ""}},
			want:    "A=, C=three, secret B=two",
		},
		"one becomes a secret and one stops being one": {
			before:  []runtime.Object{configMap(stored, map[string]string{"A": "one"}), secret("mine", stored, map[string]string{"B": "two"})},
			changes: settings.Changes{Set: map[string]string{"B": "shown"}, Secret: map[string]string{"A": "hidden"}},
			want:    "B=shown, secret A=hidden",
		},
		"one of each is removed": {
			before:  []runtime.Object{configMap(stored, map[string]string{"A": "one", "C": "three"}), secret("mine", stored, map[string]string{"B": "two"})},
			changes: settings.Changes{Unset: []string{"A", "B", "NEVER_SET"}},
			want:    "C=three",
		},
		"removing from an app without settings": {changes: settings.Changes{Unset: []string{"A"}}},
	}

	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			client := fake.NewClientset(append(tt.before, record("name: blog\n"), web(1))...)
			// A second time is the same as once.
			for range 2 {
				done, err := save(t, client, blog(), tt.changes)
				if err != nil {
					t.Fatal(err)
				}
				if len(done) != 1 || done[0].Change != lifecycle.Restarted {
					t.Errorf("Save() = %v, want the app restarted", done)
				}
				if got := kept(t, client); got != tt.want {
					t.Errorf("kept %q, want %q", got, tt.want)
				}
			}
		})
	}
}

// Whatever a save is stopped at, a setting that changes sides is still somewhere.
func TestSaveNeverLosesASettingThatChangesSides(t *testing.T) {
	t.Parallel()

	for stop := range 4 {
		client := fake.NewClientset(record("name: blog\n"), web(1),
			configMap(stored, map[string]string{"A": "one"}), secret("mine", stored, map[string]string{"B": "two"}))
		calls := 0
		client.PrependReactor("patch", "*", func(k8stesting.Action) (bool, runtime.Object, error) {
			calls++

			return calls > stop, nil, apierrors.NewServiceUnavailable("gone")
		})

		if _, err := save(t, client, blog(), settings.Changes{Set: map[string]string{"B": "new"}, Secret: map[string]string{"A": "new"}}); err == nil {
			t.Errorf("stopped at %d: no error", stop)
		}
		if got := kept(t, client); !strings.Contains(got, "A=") || !strings.Contains(got, "B=") {
			t.Errorf("stopped at %d: only %q is left", stop, got)
		}
	}
}

func TestSaveMakesTheAppReadItsSettings(t *testing.T) {
	t.Parallel()

	other := corev1.EnvFromSource{ConfigMapRef: &corev1.ConfigMapEnvSource{LocalObjectReference: corev1.LocalObjectReference{Name: "web-config"}}}
	client := fake.NewClientset(record("name: blog\n"), web(0, other))

	// It is paused, and stays that way.
	done, err := save(t, client, blog(), settings.Changes{Set: map[string]string{"A": "one"}})
	if err != nil {
		t.Fatal(err)
	}
	if len(done) != 1 || done[0].Change != lifecycle.Unchanged {
		t.Errorf("Save() = %v, want the app left paused", done)
	}

	found, err := client.AppsV1().Deployments("mine").Get(t.Context(), "web-blog-example-com", metav1.GetOptions{})
	if err != nil {
		t.Fatal(err)
	}
	containers := found.Spec.Template.Spec.Containers
	if len(containers) != 2 || containers[0].Image != "example/blog" || len(containers[1].EnvFrom) != 0 {
		t.Fatalf("the containers are now %v", containers)
	}
	from := containers[0].EnvFrom
	if len(from) != 3 || from[0].ConfigMapRef.Name != "web-config" || from[1].ConfigMapRef.Name != stored || from[2].SecretRef.Name != stored || !*from[2].SecretRef.Optional {
		t.Errorf("the app reads %v", from)
	}

	object, err := client.CoreV1().ConfigMaps("mine").Get(t.Context(), stored, metav1.GetOptions{})
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]string{
		"luchtech.dev/managed-by": "larakube", "luchtech.dev/tool": "blog",
		"luchtech.dev/component": "web", "luchtech.dev/instance": "blog-example-com",
	}
	if !maps.Equal(object.Labels, want) {
		t.Errorf("labels are %v", object.Labels)
	}
}

func TestSaveRefusesBadChangesBeforeItTouchesAnything(t *testing.T) {
	t.Parallel()

	for want, changes := range map[string]settings.Changes{
		"nothing to change":        {},
		"not a setting name":       {Set: map[string]string{"9LIVES": "hunter2"}},
		"changed more than once":   {Set: map[string]string{"A": "hunter2"}, Unset: []string{"A"}},
		"a setting can't hold":     {Secret: map[string]string{"A": "hunter2\x00"}},
		"was not installed from a": {Set: map[string]string{"A": "hunter2"}},
	} {
		app := blog()
		if strings.HasPrefix(want, "was not") {
			app.Record = ""
		}
		client := fake.NewClientset(web(1))
		_, err := save(t, client, app, changes)
		if err == nil || !strings.Contains(err.Error(), want) || strings.Contains(err.Error(), "hunter2") {
			t.Errorf("error is %v, want %q and no value", err, want)
		}
		if len(client.Actions()) != 0 {
			t.Errorf("%s: it still asked the server for %v", want, client.Actions())
		}
	}
}

// withVault answers what goes to a server's vault, and lets a made-up server do the rest.
type withVault struct {
	*fake.Clientset
	requests rest.Interface
}

func (c withVault) CoreV1() corev1client.CoreV1Interface {
	return core{c.Clientset.CoreV1(), c.requests}
}

type core struct {
	corev1client.CoreV1Interface
	requests rest.Interface
}

func (c core) RESTClient() rest.Interface { return c.requests }

func TestSaveKeepsSecretsInTheServersVault(t *testing.T) {
	t.Parallel()

	const vaultOf = `[{"tool":"openbao","instance":"main","namespace":"larakube-secrets"}]`

	for name, tt := range map[string]struct {
		namespace, registry, credentials string
		code                             int
		want, err                        string
	}{
		"an older vault":              {"mine", vaultOf, "openbao-secrets-main", 200, "B=two C=three", ""},
		"a newer vault":               {"mine", vaultOf, "openbao-credentials-main", 200, "B=two C=three", ""},
		"a vault that was not set up": {"mine", vaultOf, "something-else", 200, "", ""},
		"no vault":                    {"mine", `[]`, "openbao-secrets-main", 200, "", ""},
		"someone's own vault":         {"mine", strings.Replace(vaultOf, "larakube-secrets", "larakube-guest-b", 1), "openbao-secrets-main", 200, "", ""},
		"a renter's app":              {"larakube-guest-a", vaultOf, "openbao-secrets-main", 200, "", ""},
		"a locked vault":              {"mine", vaultOf, "openbao-secrets-main", 503, "", "does not have all of its secrets: the vault is locked or not running"},
		"a vault that refuses":        {"mine", vaultOf, "openbao-secrets-main", 403, "", "refused it with code 403"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			var (
				lock sync.Mutex
				got  []string
			)
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				body, _ := io.ReadAll(r.Body)
				lock.Lock()
				defer lock.Unlock()
				key, ok := strings.CutPrefix(r.URL.Path, "/api/v1/namespaces/larakube-secrets/services/openbao-main:8200/proxy/v1/secret/data/production/CUSTOM_blog-example-com_")
				value := strings.TrimSuffix(strings.TrimPrefix(string(body), `{"data":{"value":"`), `"}}`)
				if !ok || r.Method != http.MethodPost || r.Header.Get("X-Vault-Token") != "the-key" {
					t.Errorf("%s %s", r.Method, r.URL.Path)
				}
				w.WriteHeader(tt.code)
				// A vault that repeats the value must not get it into an error.
				_, _ = fmt.Fprintf(w, `{"errors":[%q]}`, value)
				if tt.code == http.StatusOK {
					got = append(got, key+"="+value)
				}
			}))
			defer server.Close()
			requests, err := kubernetes.NewForConfig(&rest.Config{Host: server.URL})
			if err != nil {
				t.Fatal(err)
			}

			app := blog()
			app.Namespace = tt.namespace
			objects := []runtime.Object{record("name: blog\n"), web(1)}
			for _, object := range objects {
				object.(metav1.Object).SetNamespace(tt.namespace)
			}
			client := withVault{fake.NewClientset(append(objects,
				secret(registry.Namespace, registry.ObjectName, map[string]string{"registry.json": tt.registry}),
				secret("larakube-secrets", tt.credentials, map[string]string{"root-token": "the-key"}))...), requests.CoreV1().RESTClient()}

			done, err := save(t, client, app, settings.Changes{Set: map[string]string{"A": "one"}, Secret: map[string]string{"C": "three", "B": "two"}})
			if tt.err == "" && err != nil || tt.err != "" && (err == nil || !strings.Contains(err.Error(), tt.err)) {
				t.Errorf("error is %v, want %q", err, tt.err)
			}
			if err != nil && strings.Contains(err.Error(), "two") {
				t.Errorf("the error repeats a value: %v", err)
			}
			if len(done) != 1 || done[0].Change != lifecycle.Restarted {
				t.Errorf("Save() = %v, want the app restarted all the same", done)
			}
			if got := strings.Join(got, " "); got != tt.want {
				t.Errorf("the vault got %q, want %q", got, tt.want)
			}
		})
	}
}
