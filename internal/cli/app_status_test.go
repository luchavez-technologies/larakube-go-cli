package cli

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/luchavez-technologies/larakube-go-cli/internal/health"
	"github.com/luchavez-technologies/larakube-go-cli/internal/registry"
)

func TestAppStatusNeedsAnAppFromAScript(t *testing.T) {
	t.Parallel()

	if _, _, err := run(t, noServer, "app", "status"); err == nil || !strings.Contains(err.Error(), "which app") {
		t.Errorf("err = %v, want one that asks for the app", err)
	}
}

func TestChooseAppTellsTwoUnnamedOnesApart(t *testing.T) {
	t.Parallel()

	apps := []registry.App{{Name: "dns", Instance: "one"}, {Name: "dns", Instance: "two"}}
	got, err := chooseApp(t.Context(), apps, nil, func(_ context.Context, _ string, options []string, _ string) (string, error) {
		return options[1], nil
	})
	if err != nil || got.Instance != "two" {
		t.Errorf("chose %+v, err = %v, want the second", got, err)
	}
}

func TestWriteStatusTable(t *testing.T) {
	t.Parallel()

	now := time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC)
	stopped := now.Add(-5 * time.Minute)
	used, limit := int64(121), int64(352)

	var out strings.Builder
	err := writeStatusTable(&out, "", registry.App{Instance: "blog-example-com"}, []health.Part{
		{Name: "web-blog-example-com", Wanted: 1, Ready: 1, MemoryLimitMB: &limit, Copies: []health.Copy{{
			State: health.Running, Restarts: 2, MemoryUsedMB: &used,
			LastEnd: &health.End{Reason: "OOMKilled", ExitCode: 137, At: &stopped},
		}}},
		{Name: "worker-blog-example-com", Wanted: 1, Copies: []health.Copy{{State: health.Failing, Reason: "CrashLoopBackOff", Step: "migrate"}}},
		{Name: "scheduler-blog-example-com"},
		{Name: "gone-blog-example-com", Missing: true},
	}, now)
	if err != nil {
		t.Fatal(err)
	}

	want := `PART        STATUS                                  READY   RESTARTS   MEMORY          LAST STOP
web         Running                                 1/1     2          121 of 352 MB   OOMKilled, exit 137, 5m ago
worker      Failing at migrate (CrashLoopBackOff)   0/1     0          -               -
scheduler   Paused                                  0/0     -          -               -
gone        Missing                                 0/0     -          -               -
`
	if out.String() != want {
		t.Errorf("got:\n%s\nwant:\n%s", out.String(), want)
	}
}
