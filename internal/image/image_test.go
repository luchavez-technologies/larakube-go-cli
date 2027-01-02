package image

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"os"
	"os/signal"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes/fake"
)

// TestMain also plays docker, podman and ssh: a test links this program under their names. They write down what
// they were asked, and fail when a test left a file that says so.
func TestMain(m *testing.M) {
	name := strings.TrimSuffix(filepath.Base(os.Args[0]), ".exe")
	if !slices.Contains([]string{"docker", "podman", "ssh"}, name) {
		os.Exit(m.Run())
	}
	os.Exit(play(filepath.Dir(os.Args[0]), name, os.Args[1:]))
}

func play(folder, name string, args []string) int {
	note := strings.Join(args, " ")
	for _, arg := range args {
		if file, ok := strings.CutPrefix(arg, "id=dotenv,src="); ok {
			settings, _ := os.ReadFile(file)
			note = strings.ReplaceAll(note, file, fmt.Sprintf("FILE(%s)", settings))
			_ = os.WriteFile(filepath.Join(folder, "settings-were-in"), []byte(file), 0o600)
		}
	}
	if problem, err := os.ReadFile(filepath.Join(folder, name+"-fails")); err == nil {
		fmt.Fprintf(os.Stderr, "warming up\n%s\n", problem)

		return 1
	}
	if _, err := os.Stat(filepath.Join(folder, name+"-takes-long")); err == nil {
		told := make(chan os.Signal, 1)
		signal.Notify(told, os.Interrupt)
		_ = os.WriteFile(filepath.Join(folder, name+"-started"), nil, 0o600)
		<-told
		_ = os.WriteFile(filepath.Join(folder, name+"-stopped"), nil, 0o600)

		return 1
	}
	switch {
	case name == "ssh":
		sent, _ := io.ReadAll(os.Stdin)
		note += " < " + string(sent)
	case args[0] == "save":
		fmt.Print("the image")
	default:
		fmt.Print("step 1 of 1")
	}
	_ = os.WriteFile(filepath.Join(folder, name+"-was-asked"), []byte(note), 0o600)

	return 0
}

func tools(t *testing.T, engine string) (Tools, string, *bytes.Buffer) {
	t.Helper()
	folder, suffix, out := t.TempDir(), "", &bytes.Buffer{}
	if runtime.GOOS == "windows" {
		suffix = ".exe"
	}
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	program, err := os.ReadFile(self)
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{engine, "ssh"} {
		if err := os.WriteFile(filepath.Join(folder, name+suffix), program, 0o700); err != nil { //nolint:gosec // It has to run.
			t.Fatal(err)
		}
	}

	return Tools{Engine: filepath.Join(folder, engine+suffix), SSH: filepath.Join(folder, "ssh"+suffix), Out: out}, folder, out
}

func asked(t *testing.T, folder, name string) string {
	t.Helper()
	note, err := os.ReadFile(filepath.Join(folder, name+"-was-asked"))
	if err != nil {
		t.Fatal(err)
	}

	return string(note)
}

func TestBuild(t *testing.T) {
	t.Parallel()
	tests := map[string]struct {
		engine string
		build  Build
		want   string
	}{
		"docker": {
			"docker",
			Build{Name: "blog:1", Folder: "/blog", File: "/blog/Dockerfile", Target: "deploy", Platform: "linux/amd64", Settings: []byte("A=b")},
			"buildx build --load --platform linux/amd64 --target deploy --secret id=dotenv,src=FILE(A=b) -t docker.io/library/blog:1 -f /blog/Dockerfile /blog",
		},
		"podman, a whole file without settings": {
			"podman",
			Build{Name: "blog:1", Folder: "/blog", File: "/blog/Dockerfile", Platform: "linux/arm64"},
			"build --platform linux/arm64 -t docker.io/library/blog:1 -f /blog/Dockerfile /blog",
		},
	}
	for name, test := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			tools, folder, out := tools(t, test.engine)
			if err := tools.Build(t.Context(), test.build); err != nil {
				t.Fatal(err)
			}
			if got := asked(t, folder, test.engine); got != test.want {
				t.Errorf("got  %s\nwant %s", got, test.want)
			}
			if out.String() != "step 1 of 1" {
				t.Errorf("out = %q", out)
			}
		})
	}
}

// The settings hold passwords, so they go away even when the build fails.
func TestAFailedBuildLeavesNoSettings(t *testing.T) {
	t.Parallel()
	tools, folder, _ := tools(t, "docker")
	write(t, folder, "docker-fails", "no space left on device")
	if err := tools.Build(t.Context(), Build{Name: "blog:1", Settings: []byte("A=b")}); err == nil {
		t.Error("want an error")
	}
	file, err := os.ReadFile(filepath.Join(folder, "settings-were-in"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(string(file)); !os.IsNotExist(err) {
		t.Errorf("the settings are still in %s: %v", file, err)
	}
}

func TestSend(t *testing.T) {
	t.Parallel()
	server := Server{User: "deploy", Address: "203.0.113.5", Port: 2222, Key: "/keys/id"}

	t.Run("it arrives whole", func(t *testing.T) {
		t.Parallel()
		tools, folder, _ := tools(t, "docker")
		if err := tools.Send(t.Context(), "blog:1", server); err != nil {
			t.Fatal(err)
		}
		if got, want := asked(t, folder, "docker"), "save docker.io/library/blog:1"; got != want {
			t.Errorf("got %q, want %q", got, want)
		}
		want := "-o BatchMode=yes -o StrictHostKeyChecking=accept-new -i /keys/id -p 2222 -- deploy@203.0.113.5 sudo -n k3s ctr images import - < the image"
		if got := asked(t, folder, "ssh"); got != want {
			t.Errorf("got  %s\nwant %s", got, want)
		}
	})

	for program, want := range map[string]string{
		"docker": "read blog:1 on this computer: exit status 1: no such image",
		"ssh":    "send blog:1 to 203.0.113.5: exit status 1: no such image",
	} {
		t.Run(program+" fails", func(t *testing.T) {
			t.Parallel()
			tools, folder, _ := tools(t, "docker")
			write(t, folder, program+"-fails", "no such image")
			if err := tools.Send(t.Context(), "blog:1", server); err == nil || err.Error() != want {
				t.Errorf("got  %v\nwant %s", err, want)
			}
		})
	}

	for _, missing := range []string{"docker", "ssh"} {
		t.Run("no "+missing+" on this computer", func(t *testing.T) {
			t.Parallel()
			tools, folder, _ := tools(t, "docker")
			if missing == "ssh" {
				tools.SSH = filepath.Join(folder, "missing")
			} else {
				tools.Engine = filepath.Join(folder, "missing")
			}
			if err := tools.Send(t.Context(), "blog:1", server); err == nil || !strings.Contains(err.Error(), "missing") {
				t.Errorf("err = %v", err)
			}
		})
	}
}

func write(t *testing.T, folder, name, content string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(folder, name), []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestPlatformOf(t *testing.T) {
	t.Parallel()
	tests := map[string]struct {
		processors []string
		want, err  string
	}{
		"one server":       {[]string{"amd64"}, "linux/amd64", ""},
		"an older Pi":      {[]string{"arm"}, "linux/arm/v7", ""},
		"two machines":     {[]string{"amd64", "amd64"}, "", "2 machines"},
		"no server at all": {nil, "", "0 machines"},
	}
	for name, test := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			client := fake.NewClientset()
			for i, processor := range test.processors {
				node := &corev1.Node{ObjectMeta: metav1.ObjectMeta{Name: fmt.Sprint("node-", i)}}
				node.Status.NodeInfo.Architecture = processor
				if err := client.Tracker().Add(node); err != nil {
					t.Fatal(err)
				}
			}
			got, err := PlatformOf(t.Context(), client)
			if got != test.want || (err == nil) != (test.err == "") || (err != nil && !strings.Contains(err.Error(), test.err)) {
				t.Errorf("got %q, %v, want %q, %q", got, err, test.want, test.err)
			}
		})
	}
}

// Killing the engine would leave its builder at work, with all the memory that takes.
func TestABuildIsAskedToStop(t *testing.T) {
	t.Parallel()
	if runtime.GOOS == "windows" {
		t.Skip("Windows can only end a program, not ask it to stop")
	}
	tools, folder, _ := tools(t, "docker")
	write(t, folder, "docker-takes-long", "")
	ctx, stop := context.WithCancel(t.Context())
	defer stop()
	go func() {
		for {
			if _, err := os.Stat(filepath.Join(folder, "docker-started")); err == nil {
				stop()

				return
			}
			time.Sleep(10 * time.Millisecond)
		}
	}()
	if err := tools.Build(ctx, Build{Name: "blog:1"}); err == nil {
		t.Error("want an error")
	}
	if _, err := os.Stat(filepath.Join(folder, "docker-stopped")); err != nil {
		t.Errorf("it was not asked: %v", err)
	}
}
