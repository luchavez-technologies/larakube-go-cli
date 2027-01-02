// Package image builds a project's image on this computer and puts it on a server, without a registry in between.
package image

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes"
)

const stopsWithin = 10 * time.Second

// Tools are the programs this needs on the computer it runs on.
type Tools struct {
	// Engine is docker or podman, as a name or a path.
	Engine string
	SSH    string
	// Out gets what a build says while it runs.
	Out io.Writer
}

// Build is what to build.
type Build struct {
	// Name is the image's name with its tag, such as blog:3f2a1c.
	Name string
	// Folder is the project, and File its Dockerfile.
	Folder, File string
	// Target is the last stage to build. Empty builds the whole file.
	Target string
	// Platform is the server's, from PlatformOf: this computer's own can be another.
	Platform string
	// Settings are the lines of an env file that the build may read. They hold passwords, so they are lent to the
	// build as a secret and never end up in the image.
	Settings []byte
}

// Server is where an image goes.
type Server struct {
	User, Address string
	Port          int
	// Key is the file with the private SSH key.
	Key string
}

// full is the name a server gives an image without a registry. Podman would name it localhost/ otherwise, and the
// server would not find it.
func full(name string) string { return "docker.io/library/" + name }

// Build makes the image and keeps it on this computer.
func (t Tools) Build(ctx context.Context, b Build) error {
	args := []string{"build"}
	if strings.TrimSuffix(filepath.Base(t.Engine), ".exe") != "podman" {
		args = []string{"buildx", "build", "--load"}
	}
	args = append(args, "--platform", b.Platform)
	if b.Target != "" {
		args = append(args, "--target", b.Target)
	}
	if len(b.Settings) > 0 {
		folder, err := os.MkdirTemp("", "larakube-build-")
		if err != nil {
			return fmt.Errorf("keep the build's settings: %w", err)
		}
		defer func() { _ = os.RemoveAll(folder) }()
		file := filepath.Join(folder, "settings")
		if err := os.WriteFile(file, b.Settings, 0o600); err != nil {
			return fmt.Errorf("keep the build's settings: %w", err)
		}
		args = append(args, "--secret", "id=dotenv,src="+file)
	}
	args = append(args, "-t", full(b.Name), "-f", b.File, b.Folder)

	build := exec.CommandContext(ctx, t.Engine, args...) //nolint:gosec // The engine is ours to choose, and no shell reads the rest.
	// The engine hands the work to another program, which goes on when the engine is killed. Asked to stop, it stops both.
	build.Cancel = func() error { return build.Process.Signal(os.Interrupt) }
	build.WaitDelay = stopsWithin
	build.Stdout, build.Stderr = t.Out, t.Out
	if err := build.Run(); err != nil {
		return fmt.Errorf("build %s: %w", b.Name, err)
	}

	return nil
}

// Send puts an image that was built here on a server that runs k3s.
func (t Tools) Send(ctx context.Context, name string, to Server) error {
	ctx, stop := context.WithCancel(ctx)
	defer stop()

	read, write, err := os.Pipe()
	if err != nil {
		return fmt.Errorf("send %s: %w", name, err)
	}
	var saveSaid, sendSaid bytes.Buffer
	save := exec.CommandContext(ctx, t.Engine, "save", full(name)) //nolint:gosec // As in Build.
	save.Stdout, save.Stderr = write, &saveSaid
	// A server seen before must still have the same key. Nothing can be typed, so a question is a failure.
	send := exec.CommandContext(ctx, t.SSH, //nolint:gosec // The destination follows "--", so it can't become an option.
		"-o", "BatchMode=yes", "-o", "StrictHostKeyChecking=accept-new", "-i", to.Key, "-p", strconv.Itoa(to.Port),
		"--", to.User+"@"+to.Address, "sudo -n k3s ctr images import -")
	send.Stdin, send.Stdout, send.Stderr = read, io.Discard, &sendSaid

	// Each program has its own end once it runs. Keeping ours open would leave one waiting for the other.
	closeBoth := func() { _, _ = write.Close(), read.Close() }
	if err := save.Start(); err != nil {
		closeBoth()

		return fmt.Errorf("read %s on this computer: %w", name, err)
	}
	if err := send.Start(); err != nil {
		closeBoth()
		stop()
		_ = save.Wait()

		return fmt.Errorf("send %s to %s: %w", name, to.Address, err)
	}
	closeBoth()
	sendErr, saveErr := send.Wait(), save.Wait()

	if sendErr != nil {
		sendErr = fmt.Errorf("send %s to %s: %w", name, to.Address, said(sendErr, &sendSaid))
	}
	// When the connection breaks, saving is cut off without a word of its own.
	if cutOff := sendErr != nil && saveSaid.Len() == 0; saveErr != nil && !cutOff {
		saveErr = fmt.Errorf("read %s on this computer: %w", name, said(saveErr, &saveSaid))

		return errors.Join(saveErr, sendErr)
	}

	return sendErr
}

// said adds the last line a program wrote, which is where programs say what went wrong.
func said(err error, output *bytes.Buffer) error {
	lines := strings.Split(strings.TrimSpace(output.String()), "\n")
	if last := strings.TrimSpace(lines[len(lines)-1]); last != "" {
		return fmt.Errorf("%w: %s", err, last)
	}

	return err
}

// PlatformOf is what to build for, asked of the server itself: an image for another processor does not start.
func PlatformOf(ctx context.Context, client kubernetes.Interface) (string, error) {
	nodes, err := client.CoreV1().Nodes().List(ctx, metav1.ListOptions{})
	if err != nil {
		return "", fmt.Errorf("find out which processor the server has: %w", err)
	}
	if count := len(nodes.Items); count != 1 {
		// The image would be on one machine, and a copy can start on any of them.
		return "", fmt.Errorf("the cluster has %d machines, and an image can only be sent to a cluster with one", count)
	}
	if processor := nodes.Items[0].Status.NodeInfo.Architecture; processor != "arm" {
		return "linux/" + processor, nil
	}

	return "linux/arm/v7", nil
}
