package cli

import (
	"bytes"
	"errors"
	"fmt"

	"github.com/spf13/cobra"

	"github.com/luchavez-technologies/larakube-go-cli/internal/logs"
	"github.com/luchavez-technologies/larakube-go-cli/internal/parts"
	"github.com/luchavez-technologies/larakube-go-cli/internal/redact"
)

const (
	defaultLines = 300
	maxLines     = 2000
)

func newAppLogsCommand(app appFunc) *cobra.Command {
	var (
		part        string
		opts        logs.Options
		showSecrets bool
	)

	cmd := &cobra.Command{
		Use:   "logs [address]",
		Short: "Read the newest lines an app printed",
		Long: "Read the newest lines an app printed, set-up steps such as database migrations included.\n\n" +
			"Values on lines that name a password, token or key are hidden.",
		Example: "  larakube app logs git.example.com\n" +
			"  larakube app logs git.example.com --part worker --tail 50\n" +
			"  larakube app logs git.example.com --previous",
		Args: cobra.MaximumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			if opts.Lines < 1 || opts.Lines > maxLines {
				return fmt.Errorf("--tail is a number from 1 to %d", maxLines)
			}

			server, chosen, err := app(cmd, args)
			if err != nil {
				return err
			}
			found, err := parts.Of(cmd.Context(), server, chosen)
			if err != nil {
				return err
			}
			wanted, err := parts.Find(found, chosen, part)
			if err != nil {
				return err
			}

			var printed bytes.Buffer
			if err := logs.Read(cmd.Context(), server, wanted, opts, &printed); err != nil {
				if errors.Is(err, logs.ErrNothingRuns) || errors.Is(err, logs.ErrStarting) || errors.Is(err, logs.ErrNotRestarted) {
					return fmt.Errorf("%s %w", wanted.ShortName(chosen), err)
				}

				return err
			}
			if printed.Len() == 0 {
				_, err := fmt.Fprintln(cmd.ErrOrStderr(), "Nothing has been printed yet.")

				return err
			}
			if showSecrets {
				_, err := printed.WriteTo(cmd.OutOrStdout())

				return err
			}

			return redact.New().Copy(cmd.OutOrStdout(), &printed)
		},
	}
	cmd.Flags().StringVar(&part, "part", "", "part to read, as named by app status (default the first)")
	cmd.Flags().Int64Var(&opts.Lines, "tail", defaultLines, "how many of the newest lines to read")
	cmd.Flags().BoolVarP(&opts.Previous, "previous", "p", false, "read the run before the last restart")
	cmd.Flags().BoolVar(&opts.Timestamps, "timestamps", false, "start each line with its time")
	cmd.Flags().BoolVar(&showSecrets, "show-secrets", false, "do not hide passwords, tokens and keys")

	return cmd
}
