package cli

import (
	"bytes"
	"context"
	"errors"
	"strings"
	"testing"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/client-go/kubernetes/fake"
	metricsfake "k8s.io/metrics/pkg/client/clientset/versioned/fake"

	"github.com/luchavez-technologies/larakube-go-cli/internal/kube"
	"github.com/luchavez-technologies/larakube-go-cli/internal/registry"
)

func run(t *testing.T, client clientFunc, args ...string) (stdout, stderr string, err error) {
	t.Helper()

	var out, errOut bytes.Buffer
	root := newRootCommand(&kube.Options{}, client, nil)
	root.SetArgs(args)
	root.SetOut(&out)
	root.SetErr(&errOut)
	err = root.ExecuteContext(t.Context())

	return out.String(), errOut.String(), err
}

func serverWith(list string, objects ...runtime.Object) clientFunc {
	return func(context.Context) (*kube.Client, error) {
		objects = append(objects, &corev1.Secret{
			ObjectMeta: metav1.ObjectMeta{Namespace: registry.Namespace, Name: registry.ObjectName},
			Data:       map[string][]byte{"registry.json": []byte(list)},
		})

		return &kube.Client{Interface: fake.NewClientset(objects...), Metrics: metricsfake.NewSimpleClientset(), Server: "example"}, nil
	}
}

func noServer(context.Context) (*kube.Client, error) {
	return nil, errors.New("no server")
}

func TestAppListTable(t *testing.T) {
	t.Parallel()

	stdout, _, err := run(t, serverWith(`[{"tool":"n8n","host":"n8n.example.com","app_version":"2.1.0","namespace":"larakube-n8n"},{"tool":"gitea"}]`), "app", "list")
	if err != nil {
		t.Fatal(err)
	}

	want := strings.Join([]string{
		"APP     ADDRESS           VERSION   NAMESPACE",
		"gitea   -                 -         -",
		"n8n     n8n.example.com   2.1.0     larakube-n8n",
		"",
	}, "\n")
	if stdout != want {
		t.Errorf("got:\n%s\nwant:\n%s", stdout, want)
	}
}

func TestAppListKeepsStdoutForData(t *testing.T) {
	t.Parallel()

	stdout, stderr, err := run(t, serverWith(`[]`), "app", "list")
	if err != nil || stdout != "" || !strings.Contains(stderr, "No apps") {
		t.Errorf("stdout = %q, stderr = %q, err = %v", stdout, stderr, err)
	}

	stdout, _, err = run(t, serverWith(`[]`), "app", "list", "--output", "json")
	if err != nil || stdout != "[]\n" {
		t.Errorf("stdout = %q, err = %v, want an empty JSON list", stdout, err)
	}
}

func TestAppListRefusesBadInputBeforeConnecting(t *testing.T) {
	t.Parallel()

	if _, _, err := run(t, noServer, "app", "list", "--output", "xml"); err == nil || !strings.Contains(err.Error(), "xml") {
		t.Errorf("err = %v, want one that names the bad output", err)
	}
	if _, _, err := run(t, noServer, "app", "list", "extra"); err == nil {
		t.Error("an extra argument was accepted")
	}
}

func TestHelpAndVersionNeedNoServer(t *testing.T) {
	t.Parallel()

	for _, args := range [][]string{{"--help"}, {"--version"}, {"app"}} {
		if stdout, _, err := run(t, noServer, args...); err != nil || stdout == "" {
			t.Errorf("%v: stdout = %q, err = %v", args, stdout, err)
		}
	}
}
