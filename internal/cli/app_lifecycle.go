package cli

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"charm.land/huh/v2"
	"github.com/spf13/cobra"

	"github.com/luchavez-technologies/larakube-go-cli/internal/kube"
	"github.com/luchavez-technologies/larakube-go-cli/internal/lifecycle"
	"github.com/luchavez-technologies/larakube-go-cli/internal/registry"
)

// changeFunc changes an app and says what happened to each part, also when some of them failed.
type changeFunc func(ctx context.Context, server *kube.Client, app registry.App, report lifecycle.Report) ([]lifecycle.Part, error)

func newAppPauseCommand(app appFunc, ask askFunc) *cobra.Command {
	var yes bool

	cmd := newChangeCommand(app, &cobra.Command{
		Use:     "pause [address]",
		Short:   "Stop an app and its scheduled jobs, and keep its data",
		Example: "  larakube app pause git.example.com\n  larakube app pause git.example.com --yes --output json",
	}, func(ctx context.Context, server *kube.Client, chosen registry.App, report lifecycle.Report) ([]lifecycle.Part, error) {
		if !yes {
			if err := confirmPause(ctx, ask, chosen); err != nil {
				return nil, err
			}
		}

		return lifecycle.Pause(ctx, server, chosen, report)
	})
	cmd.Flags().BoolVar(&yes, "yes", false, "pause without asking first")

	return cmd
}

func newAppResumeCommand(app appFunc) *cobra.Command {
	return newChangeCommand(app, &cobra.Command{
		Use:     "resume [address]",
		Short:   "Start a paused app again, as it was",
		Example: "  larakube app resume git.example.com\n  larakube app resume git.example.com --output json",
	}, func(ctx context.Context, server *kube.Client, chosen registry.App, report lifecycle.Report) ([]lifecycle.Part, error) {
		return lifecycle.Resume(ctx, server, chosen, report)
	})
}

func newAppRestartCommand(app appFunc) *cobra.Command {
	var timeout time.Duration

	cmd := newChangeCommand(app, &cobra.Command{
		Use:     "restart [address]",
		Short:   "Give each part of an app new copies, one part at a time",
		Example: "  larakube app restart git.example.com\n  larakube app restart git.example.com --timeout 10m",
	}, func(ctx context.Context, server *kube.Client, chosen registry.App, report lifecycle.Report) ([]lifecycle.Part, error) {
		return lifecycle.Restart(ctx, server, chosen, timeout, report)
	})
	cmd.Flags().DurationVar(&timeout, "timeout", 5*time.Minute, "how long to wait for each part to be ready")

	return cmd
}

// newChangeCommand fills in what every command that changes an app does the same way.
func newChangeCommand(app appFunc, cmd *cobra.Command, change changeFunc) *cobra.Command {
	var output string

	cmd.Args = cobra.MaximumNArgs(1)
	cmd.RunE = func(cmd *cobra.Command, args []string) error {
		if err := checkOutput(output); err != nil {
			return err
		}
		server, chosen, err := app(cmd, args)
		if err != nil {
			return err
		}

		done, changeErr := change(cmd.Context(), server, chosen, func(format string, args ...any) {
			_, _ = fmt.Fprintf(cmd.ErrOrStderr(), format+"\n", args...)
		})
		if len(done) == 0 {
			return changeErr
		}

		if output == outputJSON {
			err = writeJSON(cmd.OutOrStdout(), struct {
				App   string           `json:"app"`
				Host  string           `json:"host"`
				Parts []lifecycle.Part `json:"parts"`
			}{chosen.Name, chosen.Host, done})
		} else {
			rows := make([][]string, 0, len(done))
			for _, part := range done {
				change := string(part.Change)
				rows = append(rows, []string{
					strings.TrimSuffix(part.Name, "-"+chosen.Instance), strings.ToUpper(change[:1]) + change[1:], orDash(part.Reason),
				})
			}
			heading := fmt.Sprintf("Server: %s\nApp:    %s", server.Server, chosen.Label())
			err = writeTable(cmd.OutOrStdout(), heading, []string{"Part", "Result", "Reason"}, rows)
		}

		return errors.Join(changeErr, err)
	}
	addOutputFlag(cmd, &output)

	return cmd
}

func confirmPause(ctx context.Context, ask askFunc, app registry.App) error {
	if ask == nil {
		return fmt.Errorf("pausing stops %s until it is resumed: add --yes to do it", app.Label())
	}

	const yes, no = "Pause it", "Leave it running"
	answer, err := ask(ctx, fmt.Sprintf("Pause %s? Nobody can use it until you resume it.", app.Label()), []string{yes, no}, no)
	if err == nil && answer != yes {
		err = huh.ErrUserAborted
	}

	return err
}
