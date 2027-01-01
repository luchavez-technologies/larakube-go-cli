// Package cli defines larakube's commands.
package cli

import (
	"context"
	"fmt"
	"io"

	"github.com/spf13/cobra"
	"k8s.io/client-go/kubernetes"

	"github.com/luchavez-technologies/larakube-go-cli/internal/kube"
)

// clientFunc opens the connection only when a command needs it, so help and version work without a server.
type clientFunc func() (kubernetes.Interface, error)

// Execute runs larakube and returns its exit code.
func Execute(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	var opts kube.Options

	root := newRootCommand(&opts, func() (kubernetes.Interface, error) { return kube.NewClient(opts) })
	root.SetArgs(args)
	root.SetOut(stdout)
	root.SetErr(stderr)

	if err := root.ExecuteContext(ctx); err != nil {
		_, _ = fmt.Fprintf(stderr, "Error: %v\n", err)

		return 1
	}

	return 0
}

func newRootCommand(opts *kube.Options, client clientFunc) *cobra.Command {
	root := &cobra.Command{
		Use:           "larakube",
		Short:         "Manage apps on your own Kubernetes servers",
		Version:       version(),
		SilenceUsage:  true,
		SilenceErrors: true,
	}

	root.PersistentFlags().StringVar(&opts.Kubeconfig, "kubeconfig", "", "path to the kubeconfig file")
	root.PersistentFlags().StringVar(&opts.Context, "context", "", "kubeconfig context to use")
	root.AddCommand(newAppCommand(client))

	return root
}
