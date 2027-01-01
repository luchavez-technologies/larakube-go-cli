package registry_test

import (
	"errors"
	"reflect"
	"testing"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/client-go/kubernetes/fake"
	k8stesting "k8s.io/client-go/testing"

	"github.com/luchavez-technologies/larakube-go-cli/internal/registry"
)

func secret(data map[string][]byte) *corev1.Secret {
	return &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{Namespace: registry.Namespace, Name: registry.ObjectName},
		Data:       data,
	}
}

func TestList(t *testing.T) {
	t.Parallel()

	tests := map[string]struct {
		objects []runtime.Object
		want    []registry.App
		wantErr bool
	}{
		"no list on the server": {want: []registry.App{}},
		"an empty list":         {objects: []runtime.Object{secret(nil)}, want: []registry.App{}},
		"ordered by name, then address": {
			objects: []runtime.Object{secret(map[string][]byte{"registry.json": []byte(`[
				{"tool":"n8n","instance":"b","host":"b.example.com"},
				{"tool":"n8n","instance":"a","host":"a.example.com","aliases":["old.example.com"]},
				{"tool":"gitea","instance":"git","host":"git.example.com","namespace":"larakube-gitea","app_version":"1.2.3","source":"data"}
			]`)})},
			want: []registry.App{
				{Name: "gitea", Instance: "git", Host: "git.example.com", Namespace: "larakube-gitea", Version: "1.2.3"},
				{Name: "n8n", Instance: "a", Host: "a.example.com", Aliases: []string{"old.example.com"}},
				{Name: "n8n", Instance: "b", Host: "b.example.com"},
			},
		},
		"a damaged list is an error, not an empty one": {
			objects: []runtime.Object{secret(map[string][]byte{"registry.json": []byte(`[{`)})},
			wantErr: true,
		},
	}

	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			got, err := registry.List(t.Context(), fake.NewClientset(tt.objects...), "")
			if (err != nil) != tt.wantErr {
				t.Fatalf("List() error = %v, wantErr %v", err, tt.wantErr)
			}
			if !reflect.DeepEqual(got, tt.want) {
				t.Errorf("List() = %+v, want %+v", got, tt.want)
			}
		})
	}
}

func TestListTellsRefusedAccessFromNoApps(t *testing.T) {
	t.Parallel()

	resource := schema.GroupResource{Resource: "secrets"}
	tests := map[string]error{
		"unauthorized": apierrors.NewUnauthorized("expired"),
		"forbidden":    apierrors.NewForbidden(resource, registry.ObjectName, errors.New("not allowed")),
	}

	for name, refusal := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			client := fake.NewClientset()
			client.PrependReactor("get", "secrets", func(k8stesting.Action) (bool, runtime.Object, error) {
				return true, nil, refusal
			})

			if _, err := registry.List(t.Context(), client, ""); !errors.Is(err, registry.ErrAccessRefused) {
				t.Errorf("List() error = %v, want %v", err, registry.ErrAccessRefused)
			}
		})
	}
}

func TestFind(t *testing.T) {
	t.Parallel()

	apps := []registry.App{
		{Name: "gitea", Host: "git.example.com", Aliases: []string{"code.example.com"}},
		{Name: "n8n", Host: "a.example.com"},
		{Name: "n8n", Host: "b.example.com"},
		{Name: "external-dns"},
	}
	tests := map[string]struct {
		wanted string
		want   string
	}{
		"its address":                 {"git.example.com", "git.example.com"},
		"another address of it":       {"code.example.com", "git.example.com"},
		"a pasted link":               {"https://Git.example.com/login", "git.example.com"},
		"its name":                    {"gitea", "git.example.com"},
		"the name of one without any": {"external-dns", "external-dns"},
		"a name that two apps have":   {"n8n", ""},
		"an unknown one":              {"nope.example.com", ""},
		"nothing":                     {"", ""},
	}

	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			got, err := registry.Find(apps, tt.wanted)
			if (err != nil) != (tt.want == "") {
				t.Fatalf("Find() error = %v", err)
			}
			if err == nil && got.Label() != tt.want {
				t.Errorf("Find() = %q, want %q", got.Label(), tt.want)
			}
		})
	}
}

// Whatever follows the address in something a person pasted, the app at that address is the one meant.
func FuzzFindIgnoresThePath(f *testing.F) {
	for _, seed := range []string{"", "login", "a/b?c=d", "://", "//other.example.com"} {
		f.Add(seed)
	}
	apps := []registry.App{{Name: "gitea", Host: "git.example.com"}, {Name: "n8n", Host: "n8n.example.com"}}

	f.Fuzz(func(t *testing.T, path string) {
		got, err := registry.Find(apps, "https://Git.example.com/"+path)
		if err != nil || got.Name != "gitea" {
			t.Errorf("Find with path %q = %+v, %v, want gitea", path, got, err)
		}
	})
}
