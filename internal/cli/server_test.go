package cli

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/luchavez-technologies/larakube-go-cli/internal/kube"
)

const (
	oneServer  = "apiVersion: v1\nkind: Config\ncurrent-context: home\ncontexts:\n- {name: home, context: {cluster: home}}\n"
	twoServers = oneServer + "- {name: away, context: {cluster: away}}\n"
)

func TestChooseServer(t *testing.T) {
	t.Parallel()

	tests := map[string]struct {
		kubeconfig string
		context    string
		script     bool
		want       string
		wantAsked  bool
	}{
		"asks when there are several":     {kubeconfig: twoServers, want: "away", wantAsked: true},
		"does not ask about the only one": {kubeconfig: oneServer},
		"does not ask when one was named": {kubeconfig: twoServers, context: "home", want: "home"},
		"never asks a script":             {kubeconfig: twoServers, script: true},
	}

	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			path := filepath.Join(t.TempDir(), "config")
			if err := os.WriteFile(path, []byte(tt.kubeconfig), 0o600); err != nil {
				t.Fatal(err)
			}

			asked := false
			ask := func(_ context.Context, _ string, options []string, current string) (string, error) {
				asked = true
				if !slices.Equal(options, []string{"away", "home"}) || current != "home" {
					t.Errorf("asked with %v, starting on %q", options, current)
				}

				return "away", nil
			}
			if tt.script {
				ask = nil
			}

			got, err := chooseServer(t.Context(), kube.Options{Kubeconfig: path, Context: tt.context}, ask)
			if err != nil {
				t.Fatal(err)
			}
			if got.Context != tt.want || asked != tt.wantAsked {
				t.Errorf("context = %q, asked = %v; want %q, %v", got.Context, asked, tt.want, tt.wantAsked)
			}
		})
	}
}

func TestAskerNeedsATerminal(t *testing.T) {
	t.Parallel()

	file, err := os.Create(filepath.Join(t.TempDir(), "file"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = file.Close() })

	if asker(file, file) != nil {
		t.Error("a file was taken for a person")
	}
}
