package cli

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"time"

	"github.com/spf13/cobra"

	"github.com/luchavez-technologies/larakube-go-cli/internal/kube"
	"github.com/luchavez-technologies/larakube-go-cli/internal/lifecycle"
	"github.com/luchavez-technologies/larakube-go-cli/internal/registry"
	"github.com/luchavez-technologies/larakube-go-cli/internal/settings"
)

func newAppSetCommand(app appFunc) *cobra.Command {
	var (
		timeout time.Duration
		changes settings.Changes
	)

	cmd := newChangeCommand(app, &cobra.Command{
		Use:   "set <address>",
		Short: "Change an app's settings and restart it",
		Long: "Change an app's settings, which it reads as environment variables, and restart it.\n\n" +
			"The changes are read from standard input, so no value shows up in your shell's history or in the list of\n" +
			"running programs. Anything you leave out stays as it is:\n\n" +
			`  {"set": {"MAIL_FROM": "hello@example.com"}, "secret": {"MAIL_PASSWORD": "..."}, "unset": ["OLD_NAME"]}` + "\n\n" +
			"What is under \"secret\" is kept as a secret and never shown again.",
		Example: "  larakube app set git.example.com < changes.json",
	}, func(ctx context.Context, server *kube.Client, chosen registry.App, report lifecycle.Report) ([]lifecycle.Part, error) {
		return settings.Save(ctx, server, chosen, changes, timeout, report)
	})
	// Standard input has the changes, so it can't answer a question as well.
	cmd.Args = cobra.ExactArgs(1)
	cmd.PreRunE = func(cmd *cobra.Command, _ []string) (err error) {
		changes, err = readChanges(cmd.InOrStdin())

		return err
	}
	cmd.Flags().DurationVar(&timeout, "timeout", 5*time.Minute, "how long to wait for each part to be ready")

	return cmd
}

// readChanges never repeats what it read: it may be a password in the wrong place.
func readChanges(from io.Reader) (settings.Changes, error) {
	var changes settings.Changes

	decoder := json.NewDecoder(from)
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&changes); err != nil {
		return changes, errors.New(`the changes are not written as {"set": {}, "secret": {}, "unset": []}, with every value as text`)
	}
	if err := decoder.Decode(&struct{}{}); !errors.Is(err, io.EOF) {
		return changes, errors.New("there is something after the changes")
	}
	if err := changes.Check(); err != nil {
		return changes, fmt.Errorf("these changes can't be saved: %w", err)
	}

	return changes, nil
}
