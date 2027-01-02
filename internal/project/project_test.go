package project

import (
	"context"
	"encoding/json"
	"errors"
	"maps"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	dynamicfake "k8s.io/client-go/dynamic/fake"
	"k8s.io/client-go/kubernetes/fake"
	"k8s.io/client-go/kubernetes/scheme"
	clienttesting "k8s.io/client-go/testing"

	"github.com/luchavez-technologies/larakube-go-cli/internal/image"
)

const web = `
apiVersion: v1
kind: Namespace
metadata: {name: blog-production}
---
apiVersion: apps/v1
kind: Deployment
metadata: {name: blog}
spec:
  selector: {matchLabels: {app: blog}}
  template:
    metadata: {labels: {app: blog}}
    spec:
      initContainers:
        - {name: wait, image: "busybox:1.36"}
        - {name: migrate, image: "blog:latest", envFrom: [{secretRef: {name: laravel-secrets}}, {secretRef: {name: database-login, optional: true}}]}
      containers:
        - {name: web, image: "blog:latest", envFrom: [{configMapRef: {name: laravel-config}}]}
---
apiVersion: networking.k8s.io/v1
kind: Ingress
metadata:
  name: blog
  annotations: {traefik.ingress.kubernetes.io/router.tls.certresolver: letsencrypt}
spec:
  rules: [{host: blog.example.com}]
`

func folder(t *testing.T, config, manifests string) string {
	t.Helper()
	root := t.TempDir()
	overlay := filepath.Join(root, ".infrastructure", "k8s", "overlays", "production")
	if err := os.MkdirAll(overlay, 0o700); err != nil {
		t.Fatal(err)
	}
	for file, content := range map[string]string{
		filepath.Join(root, ".larakube.json"):        config,
		filepath.Join(overlay, "web.yaml"):           manifests,
		filepath.Join(overlay, "kustomization.yaml"): "namespace: blog-production\nresources: [web.yaml]\nimages: [{name: 'blog:latest', newName: blog, newTag: production-latest}]\n",
	} {
		if err := os.WriteFile(file, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}

	return root
}

const goBlog = `{"name": "blog", "framework": "laravel-go"}`

func blog(t *testing.T, manifests string) Project {
	t.Helper()
	found, err := Read(folder(t, goBlog, manifests))
	if err != nil {
		t.Fatal(err)
	}

	return found
}

func TestReadRefuses(t *testing.T) {
	t.Parallel()
	for name, test := range map[string]struct{ config, want string }{
		"another framework": {`{"name": "blog", "framework": "laravel"}`, "larakube cloud:deploy"},
		"no name":           {`{"framework": "laravel-go"}`, "no name"},
		"a broken file":     {`{`, "read .larakube.json"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			if _, err := Read(folder(t, test.config, web)); err == nil || !strings.Contains(err.Error(), test.want) {
				t.Errorf("err = %v, want %q", err, test.want)
			}
		})
	}
	if _, err := Read(t.TempDir()); err == nil || !strings.Contains(err.Error(), "no .larakube.json") {
		t.Errorf("err = %v", err)
	}
}

func TestFilesRefuses(t *testing.T) {
	t.Parallel()
	for name, test := range map[string]struct{ environment, manifests, want string }{
		"this computer":           {"local", web, "not an environment on a server"},
		"a way out of the folder": {"../../..", web, "not an environment on a server"},
		"one that is not there":   {"staging", web, "larakube env staging"},
		"rights on the server":    {"production", web + "---\napiVersion: rbac.authorization.k8s.io/v1\nkind: ClusterRole\nmetadata: {name: everything}\n", "ClusterRole everything can't be part"},
		"nothing but a namespace": {"production", "apiVersion: v1\nkind: Namespace\nmetadata: {name: blog}\n", "are empty"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			if _, err := blog(t, test.manifests).Files(test.environment); err == nil || !strings.Contains(err.Error(), test.want) {
				t.Errorf("err = %v, want %q", err, test.want)
			}
		})
	}
}

func TestWithoutTag(t *testing.T) {
	t.Parallel()
	for given, want := range map[string]string{
		"blog": "blog", "blog:latest": "blog", "ghcr.io/me/blog:1@sha256:ab": "ghcr.io/me/blog",
		"registry.example.com:5000/blog": "registry.example.com:5000/blog",
	} {
		if got := withoutTag(given); got != want {
			t.Errorf("withoutTag(%q) = %q, want %q", given, got, want)
		}
	}
}

// newServer returns a made-up server on which the project runs as soon as it is applied, and what it was given.
func newServer(objects ...runtime.Object) (Server, map[string]map[string]any) {
	kinds := meta.NewDefaultRESTMapper(nil)
	kinds.Add(schema.GroupVersionKind{Group: "apps", Version: "v1", Kind: "Deployment"}, meta.RESTScopeNamespace)
	kinds.Add(schema.GroupVersionKind{Group: "networking.k8s.io", Version: "v1", Kind: "Ingress"}, meta.RESTScopeNamespace)
	given := map[string]map[string]any{}
	dynamic := dynamicfake.NewSimpleDynamicClient(scheme.Scheme)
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
			given[patch.Name+" "+action.GetResource().Resource] = object
		}

		return true, &unstructured.Unstructured{}, nil
	})
	node := &corev1.Node{ObjectMeta: metav1.ObjectMeta{Name: "one"}}
	node.Status.NodeInfo.Architecture = "amd64"
	running := &appsv1.Deployment{
		ObjectMeta: metav1.ObjectMeta{Name: "blog", Namespace: "blog-production"},
		Status:     appsv1.DeploymentStatus{Replicas: 1, UpdatedReplicas: 1, ReadyReplicas: 1, AvailableReplicas: 1},
	}

	return Server{Client: fake.NewClientset(append(objects, node, running)...), Objects: dynamic, Kinds: kinds, HTTP: http.DefaultClient}, given
}

func settings() []runtime.Object {
	home := metav1.ObjectMeta{Namespace: "blog-production"}
	secret, config := &corev1.Secret{ObjectMeta: home}, &corev1.ConfigMap{ObjectMeta: home}
	secret.Name, config.Name = "laravel-secrets", "laravel-config"

	return []runtime.Object{secret, config}
}

func at() time.Time { return time.Date(2030, 5, 6, 7, 8, 9, 0, time.UTC) }

func TestDeploy(t *testing.T) {
	t.Parallel()
	server, given := newServer(settings()...)
	p := blog(t, web)
	var delivered image.Build
	err := Deploy(t.Context(), p, "production", server, at(), func(_ context.Context, build image.Build) error {
		if len(given) > 0 {
			t.Error("the server was told to run an image it does not have yet")
		}
		delivered = build

		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if delivered.Name != "blog:20300506-070809" || delivered.Platform != "linux/amd64" || delivered.File != filepath.Join(p.Folder, "Dockerfile.laravel-go") {
		t.Errorf("delivered %+v", delivered)
	}
	if got := slices.Sorted(maps.Keys(given)); !slices.Equal(got, []string{"blog deployments", "blog ingresses"}) {
		t.Errorf("given %v", got)
	}
	var images []string
	walk(given["blog deployments"], func(object map[string]any) {
		if image, ok := object["image"].(string); ok {
			images = append(images, image)
		}
	})
	slices.Sort(images)
	if want := []string{"blog:20300506-070809", "blog:20300506-070809", "busybox:1.36"}; !slices.Equal(images, want) {
		t.Errorf("images %v, want %v", images, want)
	}
}

// Everything here is found out before the build, which takes minutes, and leaves the server as it was.
func TestDeployStopsEarly(t *testing.T) {
	t.Parallel()
	second := &corev1.Node{ObjectMeta: metav1.ObjectMeta{Name: "two"}}
	for name, test := range map[string]struct {
		objects   []runtime.Object
		manifests string
		want      string
	}{
		"no settings":         {nil, web, "(ConfigMap laravel-config, Secret laravel-secrets): send them with `larakube dotenv:push production`"},
		"a second machine":    {append(settings(), second), web, "2 machines"},
		"another app's image": {settings(), strings.ReplaceAll(web, "blog:latest", "shop:latest"), "nothing in the files runs the image blog"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			server, given := newServer(test.objects...)
			err := Deploy(t.Context(), blog(t, test.manifests), "production", server, at(), func(context.Context, image.Build) error {
				t.Error("it was built")

				return nil
			})
			if err == nil || !strings.Contains(err.Error(), test.want) || len(given) > 0 {
				t.Errorf("err = %v, want %q; given %v", err, test.want, given)
			}
		})
	}
}

func TestAnImageThatDoesNotArriveIsNotStarted(t *testing.T) {
	t.Parallel()
	server, given := newServer(settings()...)
	lost := errors.New("the connection broke")
	err := Deploy(t.Context(), blog(t, web), "production", server, at(), func(context.Context, image.Build) error { return lost })
	if !errors.Is(err, lost) || len(given) > 0 {
		t.Errorf("err = %v, given %v", err, given)
	}
}

func TestTarget(t *testing.T) {
	t.Parallel()
	home, err := os.UserHomeDir()
	if err != nil {
		t.Fatal(err)
	}
	for name, test := range map[string]struct {
		cloud string
		want  Target
		err   string
	}{
		"what is left out": {`{"ip": "203.0.113.5", "key": "~/.ssh/id"}`, Target{"larakube-203.0.113.5", image.Server{User: "larakube", Address: "203.0.113.5", Port: 22, Key: filepath.Join(home, ".ssh", "id")}}, ""},
		"all of it":        {`{"ip": "203.0.113.5", "key": "/k", "user": "me", "port": 2222, "context": "mine"}`, Target{"mine", image.Server{User: "me", Address: "203.0.113.5", Port: 2222, Key: "/k"}}, ""},
		"no SSH":           {`{"context": "managed"}`, Target{}, "no server to reach over SSH"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			p := blog(t, web)
			if err := os.WriteFile(filepath.Join(p.Folder, ".larakube.local.json"), []byte(`{"environments": {"production": {"cloud": `+test.cloud+`}}}`), 0o600); err != nil {
				t.Fatal(err)
			}
			got, err := p.Target("production")
			if got != test.want || (err == nil) != (test.err == "") || (err != nil && !strings.Contains(err.Error(), test.err)) {
				t.Errorf("got %+v, %v, want %+v, %q", got, err, test.want, test.err)
			}
		})
	}
	if _, err := blog(t, web).Target("production"); err == nil || !strings.Contains(err.Error(), "cloud:configure production") {
		t.Errorf("without the file: err = %v", err)
	}
}
