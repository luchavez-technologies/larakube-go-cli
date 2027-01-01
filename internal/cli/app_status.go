package cli

import (
	"fmt"
	"io"
	"strconv"
	"strings"
	"time"

	"github.com/spf13/cobra"
	"k8s.io/apimachinery/pkg/util/duration"

	"github.com/luchavez-technologies/larakube-go-cli/internal/health"
	"github.com/luchavez-technologies/larakube-go-cli/internal/registry"
)

func newAppStatusCommand(app appFunc) *cobra.Command {
	var output string

	cmd := &cobra.Command{
		Use:     "status [address]",
		Short:   "Show how the parts of an app are doing",
		Example: "  larakube app status git.example.com\n  larakube app status git.example.com --output json",
		Args:    cobra.MaximumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			if err := checkOutput(output); err != nil {
				return err
			}

			server, chosen, err := app(cmd, args)
			if err != nil {
				return err
			}
			parts, err := health.Check(cmd.Context(), server, chosen)
			if err != nil {
				return err
			}

			if output == outputJSON {
				return writeJSON(cmd.OutOrStdout(), struct {
					App   string        `json:"app"`
					Host  string        `json:"host"`
					Parts []health.Part `json:"parts"`
				}{chosen.Name, chosen.Host, parts})
			}

			heading := fmt.Sprintf("Server: %s\nApp:    %s", server.Server, chosen.Label())

			return writeStatusTable(cmd.OutOrStdout(), heading, chosen, parts, time.Now())
		},
	}
	addOutputFlag(cmd, &output)

	return cmd
}

func writeStatusTable(w io.Writer, heading string, app registry.App, parts []health.Part, now time.Time) error {
	var rows [][]string
	for _, part := range parts {
		name := strings.TrimSuffix(part.Name, "-"+app.Instance)
		ready := fmt.Sprintf("%d/%d", part.Ready, part.Wanted)

		if len(part.Copies) == 0 {
			rows = append(rows, []string{name, emptyPart(part), ready, "-", "-", "-"})
		}
		for _, one := range part.Copies {
			rows = append(rows, []string{
				name, stateText(one), ready, strconv.Itoa(int(one.Restarts)),
				memoryText(one.MemoryUsedMB, part.MemoryLimitMB), endText(one.LastEnd, now),
			})
		}
	}

	return writeTable(w, heading, []string{"Part", "Status", "Ready", "Restarts", "Memory", "Last stop"}, rows)
}

func emptyPart(part health.Part) string {
	switch {
	case part.Missing:
		return "Missing"
	case part.Wanted == 0:
		return "Paused"
	default:
		return "Starting"
	}
}

func stateText(one health.Copy) string {
	text := map[health.State]string{
		health.Running:  "Running",
		health.Starting: "Starting",
		health.Failing:  "Failing",
		health.NoImage:  "Image not found",
		health.NoRoom:   "No room",
	}[one.State]

	switch {
	case one.Step != "":
		return fmt.Sprintf("%s at %s (%s)", text, one.Step, one.Reason)
	case one.State == health.Failing:
		return fmt.Sprintf("%s (%s)", text, one.Reason)
	default:
		return text
	}
}

func memoryText(used, limit *int64) string {
	switch {
	case used != nil && limit != nil:
		return fmt.Sprintf("%d of %d MB", *used, *limit)
	case used != nil:
		return fmt.Sprintf("%d MB", *used)
	case limit != nil:
		return fmt.Sprintf("? of %d MB", *limit)
	default:
		return "-"
	}
}

func endText(end *health.End, now time.Time) string {
	if end == nil {
		return "-"
	}

	text := fmt.Sprintf("%s, exit %d", end.Reason, end.ExitCode)
	if end.At != nil {
		text += ", " + duration.HumanDuration(now.Sub(*end.At)) + " ago"
	}

	return text
}
