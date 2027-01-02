package cli

import (
	"context"
	"fmt"
	"net/http"
	"os/exec"
	"time"

	"github.com/spf13/cobra"

	"github.com/luchavez-technologies/larakube-go-cli/internal/image"
	"github.com/luchavez-technologies/larakube-go-cli/internal/kube"
	"github.com/luchavez-technologies/larakube-go-cli/internal/project"
)

func newProjectCommand(opts *kube.Options, client clientFunc) *cobra.Command {
	cmd := &cobra.Command{Use: "project", Short: "Work with the project in this folder"}
	cmd.AddCommand(newProjectDeployCommand(opts, client))

	return cmd
}

func newProjectDeployCommand(opts *kube.Options, client clientFunc) *cobra.Command {
	return &cobra.Command{
		Use:     "deploy <environment>",
		Short:   "Build the project here, send it to its server and start it",
		Example: "  larakube project deploy production",
		Args:    cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			found, err := project.Read(".")
			if err != nil {
				return err
			}
			target, err := found.Target(args[0])
			if err != nil {
				return err
			}
			// The image goes to the project's own server, so the files have to go there too.
			if opts.Context != "" && opts.Context != target.Context {
				return fmt.Errorf("%s of %s belongs to the server %s, not %s", args[0], found.Name, target.Context, opts.Context)
			}
			opts.Context = target.Context
			server, err := client(cmd.Context())
			if err != nil {
				return err
			}

			say := func(format string, values ...any) {
				_, _ = fmt.Fprintf(cmd.ErrOrStderr(), format+"\n", values...)
			}
			tools := image.Tools{Engine: engine(), SSH: "ssh", Out: cmd.ErrOrStderr()}
			to := project.Server{Client: server, Objects: server.Objects, Kinds: server.Kinds, HTTP: &http.Client{Timeout: 30 * time.Second}}
			err = project.Deploy(cmd.Context(), found, args[0], to, time.Now(), func(ctx context.Context, build image.Build) error {
				say("Building %s for %s", build.Name, build.Platform)
				if err := tools.Build(ctx, build); err != nil {
					return err
				}
				say("Sending it to %s", target.SSH.Address)
				if err := tools.Send(ctx, build.Name, target.SSH); err != nil {
					return err
				}
				say("Starting the new version")

				return nil
			})
			if err != nil {
				return err
			}
			say("%s runs on %s", found.Name, target.Context)

			return nil
		},
	}
}

// engine is the program that builds images on this computer.
func engine() string {
	if _, err := exec.LookPath("docker"); err != nil {
		if _, err := exec.LookPath("podman"); err == nil {
			return "podman"
		}
	}

	return "docker"
}
