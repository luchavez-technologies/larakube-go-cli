package cli

import (
	"bytes"
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"io"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/luchavez-technologies/larakube-go-cli/internal/kube"
	"github.com/luchavez-technologies/larakube-go-cli/internal/parts"
	"github.com/luchavez-technologies/larakube-go-cli/internal/redact"
	"github.com/luchavez-technologies/larakube-go-cli/internal/runs"
)

const (
	maxRunTime = time.Hour
	// maxOutput is how much of a run's output is read back at most.
	maxOutput = 256 << 10
)

func newAppRunCommand(app appFunc) *cobra.Command {
	var (
		part, id            string
		timeout             time.Duration
		detach, showSecrets bool
	)

	cmd := &cobra.Command{
		Use:   "run [address] -- <command>",
		Short: "Run a command inside an app",
		Long: "Run a command inside an app, in the container the app itself runs in.\n\n" +
			"The command goes on when you close this program: read it again with larakube app output. " +
			"One argument after -- is read by a shell, so it can use pipes. Several are passed on as they are.\n\n" +
			"Values on lines that name a password, token or key are hidden.",
		Example: "  larakube app run shop.example.com -- php artisan migrate --force\n" +
			"  larakube app run shop.example.com --part worker -- 'ls storage | wc -l'\n" +
			"  larakube app run shop.example.com --detach -- php artisan import",
		Args: func(cmd *cobra.Command, args []string) error {
			dash := cmd.ArgsLenAtDash()
			if dash < 0 || dash == len(args) {
				return fmt.Errorf("say what to run after two dashes: %s <address> -- <command>", cmd.CommandPath())
			}
			if dash > 1 {
				return errors.New("only the app's address goes before the two dashes")
			}

			return nil
		},
		RunE: func(cmd *cobra.Command, args []string) error {
			if timeout < time.Second || timeout > maxRunTime {
				return fmt.Errorf("--timeout is from 1s to %s", maxRunTime)
			}
			if id == "" {
				id = strings.ToLower(rand.Text())
			}
			if err := runs.CheckID(id); err != nil {
				return err
			}

			dash := cmd.ArgsLenAtDash()
			server, chosen, wanted, err := appPart(cmd, app, args[:dash], part)
			if err != nil {
				return err
			}
			if err := runs.Start(cmd.Context(), server, server.Exec, wanted, id, shellLine(args[dash:]), timeout); err != nil {
				return aboutPart(err, wanted.ShortName(chosen))
			}

			again := fmt.Sprintf("larakube app output %s --run %s", chosen.Host, id)
			if part != "" {
				again += " --part " + part
			}
			if detach {
				_, err := fmt.Fprintf(cmd.ErrOrStderr(), "It runs. Read it with: %s\n", again)

				return err
			}

			result, err := follow(cmd, server, wanted, id, showSecrets)
			if errors.Is(err, context.Canceled) {
				_, _ = fmt.Fprintf(cmd.ErrOrStderr(), "The command goes on. Read it with: %s\n", again)
			}
			if err != nil {
				return aboutPart(err, wanted.ShortName(chosen))
			}

			return result.Err(timeout)
		},
	}
	cmd.Flags().StringVar(&part, "part", "", "part to run it in, as named by app status (default the first)")
	cmd.Flags().DurationVar(&timeout, "timeout", 30*time.Minute, "stop the command after this long")
	cmd.Flags().BoolVarP(&detach, "detach", "d", false, "start the command and return at once")
	cmd.Flags().StringVar(&id, "id", "", "name this run: a name that was used before starts nothing (default a random one)")
	cmd.Flags().BoolVar(&showSecrets, "show-secrets", false, "do not hide passwords, tokens and keys")

	return cmd
}

func newAppOutputCommand(app appFunc) *cobra.Command {
	var (
		part, id, output string
		showSecrets      bool
	)

	cmd := &cobra.Command{
		Use:   "output [address]",
		Short: "Read what a command started with app run printed, and how it ended",
		Long: "Read the newest output of a command started with app run, and how it ended.\n\n" +
			"It is kept inside the app for about two hours, or until the app restarts.",
		Example: "  larakube app output shop.example.com --run import-1\n" +
			"  larakube app output shop.example.com --run import-1 --output json",
		Args: cobra.MaximumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			if err := errors.Join(checkOutput(output), runs.CheckID(id)); err != nil {
				return err
			}
			server, chosen, wanted, err := appPart(cmd, app, args, part)
			if err != nil {
				return err
			}
			result, err := runs.ReadEnd(cmd.Context(), server, server.Exec, wanted, id, maxOutput)
			if errors.Is(err, runs.ErrNotFound) && output == outputJSON {
				// A program has to tell this from a server that doesn't answer.
				return writeRun(cmd, id, runs.Lost, nil, aboutPart(err, wanted.ShortName(chosen)), "")
			}
			if err != nil {
				return aboutPart(err, wanted.ShortName(chosen))
			}

			printed := result.Output
			if !showSecrets {
				var hidden bytes.Buffer
				if err := redact.New().Copy(&hidden, bytes.NewReader(printed)); err != nil {
					return err
				}
				printed = hidden.Bytes()
			}

			if output == outputJSON {
				var exitCode *int
				if result.State == runs.Ended {
					exitCode = &result.ExitCode
				}

				return writeRun(cmd, id, result.State, exitCode, result.Err(0), string(printed))
			}

			if _, err := cmd.OutOrStdout().Write(printed); err != nil {
				return err
			}
			if result.State == runs.Running {
				_, err := fmt.Fprintln(cmd.ErrOrStderr(), "It is still running.")

				return err
			}

			return result.Err(0)
		},
	}
	cmd.Flags().StringVar(&id, "run", "", "the run to read, as app run named it")
	cobra.CheckErr(cmd.MarkFlagRequired("run"))
	cmd.Flags().StringVar(&part, "part", "", "part it runs in, as named by app status (default the first)")
	cmd.Flags().BoolVar(&showSecrets, "show-secrets", false, "do not hide passwords, tokens and keys")
	addOutputFlag(cmd, &output)

	return cmd
}

func writeRun(cmd *cobra.Command, id string, state runs.State, exitCode *int, why error, printed string) error {
	reason := ""
	if why != nil {
		reason = why.Error()
	}

	return writeJSON(cmd.OutOrStdout(), struct {
		Run      string     `json:"run"`
		State    runs.State `json:"state"`
		ExitCode *int       `json:"exit_code"`
		Reason   string     `json:"reason,omitempty"`
		Output   string     `json:"output"`
	}{id, state, exitCode, reason, printed})
}

func newAppCancelCommand(app appFunc) *cobra.Command {
	var part, id string

	cmd := &cobra.Command{
		Use:     "cancel [address]",
		Short:   "Stop a command started with app run",
		Example: "  larakube app cancel shop.example.com --run import-1",
		Args:    cobra.MaximumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			if err := runs.CheckID(id); err != nil {
				return err
			}
			server, chosen, wanted, err := appPart(cmd, app, args, part)
			if err != nil {
				return err
			}

			return aboutPart(runs.Stop(cmd.Context(), server, server.Exec, wanted, id), wanted.ShortName(chosen))
		},
	}
	cmd.Flags().StringVar(&id, "run", "", "the run to stop, as app run named it")
	cobra.CheckErr(cmd.MarkFlagRequired("run"))
	cmd.Flags().StringVar(&part, "part", "", "part it runs in, as named by app status (default the first)")

	return cmd
}

// follow prints a run as it goes, one whole line at a time so that credentials can be hidden.
func follow(cmd *cobra.Command, server *kube.Client, part parts.Part, id string, showSecrets bool) (runs.Result, error) {
	if showSecrets {
		return runs.Follow(cmd.Context(), server, server.Exec, part, id, cmd.OutOrStdout())
	}

	lines, printed := io.Pipe()
	done := make(chan error, 1)
	go func() {
		err := redact.New().Copy(cmd.OutOrStdout(), lines)
		_ = lines.CloseWithError(err)
		done <- err
	}()
	result, err := runs.Follow(cmd.Context(), server, server.Exec, part, id, printed)
	_ = printed.Close()

	return result, errors.Join(err, <-done)
}

// aboutPart starts an error that says something about a part with its name.
func aboutPart(err error, name string) error {
	if errors.Is(err, runs.ErrNotRunning) || errors.Is(err, runs.ErrNotFound) {
		return fmt.Errorf("%s %w", name, err)
	}

	return err
}

// shellLine is what a shell reads: one argument as it was typed, several each kept whole.
func shellLine(args []string) string {
	if len(args) == 1 {
		return args[0]
	}

	quoted := make([]string, len(args))
	for i, arg := range args {
		quoted[i] = "'" + strings.ReplaceAll(arg, "'", `'\''`) + "'"
	}

	return strings.Join(quoted, " ")
}
