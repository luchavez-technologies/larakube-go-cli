package cli

import (
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/spf13/cobra"

	"github.com/luchavez-technologies/larakube-go-cli/internal/kube"
)

var commandName = regexp.MustCompile(`^[a-z][a-z0-9-]*$`)

// The rules of docs/decisions/0002 that a program can check.
func TestEveryCommandFollowsTheConventions(t *testing.T) {
	t.Parallel()

	walk(newRootCommand(&kube.Options{}, nil, nil), func(cmd *cobra.Command) {
		t.Run(cmd.CommandPath(), func(t *testing.T) {
			t.Parallel()

			for _, name := range append([]string{cmd.Name()}, cmd.Aliases...) {
				if !commandName.MatchString(name) {
					t.Errorf("%q is not a plain lowercase word", name)
				}
			}
			if cmd.Short == "" || strings.HasSuffix(cmd.Short, ".") {
				t.Errorf("Short is %q, want a description without a full stop", cmd.Short)
			}
			if cmd.Flags().Lookup("json") != nil {
				t.Error("use --output json instead of --json")
			}
			if !cmd.Runnable() {
				return
			}
			if !strings.Contains(cmd.Example, cmd.CommandPath()) {
				t.Errorf("Example does not show %q", cmd.CommandPath())
			}
			if cmd.Args == nil {
				t.Error("Args is not set, so a mistyped argument would be ignored")
			}
			if readsData(cmd) && cmd.Flags().Lookup("output") == nil {
				t.Error("prints data but has no --output")
			}
		})
	})
}

func walk(cmd *cobra.Command, visit func(*cobra.Command)) {
	visit(cmd)
	for _, child := range cmd.Commands() {
		walk(child, visit)
	}
}

func readsData(cmd *cobra.Command) bool {
	return slices.Contains([]string{"list", "status", "limits", "settings", "set", "pause", "resume", "restart", "output"}, cmd.Name())
}
