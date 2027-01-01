package cli

import (
	"context"
	"io"
	"os"
	"slices"

	"charm.land/huh/v2"

	"github.com/luchavez-technologies/larakube-go-cli/internal/kube"
)

// askFunc asks a person to pick one of the options, starting on the current one.
type askFunc func(ctx context.Context, title string, options []string, current string) (string, error)

// chooseServer names the server to use. A script, or a person with only one server, is never asked.
func chooseServer(ctx context.Context, opts kube.Options, ask askFunc) (kube.Options, error) {
	if opts.Context != "" || ask == nil {
		return opts, nil
	}

	servers, current, err := kube.Contexts(opts)
	if err != nil || len(servers) < 2 {
		return opts, err
	}

	opts.Context, err = ask(ctx, "Which server?", servers, current)

	return opts, err
}

// asker returns nil unless a person is there to answer. Questions go to stderr, so stdout stays data.
func asker(stdin io.Reader, stderr io.Writer) askFunc {
	if !isTerminal(stdin) || !isTerminal(stderr) {
		return nil
	}

	return func(ctx context.Context, title string, options []string, current string) (string, error) {
		choice := options[0]
		if slices.Contains(options, current) {
			choice = current
		}

		err := huh.NewForm(huh.NewGroup(
			huh.NewSelect[string]().Title(title).Options(huh.NewOptions(options...)...).Value(&choice),
		)).
			WithInput(stdin).
			WithOutput(stderr).
			WithAccessible(os.Getenv("ACCESSIBLE") != "").
			RunWithContext(ctx)

		return choice, err
	}
}
