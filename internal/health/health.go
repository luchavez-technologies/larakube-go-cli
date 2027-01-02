// Package health says how the parts of an installed app are doing.
package health

import (
	"context"
	"errors"
	"fmt"
	"time"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/luchavez-technologies/larakube-go-cli/internal/kube"
	"github.com/luchavez-technologies/larakube-go-cli/internal/parts"
	"github.com/luchavez-technologies/larakube-go-cli/internal/registry"
)

// State is how one copy of a part is doing.
type State string

// The states a copy can be in. Failing means it keeps stopping; Starting means it may still come up.
const (
	Running  State = "running"
	Starting State = "starting"
	Failing  State = "failing"
	NoImage  State = "no_image"
	NoRoom   State = "no_room"
)

// Part is one Deployment of an app, such as its web server or its queue worker.
type Part struct {
	Name      string `json:"name"`
	Namespace string `json:"namespace"`
	// Role is web, worker or scheduler, or empty when the name doesn't tell.
	Role string `json:"role,omitempty"`
	// Container is the one that does the part's work, and Selector the labels of its copies.
	Container string            `json:"container,omitempty"`
	Selector  map[string]string `json:"selector,omitempty"`
	// Missing means the install made this part and the server no longer has it.
	Missing       bool   `json:"missing,omitempty"`
	Wanted        int32  `json:"wanted"`
	Ready         int32  `json:"ready"`
	MemoryLimitMB *int64 `json:"memory_limit_mb"`
	Copies        []Copy `json:"copies"`
}

// Copy is one pod of a part.
type Copy struct {
	State  State  `json:"state"`
	Reason string `json:"reason,omitempty"`
	// Step names the set-up step, such as database migrations, when that is what failed.
	Step      string     `json:"step,omitempty"`
	Restarts  int32      `json:"restarts"`
	StartedAt *time.Time `json:"started_at,omitempty"`
	LastEnd   *End       `json:"last_end,omitempty"`
	// MemoryUsedMB is missing when the server has no figure. It is never guessed.
	MemoryUsedMB *int64 `json:"memory_used_mb"`
}

// End is how a container last stopped.
type End struct {
	Reason   string     `json:"reason"`
	ExitCode int32      `json:"exit_code"`
	At       *time.Time `json:"at,omitempty"`
}

// Kubernetes' own words for why a container is waiting, grouped by what they mean.

func isFailing(reason string) bool {
	switch reason {
	case "CrashLoopBackOff", "Error", "RunContainerError", "CreateContainerConfigError", "CreateContainerError":
		return true
	default:
		return false
	}
}

func isImageProblem(reason string) bool {
	switch reason {
	case "ImagePullBackOff", "ErrImagePull", "InvalidImageName":
		return true
	default:
		return false
	}
}

// Check reads how each part of an app is doing. It changes nothing.
func Check(ctx context.Context, client *kube.Client, app registry.App) ([]Part, error) {
	found, err := parts.Of(ctx, client, app)
	if err != nil {
		return nil, err
	}

	checkedParts := make([]Part, 0, len(found))
	for i, p := range found {
		checked, err := checkPart(ctx, client, p)
		if err != nil {
			return nil, err
		}
		checked.Role = parts.Role(i, p.ShortName(app))
		checkedParts = append(checkedParts, checked)
	}

	return checkedParts, nil
}

func checkPart(ctx context.Context, client *kube.Client, p parts.Part) (Part, error) {
	result := Part{Name: p.Name, Namespace: p.Namespace, Copies: []Copy{}}

	deployment, err := client.AppsV1().Deployments(p.Namespace).Get(ctx, p.Name, metav1.GetOptions{})
	if apierrors.IsNotFound(err) {
		result.Missing = true

		return result, nil
	}
	if err != nil {
		return Part{}, fmt.Errorf("read %s: %w", p.Name, err)
	}

	result.Wanted = 1
	if deployment.Spec.Replicas != nil {
		result.Wanted = *deployment.Spec.Replicas
	}
	result.Ready = deployment.Status.ReadyReplicas

	var main string
	if containers := deployment.Spec.Template.Spec.Containers; len(containers) > 0 {
		main = containers[0].Name
		result.Container = main
		if limit := containers[0].Resources.Limits.Memory().Value(); limit > 0 {
			result.MemoryLimitMB = megabytes(limit)
		}
	}

	// A copy the namespace's quota refused never becomes a pod, so the part itself has to say so.
	if refused := condition(deployment, appsv1.DeploymentReplicaFailure); refused != nil {
		result.Copies = append(result.Copies, Copy{State: NoRoom, Reason: refused.Reason})
	}

	if deployment.Spec.Selector == nil {
		return Part{}, errors.New(p.Name + " doesn't say which pods are its own")
	}
	result.Selector = deployment.Spec.Selector.MatchLabels
	selector := metav1.FormatLabelSelector(deployment.Spec.Selector)
	pods, err := client.CoreV1().Pods(p.Namespace).List(ctx, metav1.ListOptions{LabelSelector: selector})
	if err != nil {
		return Part{}, fmt.Errorf("list the copies of %s: %w", p.Name, err)
	}

	used := memoryInUse(ctx, client, p.Namespace, selector)
	for i := range pods.Items {
		pod := &pods.Items[i]
		if pod.DeletionTimestamp != nil {
			continue
		}
		checked := checkCopy(pod, main)
		if bytes, ok := used[pod.Name]; ok {
			checked.MemoryUsedMB = megabytes(bytes)
		}
		result.Copies = append(result.Copies, checked)
	}

	return result, nil
}

// checkCopy reads one pod. A set-up step that fails comes first, because the app can't start until it passes.
func checkCopy(pod *corev1.Pod, main string) Copy {
	for i := range pod.Status.InitContainerStatuses {
		step := &pod.Status.InitContainerStatuses[i]
		waiting, ended := step.State.Waiting, step.State.Terminated

		switch {
		case waiting != nil && isFailing(waiting.Reason):
			return describe(step, Failing, waiting.Reason, step.Name)
		case ended != nil && ended.ExitCode != 0:
			return describe(step, Failing, orError(ended.Reason), step.Name)
		case waiting != nil && isImageProblem(waiting.Reason):
			return describe(mainStatus(pod, main), NoImage, waiting.Reason, "")
		}
	}

	status := mainStatus(pod, main)
	state, reason := readState(pod, status)

	return describe(status, state, reason, "")
}

func readState(pod *corev1.Pod, status *corev1.ContainerStatus) (State, string) {
	for _, c := range pod.Status.Conditions {
		if c.Type == corev1.PodScheduled && c.Status == corev1.ConditionFalse {
			return NoRoom, c.Reason
		}
	}

	waiting, ended := status.State.Waiting, status.State.Terminated
	switch {
	case waiting != nil && isFailing(waiting.Reason):
		return Failing, waiting.Reason
	case waiting != nil && isImageProblem(waiting.Reason):
		return NoImage, waiting.Reason
	case status.State.Running != nil && status.Ready:
		return Running, ""
	case ended != nil:
		return Failing, orError(ended.Reason)
	case waiting != nil:
		return Starting, waiting.Reason
	default:
		return Starting, ""
	}
}

func mainStatus(pod *corev1.Pod, main string) *corev1.ContainerStatus {
	statuses := pod.Status.ContainerStatuses
	for i := range statuses {
		if statuses[i].Name == main {
			return &statuses[i]
		}
	}
	if len(statuses) > 0 {
		return &statuses[0]
	}

	return &corev1.ContainerStatus{}
}

func describe(status *corev1.ContainerStatus, state State, reason, step string) Copy {
	result := Copy{State: state, Reason: reason, Step: step, Restarts: status.RestartCount}
	if running := status.State.Running; running != nil {
		result.StartedAt = when(running.StartedAt)
	}

	ended := status.LastTerminationState.Terminated
	if ended == nil {
		ended = status.State.Terminated
	}
	if ended != nil {
		result.LastEnd = &End{Reason: orError(ended.Reason), ExitCode: ended.ExitCode, At: when(ended.FinishedAt)}
	}

	return result
}

// memoryInUse gives each pod's memory in bytes. It is empty when the server has no metrics, or this access may not read them.
func memoryInUse(ctx context.Context, client *kube.Client, namespace, selector string) map[string]int64 {
	pods, err := client.Metrics.MetricsV1beta1().PodMetricses(namespace).List(ctx, metav1.ListOptions{LabelSelector: selector})
	if err != nil {
		return nil
	}

	used := make(map[string]int64, len(pods.Items))
	for _, pod := range pods.Items {
		for _, container := range pod.Containers {
			used[pod.Name] += container.Usage.Memory().Value()
		}
	}

	return used
}

func condition(deployment *appsv1.Deployment, kind appsv1.DeploymentConditionType) *appsv1.DeploymentCondition {
	for i := range deployment.Status.Conditions {
		if c := &deployment.Status.Conditions[i]; c.Type == kind && c.Status == corev1.ConditionTrue {
			return c
		}
	}

	return nil
}

func megabytes(bytes int64) *int64 {
	mb := bytes / (1 << 20)

	return &mb
}

func when(t metav1.Time) *time.Time {
	if t.IsZero() {
		return nil
	}

	return &t.Time
}

func orError(reason string) string {
	if reason == "" {
		return "Error"
	}

	return reason
}
