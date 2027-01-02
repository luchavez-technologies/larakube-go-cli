package registry_test

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/client-go/kubernetes/fake"
	clienttesting "k8s.io/client-go/testing"

	"github.com/luchavez-technologies/larakube-go-cli/internal/registry"
)

func kept(text string) *corev1.Secret {
	return &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Name: registry.ObjectName, Namespace: registry.Namespace}, Data: map[string][]byte{"registry.json": []byte(text)}}
}

func rows(t *testing.T, client *fake.Clientset) []map[string]any {
	t.Helper()
	secret, err := client.CoreV1().Secrets(registry.Namespace).Get(t.Context(), registry.ObjectName, metav1.GetOptions{})
	if err != nil {
		t.Fatal(err)
	}
	var list []map[string]any
	if err := json.Unmarshal(secret.Data["registry.json"], &list); err != nil {
		t.Fatal(err)
	}

	return list
}

func blog() registry.Entry {
	return registry.Entry{App: registry.App{Name: "blog", Instance: "blog-example-com", Host: "blog.example.com", Namespace: "apps", Version: "5.1", Record: "blog-spec"}, Package: "1.0.2"}
}

func TestAddToAServerWithoutAList(t *testing.T) {
	t.Parallel()
	client := fake.NewClientset()
	if err := registry.Add(t.Context(), client, blog()); err != nil {
		t.Fatal(err)
	}
	list := rows(t, client)
	if len(list) != 1 {
		t.Fatalf("%d apps, want 1", len(list))
	}
	for key, want := range map[string]string{
		"tool": "blog", "instance": "blog-example-com", "host": "blog.example.com", "namespace": "apps", "version": "1.0.2", "app_version": "5.1", "spec_configmap": "blog-spec", "source": "data",
	} {
		if list[0][key] != want {
			t.Errorf("%s = %v, want %s", key, list[0][key], want)
		}
	}
	if aliases, ok := list[0]["aliases"].([]any); !ok || len(aliases) != 0 {
		t.Errorf("aliases = %v, want an empty list", list[0]["aliases"])
	}
	if _, ok := list[0]["guest"]; ok {
		t.Error("an app outside a rented space has a guest")
	}
	if list[0]["installedAt"] == nil || list[0]["installedAt"] != list[0]["updatedAt"] {
		t.Error("the times are not those of a new install")
	}
}

func TestAddFindsTheRightRow(t *testing.T) {
	t.Parallel()
	for name, test := range map[string]struct {
		before string
		apps   int
		at     int
	}{
		"the same install":              {`[{"tool":"blog","instance":"other"},{"tool":"blog","instance":"blog-example-com","paused":true,"size":12345678901234567890}]`, 2, 1},
		"another install of it":         {`[{"tool":"blog","instance":"other"}]`, 2, 1},
		"from before names":             {`[{"tool":"wiki"},{"tool":"blog","instance":"main","paused":true}]`, 2, 1},
		"from before names, no field":   {`[{"tool":"blog","paused":true}]`, 1, 0},
		"two of them, one without name": {`[{"tool":"blog","instance":""},{"tool":"blog","instance":"other"}]`, 3, 2},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			client := fake.NewClientset(kept(test.before))
			if err := registry.Add(t.Context(), client, blog()); err != nil {
				t.Fatal(err)
			}
			list := rows(t, client)
			if len(list) != test.apps || list[test.at]["host"] != "blog.example.com" {
				t.Fatalf("list = %v", list)
			}
			if strings.Contains(test.before, "paused") && list[test.at]["paused"] != true {
				t.Error("what another program keeps about the app is gone")
			}
			secret, err := client.CoreV1().Secrets(registry.Namespace).Get(t.Context(), registry.ObjectName, metav1.GetOptions{})
			if err != nil {
				t.Fatal(err)
			}
			if strings.Contains(test.before, "12345678901234567890") && !strings.Contains(string(secret.Data["registry.json"]), "12345678901234567890") {
				t.Error("a long number was rounded")
			}
		})
	}
}

func TestRemoveFromTheList(t *testing.T) {
	t.Parallel()
	client := fake.NewClientset(kept(`[{"tool":"blog","instance":"a"},{"tool":"blog","instance":"b"},{"tool":"wiki","instance":"a"}]`))
	for range 2 {
		if err := registry.Remove(t.Context(), client, "blog", "a"); err != nil {
			t.Fatal(err)
		}
	}
	if list := rows(t, client); len(list) != 2 || list[0]["instance"] != "b" || list[1]["tool"] != "wiki" {
		t.Errorf("list = %v", list)
	}
}

func TestSomeoneElseSavesFirst(t *testing.T) {
	t.Parallel()
	client := fake.NewClientset(kept(`[]`))
	first := true
	client.PrependReactor("update", "secrets", func(clienttesting.Action) (bool, runtime.Object, error) {
		if !first {
			return false, nil, nil
		}
		first = false
		if err := client.Tracker().Update(corev1.SchemeGroupVersion.WithResource("secrets"), kept(`[{"tool":"wiki","instance":"a"}]`), registry.Namespace); err != nil {
			return true, nil, err
		}

		return true, nil, apierrors.NewConflict(corev1.Resource("secrets"), registry.ObjectName, errors.New("changed"))
	})
	if err := registry.Add(t.Context(), client, blog()); err != nil {
		t.Fatal(err)
	}
	if list := rows(t, client); len(list) != 2 || list[0]["tool"] != "wiki" {
		t.Errorf("list = %v, want the other program's app too", list)
	}
}

func TestAListThatCannotBeReadIsNotSavedOver(t *testing.T) {
	t.Parallel()
	client := fake.NewClientset(kept(`[{"tool":`))
	if err := registry.Add(t.Context(), client, blog()); err == nil || !strings.Contains(err.Error(), "can't be read") {
		t.Errorf("err = %v", err)
	}

	client = fake.NewClientset(kept(`[]`))
	client.PrependReactor("get", "secrets", func(clienttesting.Action) (bool, runtime.Object, error) {
		return true, nil, apierrors.NewForbidden(corev1.Resource("secrets"), registry.ObjectName, errors.New("no"))
	})
	if err := registry.Remove(t.Context(), client, "blog", "a"); !errors.Is(err, registry.ErrAccessRefused) {
		t.Errorf("err = %v, want %v", err, registry.ErrAccessRefused)
	}
	for _, action := range client.Actions() {
		if action.GetVerb() != "get" {
			t.Errorf("it also did %s", action.GetVerb())
		}
	}
}
