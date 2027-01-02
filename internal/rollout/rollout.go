// Package rollout waits until what a server was asked to run is what it runs, and says why when it isn't.
package rollout

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes"

	"github.com/luchavez-technologies/larakube-go-cli/internal/record"
	"github.com/luchavez-technologies/larakube-go-cli/internal/redact"
)

const (
	lookEvery   = 2 * time.Second
	linesToShow = 20
)

// State is how many copies of a part there should be and how many work. Settled means that what was asked last
// is what runs.
type State struct {
	Wanted, Ready int32
	Settled       bool
	selector      *metav1.LabelSelector
}

// Parts are the objects that run copies and keep them running.
func Parts(refs []record.Ref) []record.Ref {
	return slices.DeleteFunc(slices.Clone(refs), func(ref record.Ref) bool { return ref.Kind != "Deployment" && ref.Kind != "StatefulSet" })
}

// Look reads one part.
func Look(ctx context.Context, client kubernetes.Interface, ref record.Ref) (State, error) {
	wanted := func(copies *int32) int32 {
		if copies == nil {
			return 1
		}

		return *copies
	}
	if ref.Kind == "StatefulSet" {
		set, err := client.AppsV1().StatefulSets(ref.Namespace).Get(ctx, ref.Name, metav1.GetOptions{})
		if err != nil {
			return State{}, err
		}
		now := State{Wanted: wanted(set.Spec.Replicas), Ready: set.Status.ReadyReplicas, selector: set.Spec.Selector}
		now.Settled = set.Status.ObservedGeneration >= set.Generation && set.Status.UpdatedReplicas == now.Wanted && now.Ready == now.Wanted

		return now, nil
	}
	deployment, err := client.AppsV1().Deployments(ref.Namespace).Get(ctx, ref.Name, metav1.GetOptions{})
	if err != nil {
		return State{}, err
	}
	status := deployment.Status
	now := State{Wanted: wanted(deployment.Spec.Replicas), Ready: status.ReadyReplicas, selector: deployment.Spec.Selector}
	now.Settled = status.ObservedGeneration >= deployment.Generation &&
		status.Replicas == now.Wanted && status.UpdatedReplicas == now.Wanted && status.AvailableReplicas == now.Wanted

	return now, nil
}

// Wait returns once every part runs as it was asked to. When one doesn't, the error says what its newest copy said.
func Wait(ctx context.Context, client kubernetes.Interface, refs []record.Ref, within time.Duration) error {
	deadline := time.Now().Add(within)
	for _, ref := range Parts(refs) {
		for {
			now, err := Look(ctx, client, ref)
			// A small server can be too busy to answer while an app starts. The deadline still holds.
			if err == nil && now.Settled {
				break
			}
			if apierrors.IsNotFound(err) {
				return err
			}
			if time.Now().After(deadline) {
				late := fmt.Sprintf("%s was not ready after %s", ref.Name, within)
				if err == nil {
					late += trouble(ctx, client, ref.Namespace, now.selector)
				}

				return errors.Join(errors.New(late), err)
			}
			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-time.After(lookEvery):
			}
		}
	}

	return nil
}

// trouble is why the newest copy does not run. Older ones may have a problem that this version solves.
func trouble(ctx context.Context, client kubernetes.Interface, namespace string, selector *metav1.LabelSelector) string {
	labels, err := metav1.LabelSelectorAsSelector(selector)
	if err != nil || labels.Empty() {
		return ""
	}
	pods, err := client.CoreV1().Pods(namespace).List(ctx, metav1.ListOptions{LabelSelector: labels.String()})
	if err != nil || len(pods.Items) == 0 {
		return ""
	}
	pod := slices.MaxFunc(pods.Items, func(a, b corev1.Pod) int { return a.CreationTimestamp.Compare(b.CreationTimestamp.Time) })

	for _, step := range slices.Concat(pod.Status.InitContainerStatuses, pod.Status.ContainerStatuses) {
		finished := step.State.Terminated != nil && step.State.Terminated.ExitCode == 0
		if step.Ready || finished {
			continue
		}
		about := ""
		if waiting := step.State.Waiting; waiting != nil && waiting.Message != "" {
			about = ": " + waiting.Message
		}
		if said := lastLines(ctx, client, pod, step); said != "" {
			about += ". It said last:\n" + said
		}

		return fmt.Sprintf(". Its step %q does not work%s", step.Name, about)
	}

	return ""
}

func lastLines(ctx context.Context, client kubernetes.Interface, pod corev1.Pod, step corev1.ContainerStatus) string {
	lines := int64(linesToShow)
	// Between two tries the step itself has said nothing yet, so the try before it is the one to read.
	options := &corev1.PodLogOptions{Container: step.Name, TailLines: &lines, Previous: step.State.Running == nil && step.RestartCount > 0}
	stream, err := client.CoreV1().Pods(pod.Namespace).GetLogs(pod.Name, options).Stream(ctx)
	if err != nil {
		return ""
	}
	defer func() { _ = stream.Close() }()
	var said bytes.Buffer
	if err := redact.New().Copy(&said, stream); err != nil {
		return ""
	}

	return strings.TrimSpace(said.String())
}
