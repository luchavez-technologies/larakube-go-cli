package render_test

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/luchavez-technologies/larakube-go-cli/internal/appspec"
	"github.com/luchavez-technologies/larakube-go-cli/internal/render"
)

func TestMistakesInAPackageAreRefused(t *testing.T) {
	t.Parallel()

	const service = "kind: Service\nmetadata: {name: web}\n"
	tests := map[string]struct {
		app, manifest, want string
		install             render.Install
	}{
		"a name nobody knows":         {"", "kind: Service\nmetadata: {name: \"${nobody}\"}\n", "${nobody}", render.Install{}},
		"a change to a missing part":  {"manifests: [{file: m.yaml, patch: true}]", service, `no Service "web"`, render.Install{}},
		"a file that isn't there":     {"manifests: [{file: other.yaml}]", service, "other.yaml", render.Install{}},
		"a file outside the package":  {"manifests: [{file: ../app.yaml}]", service, "../app.yaml", render.Install{}},
		"a manifest that is a list":   {"", "- one\n", "not a mapping", render.Install{}},
		"a condition with or":         {"manifests: [{file: m.yaml, when: inputs.a || inputs.b}]", service, "||", render.Install{}},
		"a condition with a function": {"manifests: [{file: m.yaml, when: system(1)}]", service, "parentheses", render.Install{}},
		"an unknown condition":        {"manifests: [{file: m.yaml, when: secrets.a}]", service, "secrets.a", render.Install{}},
		"text without quotes":         {"manifests: [{file: m.yaml, when: inputs.a == full}]", service, "full", render.Install{}},
		"a quote left open":           {"manifests: [{file: m.yaml, when: \"inputs.a == 'full\"}]", service, "closing quote", render.Install{}},
		"half a condition":            {"manifests: [{file: m.yaml, when: \"inputs.a &&\"}]", service, "one side", render.Install{}},
		"a wrong clause after a no":   {"manifests: [{file: m.yaml, when: \"inputs.a && nonsense\"}]", service, "nonsense", render.Install{}},
		"a space with a strange name": {"", service, "rented space", render.Install{Guest: "../kube-system"}},
	}
	for name, test := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			app := test.app
			if app == "" {
				app = "manifests: [{file: m.yaml}]"
			}
			_, err := render.Render(pack(t, app, test.manifest), test.install)
			if err == nil || !strings.Contains(err.Error(), test.want) {
				t.Fatalf("err = %v, want it to mention %q", err, test.want)
			}
		})
	}
}

func TestAnAnswerCannotAddToAManifest(t *testing.T) {
	t.Parallel()
	spec := pack(t, "inputs: [{key: title}]\nmanifests: [{file: m.yaml}]", "kind: ConfigMap\ndata:\n  title: ${input:title}\n")
	objects, err := render.Render(spec, render.Install{Inputs: map[string]any{"title": "Hi\nkind: Secret"}})
	if err == nil && (len(objects) != 1 || objects[0]["kind"] != "ConfigMap") {
		t.Fatalf("objects = %v, want one ConfigMap", objects)
	}
}

func TestPortRangesNeedAServerOfOnesOwn(t *testing.T) {
	t.Parallel()
	spec := pack(t, "ports: [{name: media, protocol: udp, range: 5000-5001, component: web}]", "")
	if _, err := render.Render(spec, render.Install{Managed: true}); !errors.Is(err, render.ErrNeedsVPS) {
		t.Fatalf("err = %v, want %v", err, render.ErrNeedsVPS)
	}
}

func pack(t *testing.T, app, manifest string) *appspec.Spec {
	t.Helper()
	dir := t.TempDir()
	for name, content := range map[string]string{"app.yaml": "slug: web\n" + app, "m.yaml": manifest} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	spec, err := appspec.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = spec.Close() })

	return spec
}
