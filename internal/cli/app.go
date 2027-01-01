package cli

import (
	"encoding/json"
	"fmt"
	"io"
	"text/tabwriter"

	"github.com/spf13/cobra"

	"github.com/luchavez-technologies/larakube-go-cli/internal/registry"
)

const (
	outputTable = "table"
	outputJSON  = "json"
)

func newAppCommand(client clientFunc) *cobra.Command {
	cmd := &cobra.Command{
		Use:   "app",
		Short: "Manage installed apps",
	}
	cmd.AddCommand(newAppListCommand(client))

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
			if output != outputTable && output != outputJSON {
				return fmt.Errorf("unknown output %q: use %s or %s", output, outputTable, outputJSON)
			}

			clientset, err := client()
			if err != nil {
				return err
			}

			apps, err := registry.List(cmd.Context(), clientset)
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

			return writeAppTable(cmd.OutOrStdout(), apps)
		},
	}
	cmd.Flags().StringVarP(&output, "output", "o", outputTable, "output format: table or json")
	cobra.CheckErr(cmd.RegisterFlagCompletionFunc("output", cobra.FixedCompletions(
		[]cobra.Completion{outputTable, outputJSON}, cobra.ShellCompDirectiveNoFileComp,
	)))

	return cmd
}

func writeAppTable(w io.Writer, apps []registry.App) error {
	table := tabwriter.NewWriter(w, 0, 0, 3, ' ', 0)
	_, _ = fmt.Fprintln(table, "APP\tADDRESS\tVERSION\tNAMESPACE")
	for _, app := range apps {
		_, _ = fmt.Fprintf(table, "%s\t%s\t%s\t%s\n", app.Name, orDash(app.Host), orDash(app.Version), orDash(app.Namespace))
	}

	return table.Flush()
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
