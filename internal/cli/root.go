// Package cli defines larakube's commands.
package cli

import (
	"context"
	"errors"
	"fmt"
	"io"

	"charm.land/huh/v2"
	"github.com/spf13/cobra"

	"github.com/luchavez-technologies/larakube-go-cli/internal/kube"
)

// Exit codes. 130 is what a shell reports for a program stopped with Ctrl+C.
const (
	exitOK        = 0
	exitError     = 1
	exitCancelled = 130
)

// clientFunc opens the connection only when a command needs it, so help and version work without a server.
type clientFunc func(ctx context.Context) (*kube.Client, error)

// Execute runs larakube and returns its exit code.
func Execute(ctx context.Context, args []string, stdin io.Reader, stdout, stderr io.Writer) int {
	var opts kube.Options

	ask := asker(stdin, stderr)
	root := newRootCommand(&opts, func(ctx context.Context) (*kube.Client, error) {
		chosen, err := chooseServer(ctx, opts, ask)
		if err != nil {
			return nil, err
		}

		return kube.NewClient(chosen)
	}, ask)
	root.SetArgs(args)
	root.SetIn(stdin)
	root.SetOut(stdout)
	root.SetErr(stderr)

	err := root.ExecuteContext(ctx)
	switch {
	case err == nil:
		return exitOK
	case errors.Is(err, huh.ErrUserAborted), errors.Is(err, context.Canceled):
		_, _ = fmt.Fprintln(stderr, "Cancelled.")

		return exitCancelled
	default:
		_, _ = fmt.Fprintf(stderr, "Error: %v\n", err)

		return exitError
	}
}

func newRootCommand(opts *kube.Options, client clientFunc, ask askFunc) *cobra.Command {
	root := &cobra.Command{
		Use:           "larakube",
		Short:         "Manage apps on your own Kubernetes servers",
		Version:       version(),
		SilenceUsage:  true,
		SilenceErrors: true,
	}

	root.PersistentFlags().StringVar(&opts.Kubeconfig, "kubeconfig", "", "path to the kubeconfig file")
	root.PersistentFlags().StringVar(&opts.Context, "context", "", "server to use, as named in the kubeconfig")
	cobra.CheckErr(root.RegisterFlagCompletionFunc("context", func(*cobra.Command, []string, string) ([]cobra.Completion, cobra.ShellCompDirective) {
		names, _, err := kube.Contexts(*opts)
		if err != nil {
			return nil, cobra.ShellCompDirectiveError
		}

		return names, cobra.ShellCompDirectiveNoFileComp
	}))
	root.AddCommand(newAppCommand(client, ask), newProjectCommand(opts, client))

	return root
}
