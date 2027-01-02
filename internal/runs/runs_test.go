package runs_test

import (
	"bytes"
	"context"
	"errors"
	"io"
	"os"
	osexec "os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/kubernetes/fake"
	"k8s.io/client-go/util/exec"

	"github.com/luchavez-technologies/larakube-go-cli/internal/parts"
	"github.com/luchavez-technologies/larakube-go-cli/internal/runs"
)

var web = parts.Part{Kind: parts.Deployment, Namespace: "blog", Name: "web"}

// app is a part with these copies. Each copy is a folder on this computer, and what runs in it runs in a shell here.
func app(t *testing.T, pods ...*corev1.Pod) (kubernetes.Interface, runs.Exec) {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("apps run on Linux, and so do the scripts")
	}

	client := fake.NewClientset(&appsv1.Deployment{
		ObjectMeta: metav1.ObjectMeta{Namespace: "blog", Name: "web"},
		Spec:       appsv1.DeploymentSpec{Selector: &metav1.LabelSelector{MatchLabels: map[string]string{"app": "web"}}},
	})
	folders := map[string]string{}
	for _, pod := range pods {
		folders[pod.Name] = t.TempDir()
		if err := client.Tracker().Add(pod); err != nil {
			t.Fatal(err)
		}
	}

	return client, func(ctx context.Context, pod *corev1.Pod, _ string, command []string, out io.Writer) error {
		process := osexec.CommandContext(ctx, command[0], command[1:]...)
		process.Env = append(os.Environ(), "TMPDIR="+folders[pod.Name])
		process.Dir = folders[pod.Name]
		process.Stdout = out
		err := process.Run()
		var failed *osexec.ExitError
		if errors.As(err, &failed) {
			return exec.CodeExitError{Err: err, Code: failed.ExitCode()}
		}

		return err
	}
}

func pod(name string, age time.Duration) *corev1.Pod {
	return &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{
			Namespace: "blog", Name: name, Labels: map[string]string{"app": "web"},
			CreationTimestamp: metav1.NewTime(time.Now().Add(-age)),
		},
		Spec: corev1.PodSpec{Containers: []corev1.Container{{Name: "app"}}},
		Status: corev1.PodStatus{
			Phase:      corev1.PodRunning,
			Conditions: []corev1.PodCondition{{Type: corev1.PodReady, Status: corev1.ConditionTrue}},
		},
	}
}

func finish(t *testing.T, client kubernetes.Interface, run runs.Exec) (runs.Result, string) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()

	var printed bytes.Buffer
	result, err := runs.Follow(ctx, client, run, web, "a", &printed)
	if err != nil {
		t.Fatalf("Follow: %v", err)
	}

	return result, printed.String()
}

func TestACommandEndsWithWhatItPrintedAndItsExitCode(t *testing.T) {
	t.Parallel()
	client, run := app(t, pod("web-1", time.Hour))

	command := `echo one; echo "it's two" >&2; umask; exit 3`
	if err := runs.Start(t.Context(), client, run, web, "a", command, time.Minute); err != nil {
		t.Fatal(err)
	}
	result, printed := finish(t, client, run)

	umask, err := osexec.CommandContext(t.Context(), "sh", "-c", "umask").Output()
	if err != nil {
		t.Fatal(err)
	}
	// Files the command makes get the rights they would without us.
	if want := "one\nit's two\n" + string(umask); printed != want {
		t.Errorf("printed %q, want %q", printed, want)
	}
	if result.State != runs.Ended || result.ExitCode != 3 {
		t.Errorf("got %s with exit code %d, want ended with 3", result.State, result.ExitCode)
	}
	if err := result.Err(0); err == nil || err.Error() != "the command ended with exit code 3" {
		t.Errorf("got error %v", err)
	}
}

func TestTheSameIDNeverRunsTwice(t *testing.T) {
	t.Parallel()
	counter := filepath.Join(t.TempDir(), "counter")
	client, run := app(t, pod("web-1", time.Hour))
	command := "echo ran >>" + counter
	for range 2 {
		if err := runs.Start(t.Context(), client, run, web, "a", command, time.Minute); err != nil {
			t.Fatal(err)
		}
	}
	finish(t, client, run)

	raw, err := os.ReadFile(counter)
	if err != nil {
		t.Fatal(err)
	}
	if got := strings.Count(string(raw), "ran"); got != 1 {
		t.Errorf("the command ran %d times, want 1", got)
	}
}

func TestARunIsFoundInAnOlderCopy(t *testing.T) {
	t.Parallel()
	older := pod("web-1", time.Hour)
	client, run := app(t, older, pod("web-2", time.Minute))
	// It started before the newer copy was there.
	folder := func(ctx context.Context, _ *corev1.Pod, container string, command []string, out io.Writer) error {
		return run(ctx, older, container, command, out)
	}
	if err := runs.Start(t.Context(), client, folder, web, "a", "echo old", time.Minute); err != nil {
		t.Fatal(err)
	}

	ran := ""
	watched := func(ctx context.Context, pod *corev1.Pod, container string, command []string, out io.Writer) error {
		if strings.Contains(command[2], "mkdir") {
			ran = pod.Name
		}

		return run(ctx, pod, container, command, out)
	}
	if err := runs.Start(t.Context(), client, watched, web, "a", "echo new", time.Minute); err != nil {
		t.Fatal(err)
	}
	if ran != "" {
		t.Errorf("it started again in %s", ran)
	}
	if _, printed := finish(t, client, run); printed != "old\n" {
		t.Errorf("printed %q, want the older copy's answer", printed)
	}
}

func TestACommandThatTakesTooLongIsStopped(t *testing.T) {
	t.Parallel()
	client, run := app(t, pod("web-1", time.Hour))
	if err := runs.Start(t.Context(), client, run, web, "a", "echo begin; exec sleep 60", time.Second); err != nil {
		t.Fatal(err)
	}

	result, printed := finish(t, client, run)
	if result.State != runs.Late || printed != "begin\n" {
		t.Errorf("got %s after %q, want late after \"begin\"", result.State, printed)
	}
	if err := result.Err(time.Second); err == nil || !strings.Contains(err.Error(), "ran longer than 1s") {
		t.Errorf("got error %v", err)
	}
}

func TestNothingACommandStartedOutlivesIt(t *testing.T) {
	t.Parallel()
	if _, err := osexec.LookPath("setsid"); err != nil {
		t.Skip("this computer has no setsid, which every Linux image with a shell has")
	}
	client, run := app(t, pod("web-1", time.Hour))
	survived := filepath.Join(t.TempDir(), "survived")
	command := `(trap "" TERM; sleep 8; touch ` + survived + `) & sleep 60`
	if err := runs.Start(t.Context(), client, run, web, "a", command, time.Second); err != nil {
		t.Fatal(err)
	}
	if result, _ := finish(t, client, run); result.State != runs.Late {
		t.Fatalf("got %s, want late", result.State)
	}

	time.Sleep(9 * time.Second)
	if _, err := os.Stat(survived); err == nil {
		t.Error("a part that ignored the request to stop went on")
	}
}

func TestACommandCanBeStopped(t *testing.T) {
	t.Parallel()
	client, run := app(t, pod("web-1", time.Hour))
	if err := runs.Start(t.Context(), client, run, web, "a", "exec sleep 60", time.Minute); err != nil {
		t.Fatal(err)
	}
	if err := runs.Stop(t.Context(), client, run, web, "a"); err != nil {
		t.Fatal(err)
	}
	result, _ := finish(t, client, run)
	if result.State != runs.Stopped || result.Err(0) == nil {
		t.Errorf("got %s, want stopped", result.State)
	}

	if err := runs.Stop(t.Context(), client, run, web, "gone"); !errors.Is(err, runs.ErrNotFound) {
		t.Errorf("got %v, want ErrNotFound", err)
	}
}

func TestStoppingACommandThatEndedChangesNothing(t *testing.T) {
	t.Parallel()
	client, run := app(t, pod("web-1", time.Hour))
	if err := runs.Start(t.Context(), client, run, web, "a", "true", time.Minute); err != nil {
		t.Fatal(err)
	}
	finish(t, client, run)
	if err := runs.Stop(t.Context(), client, run, web, "a"); err != nil {
		t.Fatal(err)
	}
	if result, _ := finish(t, client, run); result.State != runs.Ended {
		t.Errorf("got %s, want ended", result.State)
	}
}

func TestACommandWhoseContainerRestartedIsLost(t *testing.T) {
	t.Parallel()
	folder := t.TempDir()
	client, run := app(t, pod("web-1", time.Hour))
	here := func(ctx context.Context, pod *corev1.Pod, container string, command []string, out io.Writer) error {
		return run(ctx, pod, container, append([]string{"env", "TMPDIR=" + folder}, command...), out)
	}

	// What a restart leaves when the folder outlives the container: a run that nobody watches anymore.
	left := filepath.Join(folder, "larakube-run-a")
	if err := os.Mkdir(left, 0o700); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"out", "alive"} {
		if err := os.WriteFile(filepath.Join(left, name), []byte("half\n"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	old := time.Now().Add(-5 * time.Minute)
	if err := os.Chtimes(filepath.Join(left, "alive"), old, old); err != nil {
		t.Fatal(err)
	}

	result, err := runs.ReadEnd(t.Context(), client, here, web, "a", 1000)
	if err != nil || result.State != runs.Lost || result.Err(0) == nil {
		t.Errorf("got %s, %v, want lost", result.State, err)
	}
}

func TestOnlyTheNewestOutputIsRead(t *testing.T) {
	t.Parallel()
	client, run := app(t, pod("web-1", time.Hour))
	if err := runs.Start(t.Context(), client, run, web, "a", "echo first line; echo second; echo third", time.Minute); err != nil {
		t.Fatal(err)
	}
	finish(t, client, run)

	result, err := runs.ReadEnd(t.Context(), client, run, web, "a", 16)
	if err != nil || string(result.Output) != "second\nthird\n" {
		t.Errorf("got %q, %v, want whole lines only", result.Output, err)
	}
}

func TestWhatKeepsACommandFromRunning(t *testing.T) {
	t.Parallel()
	starting := pod("web-1", time.Minute)
	starting.Status.Conditions[0].Status = corev1.ConditionFalse

	answers := func(err error) runs.Exec {
		return func(context.Context, *corev1.Pod, string, []string, io.Writer) error { return err }
	}
	tests := map[string]struct {
		pods []*corev1.Pod
		exec runs.Exec
		want string
	}{
		"paused":   {nil, nil, "is paused"},
		"starting": {[]*corev1.Pod{starting}, answers(exec.CodeExitError{Err: io.EOF, Code: 66}), "still starting"},
		"no shell": {[]*corev1.Pod{pod("web-1", 0)}, answers(errors.New(`exec: "sh": executable file not found in $PATH`)), "has no shell"},
		"refused":  {[]*corev1.Pod{pod("web-1", 0)}, answers(errors.New("forbidden")), "reach the app's container: forbidden"},
	}
	for name, test := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			client, _ := app(t, test.pods...)
			err := runs.Start(t.Context(), client, test.exec, web, "a", "ls", time.Minute)
			if err == nil || !strings.Contains(err.Error(), test.want) {
				t.Errorf("got %v, want %q", err, test.want)
			}
		})
	}
}

func TestARunThatIsNowhereIsNotFound(t *testing.T) {
	t.Parallel()
	client, run := app(t, pod("web-1", time.Hour))
	if _, err := runs.Read(t.Context(), client, run, web, "gone", 0, 100); !errors.Is(err, runs.ErrNotFound) {
		t.Errorf("got %v, want ErrNotFound", err)
	}
}

func TestAnIDCannotNameAnotherFile(t *testing.T) {
	t.Parallel()
	for _, id := range []string{"", "../etc", "a b", "-rf", "a/b", strings.Repeat("a", 64)} {
		if runs.CheckID(id) == nil {
			t.Errorf("%q was accepted", id)
		}
	}
	if err := runs.CheckID("01mb9x78nvx2b8bzb89ts515pa"); err != nil {
		t.Error(err)
	}
}
