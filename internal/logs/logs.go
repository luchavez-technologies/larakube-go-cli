// Package logs reads what a part of an app printed.
package logs

import (
	"context"
	"errors"
	"fmt"
	"io"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes"

	"github.com/luchavez-technologies/larakube-go-cli/internal/parts"
)

// Why there can be nothing to read.
var (
	ErrNothingRuns  = errors.New("is paused or has nothing running, so there is nothing to read")
	ErrStarting     = errors.New("is still starting. Try again in a minute")
	ErrNotRestarted = errors.New("has not restarted, so there is no earlier run to read")
)

// Options says which lines to read.
type Options struct {
	// Lines is how many of the newest to read from each container.
	Lines int64
	// Previous reads the run before the last restart.
	Previous   bool
	Timestamps bool
}

// Read writes what the newest copy of a part printed. Its set-up steps, such as database migrations, come first.
// It works on a part that keeps stopping, which is when it is needed most.
func Read(ctx context.Context, client kubernetes.Interface, part parts.Part, opts Options, out io.Writer) error {
	pod, err := newestPod(ctx, client, part)
	if err != nil {
		return err
	}

	containers, err := readable(pod, opts.Previous)
	if err != nil {
		return err
	}
	for _, container := range containers {
		if err := copyLogs(ctx, client, pod, container, opts, out); err != nil {
			return err
		}
	}

	return nil
}

// newestPod picks the newest copy. After an update that fails, that is the one with the answer.
func newestPod(ctx context.Context, client kubernetes.Interface, part parts.Part) (*corev1.Pod, error) {
	deployment, err := client.AppsV1().Deployments(part.Namespace).Get(ctx, part.Name, metav1.GetOptions{})
	if err != nil {
		return nil, fmt.Errorf("read %s: %w", part.Name, err)
	}
	if deployment.Spec.Selector == nil {
		return nil, errors.New(part.Name + " doesn't say which pods are its own")
	}

	pods, err := client.CoreV1().Pods(part.Namespace).List(ctx, metav1.ListOptions{
		LabelSelector: metav1.FormatLabelSelector(deployment.Spec.Selector),
	})
	if err != nil {
		return nil, fmt.Errorf("list the copies of %s: %w", part.Name, err)
	}

	var newest *corev1.Pod
	for i := range pods.Items {
		pod := &pods.Items[i]
		if pod.DeletionTimestamp == nil && (newest == nil || newest.CreationTimestamp.Before(&pod.CreationTimestamp)) {
			newest = pod
		}
	}
	if newest == nil {
		return nil, ErrNothingRuns
	}

	return newest, nil
}

// readable names the containers that have printed something, or could have.
func readable(pod *corev1.Pod, previous bool) ([]string, error) {
	var names []string
	for _, status := range append(pod.Status.InitContainerStatuses, pod.Status.ContainerStatuses...) {
		ranBefore := status.LastTerminationState.Terminated != nil
		switch {
		case previous && ranBefore, !previous && (ranBefore || status.State.Waiting == nil):
			names = append(names, status.Name)
		}
	}

	switch {
	case len(names) > 0:
		return names, nil
	case previous:
		return nil, ErrNotRestarted
	default:
		return nil, ErrStarting
	}
}

func copyLogs(ctx context.Context, client kubernetes.Interface, pod *corev1.Pod, container string, opts Options, out io.Writer) (err error) {
	stream, err := client.CoreV1().Pods(pod.Namespace).GetLogs(pod.Name, &corev1.PodLogOptions{
		Container:  container,
		TailLines:  &opts.Lines,
		Previous:   opts.Previous,
		Timestamps: opts.Timestamps,
	}).Stream(ctx)
	if err != nil {
		return fmt.Errorf("read what %s printed: %w", container, err)
	}
	defer func() { err = errors.Join(err, stream.Close()) }()

	if _, err := io.Copy(out, stream); err != nil {
		return fmt.Errorf("read what %s printed: %w", container, err)
	}

	return nil
}
