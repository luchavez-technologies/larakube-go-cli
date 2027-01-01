package redact_test

import (
	"strings"
	"testing"

	"github.com/luchavez-technologies/larakube-go-cli/internal/redact"
)

func TestCopy(t *testing.T) {
	t.Parallel()

	for _, tt := range []struct{ name, in, want string }{
		{"a label", "Password: hunter2\n", "Password: ••••••\n"},
		{"after the time", "2026-01-01T10:20:30Z API key: abc\n", "2026-01-01T10:20:30Z API key: ••••••\n"},
		{"on the next line", "Your token:\n\nabc\ndone\n", "Your token:\n\n••••••\ndone\n"},
		{"JSON", `{"password":"hunter2"}` + "\n", `{"password": ••••••` + "\n"},
		{"a pair", "GET /?token=abc&page=2\n", "GET /?token=••••••&page=2\n"},
		{"a quoted pair", `db_password="a b" ok` + "\n", `db_password=•••••• ok` + "\n"},
		{"a label before it", "Admin: password Pw-1\n", "Admin: ••••••\n"},
		{"a path further on", "expiration: revoked lease: lease_id=auth/token/create\n", "expiration: revoked lease: lease_id=auth/token/create\n"},
		{"in color", "\x1b[31mSecret: x\x1b[0m\n", "Secret: ••••••\n"},
		{"a sentence", "The token is old. Reason: expired\n", "The token is old. Reason: expired\n"},
		{"an address", "token from https://example.com\n", "token from https://example.com\n"},
		{"an ordinary line", "Listening on port 8080: ready\n", "Listening on port 8080: ready\n"},
		{"no last newline", "ready", "ready\n"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			var out strings.Builder
			if err := redact.New().Copy(&out, strings.NewReader(tt.in)); err != nil {
				t.Fatal(err)
			}
			if out.String() != tt.want {
				t.Errorf("got %q, want %q", out.String(), tt.want)
			}
		})
	}
}

func FuzzCopyHidesALabelledValue(f *testing.F) {
	f.Add("2026-01-01T10:20:30Z ")
	f.Add("[info] ")

	f.Fuzz(func(t *testing.T, before string) {
		if strings.ContainsAny(before, ":'`\n\r") || strings.Contains(before, "hunter2") {
			t.Skip()
		}

		var out strings.Builder
		if err := redact.New().Copy(&out, strings.NewReader(before+" password: hunter2")); err != nil {
			t.Fatal(err)
		}
		if strings.Contains(out.String(), "hunter2") {
			t.Errorf("the password is still in %q", out.String())
		}
	})
}
