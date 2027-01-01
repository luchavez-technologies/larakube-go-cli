package parts_test

import (
	"strings"
	"testing"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes/fake"

	"github.com/luchavez-technologies/larakube-go-cli/internal/parts"
	"github.com/luchavez-technologies/larakube-go-cli/internal/registry"
)

func TestARentersRecordCannotNameSomeoneElsesPart(t *testing.T) {
	t.Parallel()

	app := registry.App{Name: "blog", Namespace: "larakube-guest-mine", Record: "record"}
	client := fake.NewClientset(&corev1.ConfigMap{
		ObjectMeta: metav1.ObjectMeta{Name: "record", Namespace: app.Namespace},
		Data: map[string]string{"meta.json": `{"appliedResources": [
			{"kind": "Deployment", "name": "blog"},
			{"kind": "Deployment", "name": "shop", "namespace": "larakube-guest-theirs"}
		]}`},
	})

	got, err := parts.Of(t.Context(), client, app)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 || got[0] != (parts.Part{Kind: parts.Deployment, Namespace: app.Namespace, Name: "blog"}) {
		t.Errorf("parts = %+v, want only the renter's own", got)
	}
}

func TestFind(t *testing.T) {
	t.Parallel()

	app := registry.App{Name: "blog", Host: "blog.example.com", Instance: "blog-example-com"}
	found := []parts.Part{{Name: "app-blog-example-com"}, {Name: "app-worker-blog-example-com"}, {Name: "scheduler-blog-example-com"}}

	for wanted, want := range map[string]string{
		"":                           "app-blog-example-com",
		"app":                        "app-blog-example-com",
		"worker":                     "app-worker-blog-example-com",
		"app-worker":                 "app-worker-blog-example-com",
		"scheduler-blog-example-com": "scheduler-blog-example-com",
	} {
		got, err := parts.Find(found, app, wanted)
		if err != nil || got.Name != want {
			t.Errorf("Find(%q) = %q, %v, want %q", wanted, got.Name, err, want)
		}
	}

	if _, err := parts.Find(found, app, "work"); err == nil || !strings.Contains(err.Error(), "app, app-worker, scheduler") {
		t.Errorf("err = %v, want one that names the parts", err)
	}
}

func TestRole(t *testing.T) {
	t.Parallel()

	for i, tt := range []struct{ name, want string }{
		{"app", "web"}, {"worker", "worker"}, {"app-worker", "worker"}, {"scheduler", "scheduler"}, {"networker", ""},
	} {
		if got := parts.Role(i, tt.name); got != tt.want {
			t.Errorf("Role(%d, %q) = %q, want %q", i, tt.name, got, tt.want)
		}
	}
}
