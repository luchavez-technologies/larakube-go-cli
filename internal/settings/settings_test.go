package settings_test

import (
	"encoding/json"
	"errors"
	"testing"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/client-go/kubernetes/fake"
	k8stesting "k8s.io/client-go/testing"

	"github.com/luchavez-technologies/larakube-go-cli/internal/registry"
	"github.com/luchavez-technologies/larakube-go-cli/internal/settings"
)

func blog() registry.App {
	return registry.App{Name: "blog", Instance: "blog-example-com", Namespace: "mine", Record: "web-app-spec-blog-example-com"}
}

func configMap(name string, data map[string]string) *corev1.ConfigMap {
	return &corev1.ConfigMap{ObjectMeta: metav1.ObjectMeta{Namespace: "mine", Name: name}, Data: data}
}

func record(spec string) *corev1.ConfigMap {
	return configMap("web-app-spec-blog-example-com", map[string]string{"spec.yaml": spec})
}

func TestRead(t *testing.T) {
	t.Parallel()

	const spec = "settings:\n  - {key: LIMIT, label: Time limit, help: In seconds., default: 300}\n  - {key: SIGNUP, default: false}\n  - {key: NAME}\n"
	stored := []runtime.Object{
		record(spec),
		configMap("web-custom-blog-example-com", map[string]string{"B": "two", "A": "one", "BOTH": "old"}),
		&corev1.Secret{
			ObjectMeta: metav1.ObjectMeta{Namespace: "mine", Name: "web-custom-blog-example-com"},
			Data:       map[string][]byte{"MAIL_PASSWORD": []byte("hunter2"), "BOTH": []byte("hunter2")},
		},
	}
	const offered = `"offered":[{"key":"LIMIT","label":"Time limit","help":"In seconds.","default":"300"},` +
		`{"key":"SIGNUP","label":"SIGNUP","help":"","default":"false"},{"key":"NAME","label":"NAME","help":"","default":""}]`

	tests := map[string]struct {
		objects []runtime.Object
		values  bool
		want    string
	}{
		"names only": {
			objects: stored,
			want: `{"settings":[{"name":"A","secret":false,"value":null},{"name":"B","secret":false,"value":null},` +
				`{"name":"BOTH","secret":true,"value":null},{"name":"MAIL_PASSWORD","secret":true,"value":null}],` + offered + `}`,
		},
		"values, but never a secret's": {
			objects: stored, values: true,
			want: `{"settings":[{"name":"A","secret":false,"value":"one"},{"name":"B","secret":false,"value":"two"},` +
				`{"name":"BOTH","secret":true,"value":null},{"name":"MAIL_PASSWORD","secret":true,"value":null}],` + offered + `}`,
		},
		"nothing set or suggested": {objects: []runtime.Object{record("name: blog\n")}, values: true, want: `{"settings":[],"offered":[]}`},
	}

	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			read, err := settings.Read(t.Context(), fake.NewClientset(tt.objects...), blog(), tt.values)
			if err != nil {
				t.Fatal(err)
			}
			got, err := json.Marshal(read)
			if err != nil {
				t.Fatal(err)
			}
			if string(got) != tt.want {
				t.Errorf("Read() =\n%s\nwant\n%s", got, tt.want)
			}
		})
	}
}

func TestReadWithoutAPackage(t *testing.T) {
	t.Parallel()

	noRecord, otherName := blog(), blog()
	noRecord.Record = ""
	otherName.Record = "record"
	for name, app := range map[string]registry.App{"none": noRecord, "another name": otherName, "record is gone": blog()} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			if _, err := settings.Read(t.Context(), fake.NewClientset(), app, true); !errors.Is(err, settings.ErrNoPackage) {
				t.Errorf("Read() error = %v, want ErrNoPackage", err)
			}
		})
	}
}

// A refusal must not look like an app without settings.
func TestReadSaysWhenItMayNot(t *testing.T) {
	t.Parallel()

	client := fake.NewClientset(record("name: blog\n"))
	client.PrependReactor("get", "secrets", func(k8stesting.Action) (bool, runtime.Object, error) {
		return true, nil, apierrors.NewForbidden(schema.GroupResource{Resource: "secrets"}, "web-custom", errors.New("not allowed"))
	})
	if _, err := settings.Read(t.Context(), client, blog(), true); !apierrors.IsForbidden(err) {
		t.Errorf("Read() error = %v, want forbidden", err)
	}
}
