package cli

import (
	"encoding/json"
	"fmt"
	"io"

	"github.com/spf13/cobra"

	"github.com/luchavez-technologies/larakube-go-cli/internal/registry"
)

const (
	outputTable = "table"
	outputJSON  = "json"
)

func newAppCommand(client clientFunc, ask askFunc) *cobra.Command {
	cmd := &cobra.Command{
		Use:   "app",
		Short: "Manage installed apps",
	}
	cmd.AddCommand(newAppListCommand(client), newAppStatusCommand(client, ask))

	return cmd
}

func newAppListCommand(client clientFunc) *cobra.Command {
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

			apps, err := registry.List(cmd.Context(), server)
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
