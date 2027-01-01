package cli

import (
	"strings"
	"testing"

	"charm.land/lipgloss/v2"
)

func TestDrawTableFitsTheTerminal(t *testing.T) {
	t.Parallel()

	rows := [][]string{{"gitea", "a-rather-long-address.example.com", "1.2.3", "larakube-gitea"}}
	headers := []string{"App", "Address", "Version", "Namespace"}

	wide := drawTable(200, headers, rows)
	if !strings.Contains(wide, "a-rather-long-address.example.com") || lipgloss.Width(wide) >= 200 {
		t.Errorf("a table with room to spare was cut or stretched:\n%s", wide)
	}
	if narrow := drawTable(40, headers, rows); lipgloss.Width(narrow) > 40 {
		t.Errorf("a table is %d wide in a terminal of 40:\n%s", lipgloss.Width(narrow), narrow)
	}
}
