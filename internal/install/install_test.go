package install_test

import (
	"encoding/json"
	"errors"
	"net/http"
	"slices"
	"strings"
	"testing"
	"testing/synctest"

	appsv1 "k8s.io/api/apps/v1"
	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	networkingv1 "k8s.io/api/networking/v1"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	dynamicfake "k8s.io/client-go/dynamic/fake"
	"k8s.io/client-go/kubernetes/fake"
	"k8s.io/client-go/kubernetes/scheme"
	clienttesting "k8s.io/client-go/testing"

	"github.com/luchavez-technologies/larakube-go-cli/internal/appspec"
	"github.com/luchavez-technologies/larakube-go-cli/internal/install"
	"github.com/luchavez-technologies/larakube-go-cli/internal/record"
	"github.com/luchavez-technologies/larakube-go-cli/internal/registry"
	"github.com/luchavez-technologies/larakube-go-cli/internal/render"
)

const (
	blog = `
name: Blog
slug: blog
version: 1.0.0
app_version: "7.2"
namespace: apps
inputs: [{key: theme, default: light}]
secrets: [{name: admin-password, kind: password}]
components: [{name: blog}]
hosts: [{prefix: blog, port: 80}]
manifests: [{file: manifests/web.yaml}]
setup: [{name: First user, method: POST, path: /users}]
`
	web = `
apiVersion: apps/v1
kind: Deployment
metadata: {name: "${name}"}
spec:
  selector: {matchLabels: {app: blog}}
  template:
    metadata: {labels: {app: blog}}
    spec:
      containers: [{name: app, image: "example.com/blog:1", resources: {limits: {memory: 256Mi}}}]
---
apiVersion: v1
kind: ConfigMap
metadata: {name: "extra-${instance}"}
data: {theme: "${input:theme}"}
`
)

// server is a made-up one that keeps what was applied to it, and what was deleted.
type server struct {
	install.Server

	applied map[string]map[string]any
	deleted []string
}

func newServer(objects ...runtime.Object) *server {
	kinds := meta.NewDefaultRESTMapper(nil)
	for _, kind := range []schema.GroupVersionKind{
		{Version: "v1", Kind: "ConfigMap"},
		{Version: "v1", Kind: "Service"},
		{Group: "batch", Version: "v1", Kind: "Job"},
		{Group: "apps", Version: "v1", Kind: "Deployment"},
		{Group: "networking.k8s.io", Version: "v1", Kind: "Ingress"},
	} {
		kinds.Add(kind, meta.RESTScopeNamespace)
	}
	// The setup is done as soon as anybody looks.
	done := &batchv1.Job{ObjectMeta: metav1.ObjectMeta{Name: "blog-setup-main", Namespace: "apps"}, Status: batchv1.JobStatus{Succeeded: 1}}
	dynamic := dynamicfake.NewSimpleDynamicClient(scheme.Scheme)
	s := &server{applied: map[string]map[string]any{}, Server: install.Server{
		Client: fake.NewClientset(append(objects, done)...), Objects: dynamic, Kinds: kinds, HTTP: http.DefaultClient,
	}}
	dynamic.PrependReactor("patch", "*", func(action clienttesting.Action) (bool, runtime.Object, error) {
		patch, ok := action.(clienttesting.PatchActionImpl)
		if !ok {
			return true, nil, errors.New("not a patch")
		}
		var object map[string]any
		if err := json.Unmarshal(patch.Patch, &object); err != nil {
			return true, nil, err
		}
		if len(patch.PatchOptions.DryRun) == 0 {
			s.applied[appspec.String(object["kind"])+" "+patch.Name] = object
		}

		return true, &unstructured.Unstructured{}, nil
	})
	dynamic.PrependReactor("delete", "*", func(action clienttesting.Action) (bool, runtime.Object, error) {
		if gone, ok := action.(clienttesting.DeleteAction); ok {
			s.deleted = append(s.deleted, gone.GetName())
		}

		return true, nil, nil
	})

	return s
}

func pack(t *testing.T, app, manifests string) *appspec.Spec {
	t.Helper()
	spec, err := appspec.FromFiles(map[string]string{"app.yaml": app, "manifests/web.yaml": manifests})
	if err != nil {
		t.Fatal(err)
	}

	return spec
}

func quiet(string, ...any) {}

func main() render.Install { return render.Install{Host: "blog.example.com", Instance: "main"} }

func TestInstallThenUpdate(t *testing.T) {
	t.Parallel()
	s := newServer()
	first := main()
	first.Inputs = map[string]any{"theme": "dark"}
	first.Aliases = []string{" WWW.example.com ", "blog.example.com", "www.example.com"}
	first.Limits = map[string]render.Limit{"blog/app": {Memory: "512Mi"}}
	app, err := s.Run(t.Context(), pack(t, blog, web), first, quiet)
	if err != nil {
		t.Fatal(err)
	}
	if app.Namespace != "apps" || app.Version != "7.2" || !slices.Equal(app.Aliases, []string{"www.example.com"}) {
		t.Errorf("app = %+v", app)
	}
	login := s.secret(t, "blog-credentials-main")
	if len(login) < 8 {
		t.Error("the app got no password")
	}
	if got := appspec.String(s.applied["ConfigMap extra-main"], "data", "theme"); got != "dark" {
		t.Errorf("theme = %q", got)
	}

	// The new version has one part less and another answer. Nothing else is said, so the rest stays.
	deployment, _, _ := strings.Cut(web, "---")
	_, err = s.Run(t.Context(), pack(t, strings.Replace(blog, "version: 1.0.0", "version: 1.1.0", 1), deployment), main(), quiet)
	if err != nil {
		t.Fatal(err)
	}
	if s.secret(t, "blog-credentials-main") != login {
		t.Error("the password changed")
	}
	if !slices.Contains(s.deleted, "extra-main") || slices.Contains(s.deleted, "blog-main") {
		t.Errorf("deleted = %v", s.deleted)
	}
	_, details, err := record.Load(t.Context(), s.Client, "apps", app.Record)
	if err != nil || details == nil {
		t.Fatalf("record = %v, err = %v", details, err)
	}
	if details.Version != "1.1.0" || details.Inputs["theme"] != "dark" || !slices.Equal(details.Aliases, []string{"www.example.com"}) ||
		details.Limits["blog/app"].Memory != "512Mi" || details.PackageLimits["blog/app"].Memory != "256Mi" {
		t.Errorf("record = %+v", details)
	}
	apps, err := registry.List(t.Context(), s.Client, "")
	if err != nil || len(apps) != 1 || apps[0].Host != "blog.example.com" {
		t.Errorf("list = %v, err = %v", apps, err)
	}
}

func (s *server) secret(t *testing.T, name string) string {
	t.Helper()
	secret, err := s.Client.CoreV1().Secrets("apps").Get(t.Context(), name, metav1.GetOptions{})
	if err != nil {
		t.Fatal(err)
	}

	return string(secret.Data["admin-password"])
}

// Nothing may be made when an app can't be installed.
func TestStopsBeforeAnythingIsMade(t *testing.T) {
	t.Parallel()
	taken := &networkingv1.Ingress{
		ObjectMeta: metav1.ObjectMeta{Name: "shop", Namespace: "shop"},
		Spec:       networkingv1.IngressSpec{Rules: []networkingv1.IngressRule{{Host: "blog.example.com"}}},
	}
	many := main()
	many.Aliases = []string{"a.example.com", "b.example.com", "c.example.com", "d.example.com", "e.example.com", "f.example.com"}
	for name, test := range map[string]struct {
		app    string
		wanted render.Install
		there  []runtime.Object
		want   string
		err    error
	}{
		"an address in use":    {blog, main(), []runtime.Object{taken}, "already used by shop/shop", nil},
		"no address":           {blog, render.Install{Instance: "main"}, nil, "needs an address", nil},
		"too many addresses":   {blog, many, nil, "5 extra addresses", nil},
		"other apps use it":    {blog + "provides: {oidc_provider: {}}\n", main(), nil, "other apps use it", install.ErrNotYet},
		"it needs sign-in":     {blog + "wiring: {oidc: {required: true}}\n", main(), nil, "sign-in", install.ErrNotYet},
		"it needs another app": {blog + "requires: {app: [{provides: jmap, hard: true}]}\n", main(), nil, "another app", install.ErrNotYet},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			s := newServer(test.there...)
			_, err := s.Run(t.Context(), pack(t, test.app, web), test.wanted, quiet)
			if err == nil || !strings.Contains(err.Error(), test.want) || test.err != nil && !errors.Is(err, test.err) {
				t.Errorf("err = %v, want %q", err, test.want)
			}
			spaces, listErr := s.Client.CoreV1().Namespaces().List(t.Context(), metav1.ListOptions{})
			if listErr != nil || len(spaces.Items) > 0 || len(s.applied) > 0 {
				t.Errorf("made %v and %v, err = %v", spaces.Items, s.applied, listErr)
			}
		})
	}
}

func TestKeepsAnOwnersSettings(t *testing.T) {
	t.Parallel()
	s := newServer(&corev1.ConfigMap{ObjectMeta: metav1.ObjectMeta{Name: "blog-custom-main", Namespace: "apps"}, Data: map[string]string{"LANG": "fil"}})
	if _, err := s.Run(t.Context(), pack(t, blog, web), main(), quiet); err != nil {
		t.Fatal(err)
	}
	kept, err := s.Client.CoreV1().ConfigMaps("apps").Get(t.Context(), "blog-custom-main", metav1.GetOptions{})
	if err != nil || kept.Data["LANG"] != "fil" {
		t.Errorf("settings = %v, err = %v", kept, err)
	}
}

// The passwords of services on other servers belong in Secrets, and never in the record.
func TestServicesOnAnotherServer(t *testing.T) {
	t.Parallel()
	s := newServer()
	wanted := main()
	wanted.Bindings = map[string]any{
		"postgres": map[string]any{"source": "external", "host": "db.example.org", "password": "hidden-1"},
		"s3":       map[string]any{"source": "external", "host": "files.example.org", "bucket": "b", "access_key": "hidden-2", "secret_key": "hidden-3"},
	}
	app, err := s.Run(t.Context(), pack(t, blog+"requires: {postgres: {source: commons}, s3: {source: commons}}\n", web), wanted, quiet)
	if err != nil {
		t.Fatal(err)
	}
	for name, want := range map[string]map[string]string{
		"blog-external-postgres-main": {"password": "hidden-1"},
		"blog-external-s3-main":       {"AWS_ACCESS_KEY_ID": "hidden-2", "AWS_SECRET_ACCESS_KEY": "hidden-3"},
	} {
		secret, err := s.Client.CoreV1().Secrets("apps").Get(t.Context(), name, metav1.GetOptions{})
		if err != nil {
			t.Fatal(err)
		}
		for key, value := range want {
			if string(secret.Data[key]) != value {
				t.Errorf("%s has another %s", name, key)
			}
		}
	}
	kept, err := s.Client.CoreV1().ConfigMaps("apps").Get(t.Context(), app.Record, metav1.GetOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if text := kept.Data["meta.json"]; strings.Contains(text, "hidden-") || !strings.Contains(text, "blog-external-s3-main") {
		t.Errorf("record = %s", text)
	}
	if wanted.Bindings["postgres"].(map[string]any)["password"] != "hidden-1" {
		t.Error("what the caller gave was changed")
	}
}

func TestARentersOwnBrowser(t *testing.T) {
	t.Parallel()
	const rented = "larakube-guest-team1234"
	s := newServer(
		&corev1.Service{ObjectMeta: metav1.ObjectMeta{Name: "blog-browser-main", Namespace: rented}, Spec: corev1.ServiceSpec{ClusterIP: "10.43.1.2", Ports: []corev1.ServicePort{{Port: 9222}}}},
		&batchv1.Job{ObjectMeta: metav1.ObjectMeta{Name: "blog-setup-main", Namespace: rented}, Status: batchv1.JobStatus{Succeeded: 1}},
	)
	wanted := main()
	wanted.Guest = "team1234"
	app, err := s.Run(t.Context(), pack(t, blog+"requires: {headless_chrome: {source: commons}}\n", web), wanted, quiet)
	if err != nil {
		t.Fatal(err)
	}
	_, details, err := record.Load(t.Context(), s.Client, rented, app.Record)
	if err != nil {
		t.Fatal(err)
	}
	if got := appspec.String(details.Bindings["headless_chrome"], "url"); got != "http://10.43.1.2:9222" {
		t.Errorf("browser = %q", got)
	}
	if s.applied["Deployment blog-browser-main"] == nil || s.applied["Service blog-browser-main"] == nil {
		t.Error("the browser was not started")
	}
}

func part(ready int32) *appsv1.Deployment {
	return &appsv1.Deployment{
		ObjectMeta: metav1.ObjectMeta{Name: "blog-main", Namespace: "apps"},
		Status:     appsv1.DeploymentStatus{Replicas: 1, UpdatedReplicas: 1, ReadyReplicas: ready, AvailableReplicas: ready},
	}
}

// An app that a whole server leans on is only updated when it works, and has to work afterwards.
func TestCriticalApps(t *testing.T) {
	t.Parallel()
	vpn := pack(t, blog+"provides: {vpn: {}}\n", web)
	s := newServer(part(1))
	if _, err := s.Run(t.Context(), vpn, main(), quiet); err != nil {
		t.Fatal(err)
	}

	if _, err := s.Client.AppsV1().Deployments("apps").UpdateStatus(t.Context(), part(0), metav1.UpdateOptions{}); err != nil {
		t.Fatal(err)
	}
	clear(s.applied)
	if _, err := s.Run(t.Context(), vpn, main(), quiet); err == nil || !strings.Contains(err.Error(), "0 of 1 copies") || len(s.applied) > 0 {
		t.Errorf("err = %v, applied %v", err, s.applied)
	}
}

func TestACriticalAppThatDoesNotStart(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		s := newServer(part(0))
		app, err := s.Run(t.Context(), pack(t, blog+"provides: {vpn: {}}\n", web), main(), quiet)
		if err == nil || !strings.Contains(err.Error(), "blog-main was not ready after 5m0s") {
			t.Errorf("err = %v", err)
		}
		if _, details, err := record.Load(t.Context(), s.Client, "apps", app.Record); err != nil || details != nil {
			t.Errorf("it was written down as installed: %v, err = %v", details, err)
		}
	})
}
