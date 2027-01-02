package record_test

import (
	"encoding/json"
	"reflect"
	"strings"
	"testing"

	corev1 "k8s.io/api/core/v1"
	networkingv1 "k8s.io/api/networking/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/client-go/kubernetes/fake"
	kubetesting "k8s.io/client-go/testing"

	"github.com/luchavez-technologies/larakube-go-cli/internal/appspec"
	"github.com/luchavez-technologies/larakube-go-cli/internal/record"
)

const app = `slug: web
version: "2"
inputs: [{key: title}, {key: password, type: secret}]
manifests: [{file: manifests/web.yaml}, {file: manifests/extra.yaml, when: inputs.extra}]
`

func TestARecordComesBackAsItWasSaved(t *testing.T) {
	t.Parallel()
	client := fake.NewClientset()
	spec := read(t, map[string]string{"app.yaml": app, "manifests/web.yaml": "kind: Service", "manifests/extra.yaml": "kind: Job"})
	provider := "do"
	details := record.Details{
		Version: "2", Inputs: map[string]any{"title": "Blog", "password": "hunter2"}, Bindings: map[string]any{"redis": map[string]any{"db_index": 3}},
		ClusterType: "managed", Provider: &provider, Aliases: []string{"www.example.com"},
		Applied: []record.Ref{{Kind: "Service", Name: "web", Namespace: "apps"}}, Limits: map[string]record.Limit{"web/web": {Memory: "1Gi"}},
	}

	// The second time it is already there.
	for range 2 {
		if err := record.Save(t.Context(), client, "apps", "blog", map[string]string{"a": "b"}, spec, details); err != nil {
			t.Fatal(err)
		}
	}

	if details.Inputs["password"] != "hunter2" {
		t.Error("the caller's own answers were changed")
	}
	kept, err := client.CoreV1().ConfigMaps("apps").Get(t.Context(), "web-app-spec-blog", metav1.GetOptions{})
	if err != nil {
		t.Fatal(err)
	}
	for key, text := range kept.Data {
		if strings.Contains(text, "hunter2") {
			t.Errorf("%s holds a secret answer", key)
		}
	}

	loaded, got, err := record.Load(t.Context(), client, "apps", record.Name(spec, "blog"))
	if err != nil {
		t.Fatal(err)
	}
	if raw, err := loaded.ReadFile("manifests/extra.yaml"); err != nil || string(raw) != "kind: Job" || loaded.Version != "2" {
		t.Errorf("the package came back different: %q, %v", raw, err)
	}
	want := details
	want.Inputs, want.Bindings = map[string]any{"title": "Blog"}, map[string]any{"redis": map[string]any{"db_index": 3.0}}
	if !reflect.DeepEqual(*got, want) {
		t.Errorf("details = %+v, want %+v", *got, want)
	}
}

func TestReadsWhatTheLaraKubeCLIWrote(t *testing.T) {
	t.Parallel()
	client := fake.NewClientset(&corev1.ConfigMap{
		ObjectMeta: metav1.ObjectMeta{Name: "web-app-spec", Namespace: "apps"},
		Data: map[string]string{
			"spec.yaml": "slug: web",
			"meta.json": `{"version":"1","inputs":[],"bindings":[],"clusterType":"vps","cloudProvider":null,"aliasHosts":[],"appliedResources":[{"kind":"Service","name":"web","namespace":"apps"}],"deploys_from":"ci"}`,
		},
	})
	_, details, err := record.Load(t.Context(), client, "apps", "web-app-spec")
	if err != nil {
		t.Fatal(err)
	}
	if details.DeploysFrom != "ci" || details.Provider != nil || len(details.Inputs) != 0 || len(details.Applied) != 1 {
		t.Errorf("details = %+v", *details)
	}
}

func TestAnAppThatIsNotInstalledHasNoRecord(t *testing.T) {
	t.Parallel()
	spec, details, err := record.Load(t.Context(), fake.NewClientset(), "apps", "web-app-spec")
	if spec != nil || details != nil || err != nil {
		t.Errorf("Load() = %v, %v, %v, want nothing", spec, details, err)
	}
}

func TestABrokenRecordIsNotTakenForAnAppThatIsNotInstalled(t *testing.T) {
	t.Parallel()
	for name, data := range map[string]map[string]string{
		"package":   {"spec.yaml": "- a list"},
		"details":   {"spec.yaml": "slug: web", "meta.json": "{"},
		"manifests": {"spec.yaml": "slug: web", "manifests.json": "{"},
	} {
		client := fake.NewClientset(&corev1.ConfigMap{ObjectMeta: metav1.ObjectMeta{Name: "r", Namespace: "apps"}, Data: data})
		if _, _, err := record.Load(t.Context(), client, "apps", "r"); err == nil {
			t.Errorf("%s: err = nil, want one", name)
		}
	}
}

func TestLeftoversNeverHoldData(t *testing.T) {
	t.Parallel()
	ref := func(kind, name string) record.Ref { return record.Ref{Kind: kind, Name: name, Namespace: "apps"} }
	before := []record.Ref{
		ref("Deployment", "web"), ref("Deployment", "old"), ref("Secret", "old"), ref("PersistentVolumeClaim", "old"), ref("Namespace", "old"), ref("Middleware", "old"),
	}
	got := record.Leftovers(before, []record.Ref{ref("Deployment", "web"), ref("Service", "old")})
	if want := []record.Ref{ref("Deployment", "old"), ref("Middleware", "old")}; !reflect.DeepEqual(got, want) {
		t.Errorf("Leftovers() = %v, want %v", got, want)
	}
}

func TestCreatedNamesEveryObject(t *testing.T) {
	t.Parallel()
	got := record.Created([]map[string]any{
		{"kind": "Service", "metadata": map[string]any{"name": "web"}},
		{"kind": "Secret", "metadata": map[string]any{"name": "web", "namespace": "other"}},
		{"kind": "Service"},
	}, "apps")
	if want := []record.Ref{{Kind: "Service", Name: "web", Namespace: "apps"}, {Kind: "Secret", Name: "web", Namespace: "other"}}; !reflect.DeepEqual(got, want) {
		t.Errorf("Created() = %v, want %v", got, want)
	}
	if raw, err := json.Marshal(record.Created(nil, "apps")); err != nil || string(raw) != "[]" {
		t.Errorf("no objects are written as %s, want []", raw)
	}
}

func TestAddressesFree(t *testing.T) {
	t.Parallel()
	route := func(name, host string, labels map[string]string) *networkingv1.Ingress {
		return &networkingv1.Ingress{
			ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: "apps", Labels: labels},
			Spec:       networkingv1.IngressSpec{Rules: []networkingv1.IngressRule{{Host: host}, {Host: host}, {}}},
		}
	}
	client := fake.NewClientset(
		route("web", "blog.example.com", map[string]string{"luchtech.dev/tool": "web", "luchtech.dev/instance": "blog"}),
		route("wiki", "Wiki.example.com", map[string]string{"luchtech.dev/tool": "wiki"}),
		route("shop", "shop.example.com", nil),
	)
	for name, test := range map[string]struct {
		instance  string
		addresses []string
		want      string
	}{
		"a new address":          {"blog", []string{"new.example.com"}, ""},
		"the app's own":          {"blog", []string{"blog.example.com"}, ""},
		"another copy of it":     {"second", []string{"blog.example.com"}, "blog.example.com is already used by web (blog)"},
		"another app's":          {"blog", []string{" WIKI.example.com "}, "wiki.example.com is already used by wiki:"},
		"a project's":            {"blog", []string{"shop.example.com"}, "already used by apps/shop:"},
		"none, or an empty one":  {"blog", []string{""}, ""},
		"two that are both used": {"blog", []string{"shop.example.com", "wiki.example.com"}, "apps/shop; wiki.example.com"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			err := record.AddressesFree(t.Context(), client, "web", test.instance, test.addresses)
			if (err == nil) != (test.want == "") || err != nil && !strings.Contains(err.Error(), test.want) {
				t.Errorf("err = %v, want %q", err, test.want)
			}
		})
	}
}

func TestAddressesFreeWhenTheServerDoesNotSay(t *testing.T) {
	t.Parallel()
	for name, test := range map[string]struct {
		err  error
		want bool
	}{
		"not allowed to look": {apierrors.NewForbidden(schema.GroupResource{Resource: "ingresses"}, "", nil), false},
		"out of reach":        {apierrors.NewServiceUnavailable("down"), true},
	} {
		client := fake.NewClientset()
		client.PrependReactor("list", "ingresses", func(kubetesting.Action) (bool, runtime.Object, error) { return true, nil, test.err })
		if err := record.AddressesFree(t.Context(), client, "web", "", []string{"a.example.com"}); (err != nil) != test.want {
			t.Errorf("%s: err = %v, want one: %v", name, err, test.want)
		}
	}
}

func read(t *testing.T, files map[string]string) *appspec.Spec {
	t.Helper()
	spec, err := appspec.FromFiles(files)
	if err != nil {
		t.Fatal(err)
	}

	return spec
}
