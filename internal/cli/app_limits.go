package cli

import (
	"fmt"
	"strconv"

	"github.com/spf13/cobra"

	"github.com/luchavez-technologies/larakube-go-cli/internal/limits"
)

func newAppLimitsCommand(app appFunc) *cobra.Command {
	var output string

	cmd := &cobra.Command{
		Use:     "limits [address]",
		Short:   "Show how much memory and processor time an app may use",
		Example: "  larakube app limits git.example.com\n  larakube app limits git.example.com --output json",
		Args:    cobra.MaximumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			if err := checkOutput(output); err != nil {
				return err
			}
			server, chosen, err := app(cmd, args)
			if err != nil {
				return err
			}
			read, err := limits.Read(cmd.Context(), server, chosen)
			if err != nil {
				return err
			}

			if output == outputJSON {
				return writeJSON(cmd.OutOrStdout(), struct {
					App  string `json:"app"`
					Host string `json:"host"`
					limits.Limits
				}{chosen.Name, chosen.Host, read})
			}

			rows := make([][]string, 0, len(read.Parts))
			for _, part := range read.Parts {
				rows = append(rows, []string{
					part.ID, memoryText(part.Used.MemoryMB, part.Limit.MemoryMB), coresText(part.Used.CPU, part.Limit.CPU), setBy(part),
				})
			}
			heading := fmt.Sprintf("Server: %s\nApp:    %s", server.Server, chosen.Label())

			return writeTable(cmd.OutOrStdout(), heading, []string{"Part", "Memory", "Processor", "Set by"}, rows)
		},
	}
	addOutputFlag(cmd, &output)

	return cmd
}

// coresText writes thousandths of a core as people say them: 250 is 0.25.
func coresText(used, limit *int64) string {
	cores := func(m int64) string { return strconv.FormatFloat(float64(m)/1000, 'f', -1, 64) }

	switch {
	case used != nil && limit != nil:
		return cores(*used) + " of " + cores(*limit) + " cores"
	case used != nil:
		return cores(*used) + " cores"
	case limit != nil:
		return "? of " + cores(*limit) + " cores"
	default:
		return "-"
	}
}

func setBy(part limits.Part) string {
	switch {
	case part.Chosen.MemoryMB != nil || part.Chosen.CPU != nil:
		return "You"
	case part.Limit.MemoryMB != nil || part.Limit.CPU != nil:
		return "The app"
	default:
		return "-"
	}
}
