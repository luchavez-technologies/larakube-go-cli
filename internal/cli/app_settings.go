package cli

import (
	"fmt"
	"strconv"
	"strings"
	"unicode"

	"github.com/spf13/cobra"

	"github.com/luchavez-technologies/larakube-go-cli/internal/settings"
)

func newAppSettingsCommand(app appFunc) *cobra.Command {
	var (
		output string
		values bool
	)

	cmd := &cobra.Command{
		Use:   "settings [address]",
		Short: "Show the settings someone added to an app",
		Long: "Show the settings someone added to an app, which it reads as environment variables.\n\n" +
			"Values are left out unless you ask for them. The value of a secret is never shown.",
		Example: "  larakube app settings git.example.com\n  larakube app settings git.example.com --show-values",
		Args:    cobra.MaximumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			if err := checkOutput(output); err != nil {
				return err
			}
			server, chosen, err := app(cmd, args)
			if err != nil {
				return err
			}
			read, err := settings.Read(cmd.Context(), server, chosen, values)
			if err != nil {
				return err
			}

			if output == outputJSON {
				return writeJSON(cmd.OutOrStdout(), struct {
					App  string `json:"app"`
					Host string `json:"host"`
					settings.Settings
				}{chosen.Name, chosen.Host, read})
			}
			if len(read.Settings) == 0 {
				_, err := fmt.Fprintln(cmd.ErrOrStderr(), "Nobody has added settings to this app.")

				return err
			}

			rows := make([][]string, 0, len(read.Settings))
			for _, setting := range read.Settings {
				rows = append(rows, []string{setting.Name, settingText(setting)})
			}
			heading := fmt.Sprintf("Server: %s\nApp:    %s", server.Server, chosen.Label())

			return writeTable(cmd.OutOrStdout(), heading, []string{"Name", "Value"}, rows)
		},
	}
	addOutputFlag(cmd, &output)
	cmd.Flags().BoolVar(&values, "show-values", false, "show values that are not secrets")

	return cmd
}

// settingText quotes a value with line breaks or control characters, so it can't disturb the terminal.
func settingText(setting settings.Setting) string {
	switch {
	case setting.Secret:
		return "secret"
	case setting.Value == nil:
		return "not shown"
	case *setting.Value == "" || strings.ContainsFunc(*setting.Value, func(r rune) bool { return !unicode.IsPrint(r) }):
		return strconv.Quote(*setting.Value)
	default:
		return *setting.Value
	}
}
