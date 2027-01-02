// Package lifecycle pauses, resumes and restarts an installed app. It never touches an app's data.
package lifecycle

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	appsv1 "k8s.io/api/apps/v1"
	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/kubernetes"

	"github.com/luchavez-technologies/larakube-go-cli/internal/parts"
	"github.com/luchavez-technologies/larakube-go-cli/internal/registry"
)

// Marks a pause leaves behind. The PHP LaraKube CLI reads and writes the same ones.
const (
	pausedReplicas = "larakube.app/paused-replicas"
	pausedSchedule = "larakube.app/paused-cronjob"
	// restartedAt is the mark kubectl uses, so its history shows these restarts too.
	restartedAt = "kubectl.kubernetes.io/restartedAt"
)

const (
	pollEvery = 2 * time.Second
	// noRoomFor is how long a part must be refused a new copy before that is the answer. The refusal can
	// be left over from an earlier attempt.
	noRoomFor = 10 * time.Second
)

// ErrPaused means a restart had nothing to do, because every part of the app is paused.
var ErrPaused = errors.New("is paused: resume it instead")

// Change is what happened to one part.
type Change string

// What can happen to a part.
const (
	Paused    Change = "paused"
	Resumed   Change = "resumed"
	Restarted Change = "restarted"
	// Unchanged means it already was as asked. A restart leaves a paused part paused.
	Unchanged Change = "unchanged"
	Failed    Change = "failed"
)

// Part is one part of the app and what happened to it.
type Part struct {
	Name      string `json:"name"`
	Namespace string `json:"namespace"`
	Change    Change `json:"change"`
	Reason    string `json:"reason,omitempty"`
}

// Report is told what is about to happen, for a person who waits.
type Report func(format string, args ...any)

// Pause stops every part, and keeps the app's scheduled jobs from starting.
func Pause(ctx context.Context, client kubernetes.Interface, app registry.App, report Report) ([]Part, error) {
	found, schedules, err := find(ctx, client, app)
	if err != nil {
		return nil, err
	}

	// Schedules first, so none starts while its app stops. Then the parts, last one first: a part is
	// installed after what it needs.
	var done []Part
	for _, schedule := range schedules {
		done = append(done, result(schedule, Paused)(pauseSchedule(ctx, client, schedule, report)))
	}
	for _, part := range slices.Backward(found) {
		done = append(done, result(part, Paused)(pausePart(ctx, client, part, report)))
	}

	return present(done), failures(done, "pause")
}

// Resume brings every paused part back to the number of copies it had, then the schedules the pause stopped.
func Resume(ctx context.Context, client kubernetes.Interface, app registry.App, report Report) ([]Part, error) {
	found, schedules, err := find(ctx, client, app)
	if err != nil {
		return nil, err
	}

	var done []Part
	for _, part := range found {
		done = append(done, result(part, Resumed)(resumePart(ctx, client, part, report)))
	}
	for _, schedule := range schedules {
		done = append(done, result(schedule, Resumed)(resumeSchedule(ctx, client, schedule, report)))
	}

	return present(done), failures(done, "resume")
}

// Restart gives every running part new copies, one part at a time, and waits up to timeout for each.
func Restart(ctx context.Context, client kubernetes.Interface, app registry.App, timeout time.Duration, report Report) ([]Part, error) {
	found, err := parts.Of(ctx, client, app)
	if err != nil {
		return nil, err
	}

	var done []Part
	for _, part := range found {
		done = append(done, result(part, Restarted)(RestartPart(ctx, client, part, timeout, report)))
	}
	if !slices.ContainsFunc(done, func(p Part) bool { return p.Change != Unchanged }) {
		return done, fmt.Errorf("%s %w", app.Label(), ErrPaused)
	}

	return done, failures(done, "restart")
}

func find(ctx context.Context, client kubernetes.Interface, app registry.App) (found, schedules []parts.Part, err error) {
	if found, err = parts.Of(ctx, client, app); err != nil {
		return nil, nil, err
	}
	schedules, err = parts.Schedules(ctx, client, app)

	return found, schedules, err
}

func pausePart(ctx context.Context, client kubernetes.Interface, part parts.Part, report Report) (bool, error) {
	deployment, err := client.AppsV1().Deployments(part.Namespace).Get(ctx, part.Name, metav1.GetOptions{})
	if err != nil {
		return false, err
	}
	copies := wanted(deployment)
	if copies == 0 {
		return false, nil
	}

	report("Pausing %s", part.Name)

	return true, patchDeployment(ctx, client, part, map[string]any{
		"metadata": annotate(pausedReplicas, strconv.Itoa(int(copies))),
		"spec":     map[string]any{"replicas": 0},
	})
}

func resumePart(ctx context.Context, client kubernetes.Interface, part parts.Part, report Report) (bool, error) {
	deployment, err := client.AppsV1().Deployments(part.Namespace).Get(ctx, part.Name, metav1.GetOptions{})
	if err != nil {
		return false, err
	}
	if wanted(deployment) > 0 {
		return false, nil
	}

	copies, err := strconv.ParseInt(deployment.Annotations[pausedReplicas], 10, 32)
	if err != nil || copies < 1 {
		copies = 1
	}
	report("Resuming %s", part.Name)

	return true, patchDeployment(ctx, client, part, map[string]any{
		"metadata": annotate(pausedReplicas, nil),
		"spec":     map[string]any{"replicas": copies},
	})
}

// RestartPart starts one part anew and waits until its new copy runs. One that is paused stays paused, and the
// answer is false.
func RestartPart(ctx context.Context, client kubernetes.Interface, part parts.Part, timeout time.Duration, report Report) (bool, error) {
	deployment, err := client.AppsV1().Deployments(part.Namespace).Get(ctx, part.Name, metav1.GetOptions{})
	if err != nil {
		return false, err
	}
	if wanted(deployment) == 0 {
		report("%s is paused, so it stays paused", part.Name)

		return false, nil
	}

	report("Restarting %s", part.Name)
	patch, err := json.Marshal(map[string]any{"spec": map[string]any{"template": map[string]any{
		"metadata": annotate(restartedAt, time.Now().Format(time.RFC3339)),
	}}})
	if err != nil {
		return false, err
	}
	deployment, err = client.AppsV1().Deployments(part.Namespace).Patch(ctx, part.Name, types.MergePatchType, patch, metav1.PatchOptions{})
	if err != nil {
		return false, err
	}

	return true, waitForNewCopies(ctx, client, part, deployment.Generation, timeout)
}

// waitForNewCopies returns once only new copies run and all of them are ready.
func waitForNewCopies(ctx context.Context, client kubernetes.Interface, part parts.Part, generation int64, timeout time.Duration) error {
	deadline := time.Now().Add(timeout)
	var refusedSince time.Time

	for {
		deployment, err := client.AppsV1().Deployments(part.Namespace).Get(ctx, part.Name, metav1.GetOptions{})
		switch {
		case apierrors.IsNotFound(err):
			return err
		case err != nil:
			// A small server can be too busy to answer while an app starts. The deadline still holds.
		case wanted(deployment) == 0:
			return errors.New("it was paused while it restarted")
		case ready(deployment, generation):
			return nil
		case !refused(deployment):
			refusedSince = time.Time{}
		case refusedSince.IsZero():
			refusedSince = time.Now()
		case time.Since(refusedSince) >= noRoomFor:
			return errors.New("there is no room for its new copy, so the old one keeps running")
		}

		if time.Now().After(deadline) {
			return fmt.Errorf("its new copy was not ready after %s", timeout)
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(pollEvery):
		}
	}
}

func ready(deployment *appsv1.Deployment, generation int64) bool {
	status, copies := deployment.Status, wanted(deployment)

	return status.ObservedGeneration >= generation &&
		status.Replicas == copies && status.UpdatedReplicas == copies && status.AvailableReplicas == copies
}

// refused says whether a limit on the namespace keeps a new copy from being made.
func refused(deployment *appsv1.Deployment) bool {
	return slices.ContainsFunc(deployment.Status.Conditions, func(c appsv1.DeploymentCondition) bool {
		return c.Type == appsv1.DeploymentReplicaFailure && c.Status == corev1.ConditionTrue && strings.Contains(c.Message, "exceeded quota")
	})
}

// pauseSchedule stops a schedule and what it has running. One that was off before the pause is left alone.
func pauseSchedule(ctx context.Context, client kubernetes.Interface, part parts.Part, report Report) (bool, error) {
	schedule, err := client.BatchV1().CronJobs(part.Namespace).Get(ctx, part.Name, metav1.GetOptions{})
	if err != nil {
		return false, err
	}

	off := schedule.Spec.Suspend != nil && *schedule.Spec.Suspend
	if _, ours := schedule.Annotations[pausedSchedule]; off && !ours {
		return false, nil
	}
	if !off {
		report("Pausing %s", part.Name)
		if err := patchSchedule(ctx, client, part, "true", true); err != nil {
			return false, err
		}
	}
	stopped, err := stopJobs(ctx, client, schedule)

	return !off || stopped, err
}

// resumeSchedule turns on only what a pause turned off.
func resumeSchedule(ctx context.Context, client kubernetes.Interface, part parts.Part, report Report) (bool, error) {
	schedule, err := client.BatchV1().CronJobs(part.Namespace).Get(ctx, part.Name, metav1.GetOptions{})
	if err != nil {
		return false, err
	}
	if _, ours := schedule.Annotations[pausedSchedule]; !ours {
		return false, nil
	}

	report("Resuming %s", part.Name)

	return true, patchSchedule(ctx, client, part, nil, false)
}

// stopJobs removes the unfinished jobs a schedule started. Removing only their copies would make new ones.
func stopJobs(ctx context.Context, client kubernetes.Interface, schedule *batchv1.CronJob) (bool, error) {
	jobs, err := client.BatchV1().Jobs(schedule.Namespace).List(ctx, metav1.ListOptions{})
	if err != nil {
		return false, err
	}

	stopped := false
	// Without this the server removes the job and leaves its copies running.
	withCopies := metav1.DeletePropagationBackground
	for i := range jobs.Items {
		job := &jobs.Items[i]
		if !metav1.IsControlledBy(job, schedule) || finished(job) {
			continue
		}
		err := client.BatchV1().Jobs(job.Namespace).Delete(ctx, job.Name, metav1.DeleteOptions{PropagationPolicy: &withCopies})
		if err != nil && !apierrors.IsNotFound(err) {
			return stopped, err
		}
		stopped = true
	}

	return stopped, nil
}

func finished(job *batchv1.Job) bool {
	return slices.ContainsFunc(job.Status.Conditions, func(c batchv1.JobCondition) bool {
		return (c.Type == batchv1.JobComplete || c.Type == batchv1.JobFailed) && c.Status == corev1.ConditionTrue
	})
}

func patchDeployment(ctx context.Context, client kubernetes.Interface, part parts.Part, change map[string]any) error {
	patch, err := json.Marshal(change)
	if err != nil {
		return err
	}
	_, err = client.AppsV1().Deployments(part.Namespace).Patch(ctx, part.Name, types.MergePatchType, patch, metav1.PatchOptions{})

	return err
}

func patchSchedule(ctx context.Context, client kubernetes.Interface, part parts.Part, mark any, suspend bool) error {
	patch, err := json.Marshal(map[string]any{
		"metadata": annotate(pausedSchedule, mark),
		"spec":     map[string]any{"suspend": suspend},
	})
	if err != nil {
		return err
	}
	_, err = client.BatchV1().CronJobs(part.Namespace).Patch(ctx, part.Name, types.MergePatchType, patch, metav1.PatchOptions{})

	return err
}

// annotate sets an annotation in a merge patch, or removes it when value is nil.
func annotate(key string, value any) map[string]any {
	return map[string]any{"annotations": map[string]any{key: value}}
}

// wanted is how many copies a part should have. Kubernetes reads a missing number as one.
func wanted(deployment *appsv1.Deployment) int32 {
	if deployment.Spec.Replicas == nil {
		return 1
	}

	return *deployment.Spec.Replicas
}

// result turns what a step returned into what is said about its part.
func result(part parts.Part, change Change) func(changed bool, err error) Part {
	return func(changed bool, err error) Part {
		one := Part{Name: part.Name, Namespace: part.Namespace, Change: change}
		switch {
		case apierrors.IsNotFound(err) && part.Kind == parts.CronJob:
			// A schedule the app no longer has needs nothing.
			one.Name = ""
		case apierrors.IsNotFound(err):
			one.Change, one.Reason = Failed, "it is no longer on the server"
		case err != nil:
			one.Change, one.Reason = Failed, err.Error()
		case !changed:
			one.Change = Unchanged
		}

		return one
	}
}

func present(done []Part) []Part {
	return slices.DeleteFunc(done, func(p Part) bool { return p.Name == "" })
}

func failures(done []Part, verb string) error {
	var failed []string
	for _, part := range done {
		if part.Change == Failed {
			failed = append(failed, part.Name+" ("+part.Reason+")")
		}
	}
	if len(failed) == 0 {
		return nil
	}

	return fmt.Errorf("these parts did not %s: %s", verb, strings.Join(failed, ", "))
}
