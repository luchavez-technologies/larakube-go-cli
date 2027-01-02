// Package runs runs a command inside an app. The command belongs to the app's own container: it goes on when
// the one who asked goes away, and can be asked about again.
package runs

import (
	"bytes"
	"context"
	_ "embed"
	"errors"
	"fmt"
	"io"
	"regexp"
	"strconv"
	"strings"
	"time"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/util/exec"

	"github.com/luchavez-technologies/larakube-go-cli/internal/parts"
)

//go:embed start.sh
var startScript string

//go:embed read.sh
var readScript string

//go:embed stop.sh
var stopScript string

// How the scripts say what went wrong.
const (
	exitNoSuchRun = 66
	exitNoRoom    = 73
	exitNoProgram = 127
)

const (
	// answerWithin is how long a container gets to start a command or say how one is doing.
	answerWithin = 15 * time.Second
	// headerRoom is more than the line before the output takes.
	headerRoom = 128
	// A short command is answered soon, a long one is asked about less often.
	pollFirst = 200 * time.Millisecond
	pollLast  = 2 * time.Second
)

// What can keep a command from running, or from being found again.
var (
	ErrNotRunning = errors.New("is paused or still starting, so nothing can run in it")
	ErrNotFound   = errors.New("has no such run. Its container may have restarted, which stops a command")
)

// State is how a command is doing.
type State string

// The states of a command.
const (
	Running State = "running"
	Ended   State = "ended"
	// Late means it was stopped because it took longer than it was allowed to.
	Late State = "late"
	// Stopped means someone stopped it.
	Stopped State = "stopped"
	// Lost means its container restarted or ran out of memory, and the command stopped with it.
	Lost State = "lost"
)

// Result is how a command is doing and what it printed.
type Result struct {
	State State
	// ExitCode is set once the command ended.
	ExitCode int
	Output   []byte
	// Next is how much was read up to now, to ask for the rest.
	Next int64
}

// Err says why a command didn't end well. It is nil while the command runs.
func (r Result) Err(timeout time.Duration) error {
	switch {
	case r.State == Late && timeout > 0:
		return fmt.Errorf("the command was stopped: it ran longer than %s", timeout)
	case r.State == Late:
		return errors.New("the command was stopped: it ran longer than it was allowed to")
	case r.State == Stopped:
		return errors.New("the command was stopped")
	case r.State == Lost:
		return errors.New("the command stopped halfway: the app restarted or ran out of memory")
	case r.State == Ended && r.ExitCode != 0:
		return fmt.Errorf("the command ended with exit code %d", r.ExitCode)
	}

	return nil
}

// Exec runs a program in a container and writes what it prints to out.
type Exec func(ctx context.Context, pod *corev1.Pod, container string, command []string, out io.Writer) error

var validID = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9-]{0,62}$`)

// CheckID refuses an ID that could name another file.
func CheckID(id string) error {
	if !validID.MatchString(id) {
		return errors.New("a run's ID has only letters, digits and dashes, up to 63")
	}

	return nil
}

// Start runs command in the newest working copy of a part, once: an ID that was used before starts nothing.
func Start(ctx context.Context, client kubernetes.Interface, exec Exec, part parts.Part, id, command string, timeout time.Duration) error {
	copies, err := parts.Copies(ctx, client, part)
	if err != nil {
		return err
	}

	// The same run can be in an older copy, when an update came in between.
	for i := range copies {
		if !alive(&copies[i]) {
			continue
		}
		_, err := readFrom(ctx, exec, &copies[i], id, "end", 1)
		if err == nil {
			return nil
		}
		if !errors.Is(err, ErrNotFound) {
			return err
		}
	}
	for i := range copies {
		if copies[i].DeletionTimestamp != nil || !ready(&copies[i]) {
			continue
		}
		seconds := strconv.Itoa(int(timeout.Seconds()))

		return within(ctx, exec, &copies[i], io.Discard, startScript, id, seconds, command)
	}

	return ErrNotRunning
}

// Read says how a run is doing, with what it printed from that many bytes on, at most limit.
func Read(ctx context.Context, client kubernetes.Interface, exec Exec, part parts.Part, id string, from, limit int64) (Result, error) {
	return find(ctx, client, exec, part, id, strconv.FormatInt(from, 10), limit)
}

// ReadEnd is Read for the newest output only.
func ReadEnd(ctx context.Context, client kubernetes.Interface, exec Exec, part parts.Part, id string, limit int64) (Result, error) {
	result, err := find(ctx, client, exec, part, id, "end", limit)
	if err == nil && result.Next > int64(len(result.Output)) {
		// It starts in the middle of a line.
		if _, rest, found := bytes.Cut(result.Output, []byte("\n")); found {
			result.Output = rest
		}
	}

	return result, err
}

// Stop ends a run, with everything it started. One that already ended stays as it is.
func Stop(ctx context.Context, client kubernetes.Interface, exec Exec, part parts.Part, id string) error {
	copies, err := parts.Copies(ctx, client, part)
	if err != nil {
		return err
	}
	for i := range copies {
		if !alive(&copies[i]) {
			continue
		}
		if err := within(ctx, exec, &copies[i], io.Discard, stopScript, id); !errors.Is(err, ErrNotFound) {
			return err
		}
	}

	return ErrNotFound
}

// Follow writes what a run prints to out until it ends.
func Follow(ctx context.Context, client kubernetes.Interface, exec Exec, part parts.Part, id string, out io.Writer) (Result, error) {
	const limit = 1 << 20
	var from int64
	failures, wait := 0, pollFirst

	for {
		result, err := Read(ctx, client, exec, part, id, from, limit)
		switch {
		case ctx.Err() != nil:
			return result, ctx.Err()
		case errors.Is(err, ErrNotFound):
			return result, err
		case err != nil:
			// A busy server may not answer for a moment. The command goes on meanwhile.
			if failures++; failures > 5 {
				return result, err
			}
		default:
			failures, from = 0, result.Next
			if _, err := out.Write(result.Output); err != nil {
				return result, err
			}
			if result.State != Running && len(result.Output) < limit {
				return result, nil
			}
			if len(result.Output) == limit {
				continue
			}
		}

		select {
		case <-ctx.Done():
			return result, ctx.Err()
		case <-time.After(wait):
			wait = min(wait*3/2, pollLast)
		}
	}
}

func find(ctx context.Context, client kubernetes.Interface, exec Exec, part parts.Part, id, from string, limit int64) (Result, error) {
	copies, err := parts.Copies(ctx, client, part)
	if err != nil {
		return Result{}, err
	}
	for i := range copies {
		if !alive(&copies[i]) {
			continue
		}
		result, err := readFrom(ctx, exec, &copies[i], id, from, limit)
		if !errors.Is(err, ErrNotFound) {
			return result, err
		}
	}

	return Result{}, ErrNotFound
}

func readFrom(ctx context.Context, exec Exec, pod *corev1.Pod, id, from string, limit int64) (Result, error) {
	// Whoever rents a space can change what answers here, so it gets no more room than it needs.
	out := &capped{room: int(limit) + headerRoom}
	if err := within(ctx, exec, pod, out, readScript, id, from, strconv.FormatInt(limit, 10)); err != nil {
		return Result{}, err
	}

	return parse(out.Bytes())
}

// parse reads the line before the output: the state, the exit code, and where the output starts.
func parse(answer []byte) (Result, error) {
	header, output, found := bytes.Cut(answer, []byte("\n"))
	fields := strings.Fields(string(header))
	if !found || len(fields) != 3 {
		return Result{}, errors.New("the app's answer about the command could not be read")
	}

	result := Result{State: State(fields[0]), Output: output}
	code, codeErr := strconv.Atoi(fields[1])
	from, fromErr := strconv.ParseInt(fields[2], 10, 64)
	switch result.State {
	case Running, Ended, Late, Stopped, Lost:
	default:
		codeErr = errors.New("unknown state")
	}
	if codeErr != nil || fromErr != nil || from < 0 {
		return Result{}, errors.New("the app's answer about the command could not be read")
	}
	result.ExitCode, result.Next = code, from+int64(len(output))

	return result, nil
}

// within runs one of the scripts, and turns how it ended into words.
func within(ctx context.Context, do Exec, pod *corev1.Pod, out io.Writer, script string, args ...string) error {
	ctx, cancel := context.WithTimeout(ctx, answerWithin)
	defer cancel()

	err := do(ctx, pod, container(pod), append([]string{"sh", "-c", script, "larakube"}, args...), out)
	var exit exec.ExitError
	if errors.As(err, &exit) {
		switch exit.ExitStatus() {
		case exitNoSuchRun:
			return ErrNotFound
		case exitNoRoom:
			return errors.New("the app has no folder for temporary files, so nothing can run in it")
		case exitNoProgram:
			return errNoShell
		}
	}
	if err != nil && strings.Contains(err.Error(), "executable file not found") {
		return errNoShell
	}
	if err != nil {
		return fmt.Errorf("reach the app's container: %w", err)
	}

	return nil
}

var errNoShell = errors.New("the app's image has no shell, so nothing can run in it")

// container is the one kubectl would use: the marked one, else the first.
func container(pod *corev1.Pod) string {
	if name := pod.Annotations["kubectl.kubernetes.io/default-container"]; name != "" {
		return name
	}

	return pod.Spec.Containers[0].Name
}

func alive(pod *corev1.Pod) bool {
	return pod.Status.Phase == corev1.PodRunning
}

func ready(pod *corev1.Pod) bool {
	for _, condition := range pod.Status.Conditions {
		if condition.Type == corev1.PodReady {
			return condition.Status == corev1.ConditionTrue
		}
	}

	return false
}

// capped keeps the first bytes it is given and lets go of the rest.
type capped struct {
	bytes.Buffer
	room int
}

func (c *capped) Write(p []byte) (int, error) {
	if left := c.room - c.Len(); left > 0 {
		c.Buffer.Write(p[:min(left, len(p))])
	}

	return len(p), nil
}
