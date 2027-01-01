package cli

import (
	"fmt"
	"io"
	"os"
	"strings"
	"text/tabwriter"

	"charm.land/lipgloss/v2"
	"charm.land/lipgloss/v2/table"
	"golang.org/x/term"
)

// writeTable draws a bordered table for a person at a terminal, and plain columns for a script or a file.
// The heading above it is for the person alone.
func writeTable(w io.Writer, heading string, headers []string, rows [][]string) error {
	if width, ok := terminalWidth(w); ok {
		_, err := lipgloss.Fprintln(w, heading+"\n"+drawTable(width, headers, rows))

		return err
	}

	columns := tabwriter.NewWriter(w, 0, 0, 3, ' ', 0)
	_, _ = fmt.Fprintln(columns, strings.ToUpper(strings.Join(headers, "\t")))
	for _, row := range rows {
		_, _ = fmt.Fprintln(columns, strings.Join(row, "\t"))
	}

	return columns.Flush()
}

func drawTable(width int, headers []string, rows [][]string) string {
	cell := lipgloss.NewStyle().Padding(0, 1)
	header := cell.Bold(true)

	drawn := table.New().
		Headers(headers...).
		Rows(rows...).
		Border(lipgloss.RoundedBorder()).
		BorderStyle(lipgloss.NewStyle().Faint(true)).
		StyleFunc(func(row, _ int) lipgloss.Style {
			if row == table.HeaderRow {
				return header
			}

			return cell
		})

	// A width also stretches a small table, so it is set only for one that would not fit.
	if width > 0 && lipgloss.Width(drawn.Render()) > width {
		drawn.Width(width)
	}

	return drawn.Render()
}

func terminalWidth(stream any) (width int, ok bool) {
	file, isFile := stream.(*os.File)
	if !isFile || !term.IsTerminal(int(file.Fd())) {
		return 0, false
	}

	width, _, err := term.GetSize(int(file.Fd()))
	if err != nil {
		return 0, true
	}

	return width, true
}

func isTerminal(stream any) bool {
	_, ok := terminalWidth(stream)

	return ok
}
