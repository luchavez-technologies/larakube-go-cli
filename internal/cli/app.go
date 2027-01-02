package cli

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"slices"

	"github.com/spf13/cobra"

	"github.com/luchavez-technologies/larakube-go-cli/internal/kube"
	"github.com/luchavez-technologies/larakube-go-cli/internal/parts"
	"github.com/luchavez-technologies/larakube-go-cli/internal/registry"
)

const (
	outputTable = "table"
	outputJSON  = "json"
)

// appFunc connects to the server and finds the app a command is about: the one named in args, or the one picked.
type appFunc func(cmd *cobra.Command, args []string) (*kube.Client, registry.App, error)

func newAppCommand(client clientFunc, ask askFunc) *cobra.Command {
	var namespace string

	cmd := &cobra.Command{
		Use:   "app",
		Short: "Manage installed apps",
	}
	cmd.PersistentFlags().StringVarP(&namespace, "namespace", "n", "", "only the apps in this namespace")

	app := func(cmd *cobra.Command, args []string) (*kube.Client, registry.App, error) {
		if len(args) == 0 && ask == nil {
			return nil, registry.App{}, fmt.Errorf("say which app: %s <address>", cmd.CommandPath())
		}
		server, err := client(cmd.Context())
		if err != nil {
			return nil, registry.App{}, err
		}
		apps, err := registry.List(cmd.Context(), server, namespace)
		if err != nil {
			return nil, registry.App{}, err
		}
		chosen, err := chooseApp(cmd.Context(), apps, args, ask)

		return server, chosen, err
	}
	cmd.AddCommand(
		newAppListCommand(client, &namespace), newAppStatusCommand(app), newAppLogsCommand(app), newAppLimitsCommand(app),
		newAppSettingsCommand(app), newAppSetCommand(app),
		newAppPauseCommand(app, ask), newAppResumeCommand(app), newAppRestartCommand(app),
		newAppRunCommand(app), newAppOutputCommand(app), newAppCancelCommand(app),
	)

	return cmd
}

// appPart finds the app a command is about and one of its parts.
func appPart(cmd *cobra.Command, app appFunc, args []string, part string) (*kube.Client, registry.App, parts.Part, error) {
	server, chosen, err := app(cmd, args)
	if err != nil {
		return nil, registry.App{}, parts.Part{}, err
	}
	found, err := parts.Of(cmd.Context(), server, chosen)
	if err != nil {
		return nil, registry.App{}, parts.Part{}, err
	}
	wanted, err := parts.Find(found, chosen, part)

	return server, chosen, wanted, err
}

func newAppListCommand(client clientFunc, namespace *string) *cobra.Command {
	var output string

	cmd := &cobra.Command{
		Use:     "list",
		Aliases: []string{"ls"},
		Short:   "List the apps installed on a server",
		Example: "  larakube app list\n  larakube app list --context my-server --output json",
		Args:    cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			if err := checkOutput(output); err != nil {
				return err
			}

			server, err := client(cmd.Context())
			if err != nil {
				return err
			}

			apps, err := registry.List(cmd.Context(), server, *namespace)
			if err != nil {
				return err
			}

			if output == outputJSON {
				return writeJSON(cmd.OutOrStdout(), apps)
			}
			if len(apps) == 0 {
				_, err := fmt.Fprintln(cmd.ErrOrStderr(), "No apps are installed on this server.")

				return err
			}

			return writeAppTable(cmd.OutOrStdout(), server.Server, apps)
		},
	}
	addOutputFlag(cmd, &output)

	return cmd
}

// chooseApp finds the app named in args, or asks for one.
func chooseApp(ctx context.Context, apps []registry.App, args []string, ask askFunc) (registry.App, error) {
	if len(args) > 0 {
		return registry.Find(apps, args[0])
	}
	if len(apps) == 0 {
		return registry.App{}, errors.New("no apps are installed on this server")
	}

	labels := make([]string, len(apps))
	for i, app := range apps {
		labels[i] = app.Label()
		if slices.Contains(labels[:i], labels[i]) {
			labels[i] += " (" + app.Instance + ")"
		}
	}
	label, err := ask(ctx, "Which app?", labels, "")
	if err != nil {
		return registry.App{}, err
	}

	return apps[slices.Index(labels, label)], nil
}

func writeAppTable(w io.Writer, server string, apps []registry.App) error {
	rows := make([][]string, 0, len(apps))
	for _, app := range apps {
		rows = append(rows, []string{app.Name, orDash(app.Host), orDash(app.Version), orDash(app.Namespace)})
	}

	return writeTable(w, "Server: "+server, []string{"App", "Address", "Version", "Namespace"}, rows)
}

func addOutputFlag(cmd *cobra.Command, output *string) {
	cmd.Flags().StringVarP(output, "output", "o", outputTable, "output format: table or json")
	cobra.CheckErr(cmd.RegisterFlagCompletionFunc("output", cobra.FixedCompletions(
		[]cobra.Completion{outputTable, outputJSON}, cobra.ShellCompDirectiveNoFileComp,
	)))
}

func checkOutput(output string) error {
	if output != outputTable && output != outputJSON {
		return fmt.Errorf("unknown output %q: use %s or %s", output, outputTable, outputJSON)
	}

	return nil
}

func writeJSON(w io.Writer, value any) error {
	encoder := json.NewEncoder(w)
	encoder.SetIndent("", "  ")

	return encoder.Encode(value)
}

func orDash(value string) string {
	if value == "" {
		return "-"
	}

	return value
}
