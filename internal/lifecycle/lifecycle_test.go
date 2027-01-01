package lifecycle_test

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	appsv1 "k8s.io/api/apps/v1"
	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/kubernetes/fake"
	k8stesting "k8s.io/client-go/testing"

	"github.com/luchavez-technologies/larakube-go-cli/internal/lifecycle"
	"github.com/luchavez-technologies/larakube-go-cli/internal/registry"
)

const namespace = "larakube-blog"

var blog = registry.App{Name: "blog", Instance: "x", Host: "blog.example.com", Namespace: namespace, Record: "record"}

func quiet(string, ...any) {}

// record is what an install of web, worker and a nightly schedule writes down, in that order.
func record() *corev1.ConfigMap {
	return &corev1.ConfigMap{
		ObjectMeta: metav1.ObjectMeta{Namespace: namespace, Name: "record"},
		Data: map[string]string{"meta.json": `{"appliedResources":[
			{"kind":"Deployment","name":"web-x"},{"kind":"Deployment","name":"worker-x"},{"kind":"CronJob","name":"nightly-x"}]}`},
	}
}

func deployment(name string, copies int32, annotations map[string]string) *appsv1.Deployment {
	return &appsv1.Deployment{
		ObjectMeta: metav1.ObjectMeta{Namespace: namespace, Name: name, Annotations: annotations},
		Spec:       appsv1.DeploymentSpec{Replicas: &copies},
		Status:     appsv1.DeploymentStatus{Replicas: copies, UpdatedReplicas: copies, AvailableReplicas: copies},
	}
}

func nightly(off bool, annotations map[string]string) *batchv1.CronJob {
	return &batchv1.CronJob{
		ObjectMeta: metav1.ObjectMeta{Namespace: namespace, Name: "nightly-x", UID: "nightly-x", Annotations: annotations},
		Spec:       batchv1.CronJobSpec{Suspend: &off},
	}
}

func job(name, owner string, conditions ...batchv1.JobCondition) *batchv1.Job {
	controller := true

	return &batchv1.Job{
		ObjectMeta: metav1.ObjectMeta{Namespace: namespace, Name: name, OwnerReferences: []metav1.OwnerReference{
			{Kind: "CronJob", Name: owner, UID: types.UID(owner), Controller: &controller},
		}},
		Status: batchv1.JobStatus{Conditions: conditions},
	}
}

func changes(done []lifecycle.Part) string {
	var all []string
	for _, part := range done {
		all = append(all, fmt.Sprintf("%s %s", part.Name, part.Change))
	}

	return strings.Join(all, ", ")
}

func copiesOf(t *testing.T, client kubernetes.Interface, name string) int32 {
	t.Helper()

	found, err := client.AppsV1().Deployments(namespace).Get(t.Context(), name, metav1.GetOptions{})
	if err != nil {
		t.Fatal(err)
	}

	return *found.Spec.Replicas
}

func nightlyIsOff(t *testing.T, client kubernetes.Interface) bool {
	t.Helper()

	found, err := client.BatchV1().CronJobs(namespace).Get(t.Context(), "nightly-x", metav1.GetOptions{})
	if err != nil {
		t.Fatal(err)
	}

	return found.Spec.Suspend != nil && *found.Spec.Suspend
}

func want(t *testing.T, got, want string) {
	t.Helper()

	if got != want {
		t.Errorf("got  %s\nwant %s", got, want)
	}
}

func TestPauseThenResumeBringsBackWhatWasThere(t *testing.T) {
	t.Parallel()

	client := fake.NewClientset(record(), deployment("web-x", 3, nil), deployment("worker-x", 1, nil), nightly(false, nil))

	done, err := lifecycle.Pause(t.Context(), client, blog, quiet)
	if err != nil {
		t.Fatal(err)
	}
	want(t, changes(done), "nightly-x paused, worker-x paused, web-x paused")
	if copiesOf(t, client, "web-x") != 0 || copiesOf(t, client, "worker-x") != 0 || !nightlyIsOff(t, client) {
		t.Error("something still runs")
	}

	// Twice is the same as once, and must not forget the three copies.
	done, err = lifecycle.Pause(t.Context(), client, blog, quiet)
	if err != nil {
		t.Fatal(err)
	}
	want(t, changes(done), "nightly-x unchanged, worker-x unchanged, web-x unchanged")

	done, err = lifecycle.Resume(t.Context(), client, blog, quiet)
	if err != nil {
		t.Fatal(err)
	}
	want(t, changes(done), "web-x resumed, worker-x resumed, nightly-x resumed")
	if got := copiesOf(t, client, "web-x"); got != 3 {
		t.Errorf("web came back with %d copies, want 3", got)
	}
	if nightlyIsOff(t, client) {
		t.Error("the schedule is still off")
	}

	web, err := client.AppsV1().Deployments(namespace).Get(t.Context(), "web-x", metav1.GetOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if len(web.Annotations) != 0 {
		t.Errorf("the pause left %v behind", web.Annotations)
	}
}

func TestAPauseByThePHPCLIIsUnderstood(t *testing.T) {
	t.Parallel()

	client := fake.NewClientset(record(),
		deployment("web-x", 0, map[string]string{"larakube.app/paused-replicas": "2"}),
		deployment("worker-x", 0, nil),
		nightly(true, map[string]string{"larakube.app/paused-cronjob": "true"}),
	)
	if _, err := lifecycle.Resume(t.Context(), client, blog, quiet); err != nil {
		t.Fatal(err)
	}

	if got := copiesOf(t, client, "web-x"); got != 2 {
		t.Errorf("web has %d copies, want 2", got)
	}
	if got := copiesOf(t, client, "worker-x"); got != 1 {
		t.Errorf("worker has %d copies, want 1 when no number was kept", got)
	}
	if nightlyIsOff(t, client) {
		t.Error("the schedule is still off")
	}
}

func TestAScheduleTurnedOffOnPurposeStaysOff(t *testing.T) {
	t.Parallel()

	client := fake.NewClientset(record(), deployment("web-x", 1, nil), deployment("worker-x", 1, nil),
		nightly(true, nil), job("by-hand", "nightly-x"))

	for _, change := range []func(context.Context, kubernetes.Interface, registry.App, lifecycle.Report) ([]lifecycle.Part, error){
		lifecycle.Pause, lifecycle.Resume,
	} {
		if _, err := change(t.Context(), client, blog, quiet); err != nil {
			t.Fatal(err)
		}
	}

	if !nightlyIsOff(t, client) {
		t.Error("the schedule was turned on")
	}
	if _, err := client.BatchV1().Jobs(namespace).Get(t.Context(), "by-hand", metav1.GetOptions{}); err != nil {
		t.Errorf("its job was touched: %v", err)
	}
}

func TestPauseStopsOnlyTheUnfinishedJobsOfTheApp(t *testing.T) {
	t.Parallel()

	complete := batchv1.JobCondition{Type: batchv1.JobComplete, Status: corev1.ConditionTrue}
	client := fake.NewClientset(record(), deployment("web-x", 1, nil), deployment("worker-x", 1, nil), nightly(false, nil),
		job("running", "nightly-x"), job("finished", "nightly-x", complete), job("other", "someone-else"))

	if _, err := lifecycle.Pause(t.Context(), client, blog, quiet); err != nil {
		t.Fatal(err)
	}

	left, err := client.BatchV1().Jobs(namespace).List(t.Context(), metav1.ListOptions{})
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for i := range left.Items {
		names = append(names, left.Items[i].Name)
	}
	slices.Sort(names)
	want(t, strings.Join(names, ", "), "finished, other")
}

func TestAMissingPartIsReportedAndTheRestGoesOn(t *testing.T) {
	t.Parallel()

	client := fake.NewClientset(record(), deployment("web-x", 1, nil))
	done, err := lifecycle.Pause(t.Context(), client, blog, quiet)

	// The schedule is gone too, and that needs nothing.
	want(t, changes(done), "worker-x failed, web-x paused")
	if err == nil || !strings.Contains(err.Error(), "worker-x (it is no longer on the server)") {
		t.Errorf("error is %v", err)
	}
}

func TestRestartLeavesAPausedPartPaused(t *testing.T) {
	t.Parallel()

	client := fake.NewClientset(record(), deployment("web-x", 1, nil), deployment("worker-x", 0, nil))
	done, err := lifecycle.Restart(t.Context(), client, blog, time.Minute, quiet)
	if err != nil {
		t.Fatal(err)
	}
	want(t, changes(done), "web-x restarted, worker-x unchanged")

	web, err := client.AppsV1().Deployments(namespace).Get(t.Context(), "web-x", metav1.GetOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if web.Spec.Template.Annotations["kubectl.kubernetes.io/restartedAt"] == "" {
		t.Error("web did not get new copies")
	}
}

func TestRestartOfAPausedAppSaysSo(t *testing.T) {
	t.Parallel()

	client := fake.NewClientset(record(), deployment("web-x", 0, nil), deployment("worker-x", 0, nil))
	_, err := lifecycle.Restart(t.Context(), client, blog, time.Minute, quiet)
	if err == nil || err.Error() != "blog.example.com is paused: resume it instead" {
		t.Errorf("error is %v", err)
	}
}

// answering makes every read of web-x return what status says at that moment.
func answering(status func(since time.Duration) (appsv1.DeploymentStatus, error)) *fake.Clientset {
	client := fake.NewClientset(record(), deployment("web-x", 1, nil), deployment("worker-x", 0, nil))
	start := time.Now()
	client.PrependReactor("get", "deployments", func(action k8stesting.Action) (bool, runtime.Object, error) {
		if action.(k8stesting.GetAction).GetName() != "web-x" {
			return false, nil, nil
		}
		web := deployment("web-x", 1, nil)
		var err error
		web.Status, err = status(time.Since(start))

		return true, web, err
	})

	return client
}

func TestRestartWaitsForTheNewCopy(t *testing.T) {
	t.Parallel()

	refused := appsv1.DeploymentCondition{Type: appsv1.DeploymentReplicaFailure, Status: corev1.ConditionTrue, Message: "pods is forbidden: exceeded quota: guest-quota"}
	oldOnly := appsv1.DeploymentStatus{Replicas: 1, AvailableReplicas: 1}
	settled := appsv1.DeploymentStatus{Replicas: 1, UpdatedReplicas: 1, AvailableReplicas: 1}

	for name, test := range map[string]struct {
		status func(since time.Duration) (appsv1.DeploymentStatus, error)
		took   time.Duration
		err    string
	}{
		"it comes up after a while": {func(since time.Duration) (appsv1.DeploymentStatus, error) {
			if since < 30*time.Second {
				return oldOnly, nil
			}

			return settled, nil
		}, 30 * time.Second, ""},
		"it never comes up": {func(time.Duration) (appsv1.DeploymentStatus, error) {
			return oldOnly, nil
		}, time.Minute, "its new copy was not ready after 1m0s"},
		"the server is too busy to answer for a moment": {func(since time.Duration) (appsv1.DeploymentStatus, error) {
			if since > 0 && since < 20*time.Second {
				return appsv1.DeploymentStatus{}, context.DeadlineExceeded
			}

			return settled, nil
		}, 0, ""},
		"there is no room for it": {func(time.Duration) (appsv1.DeploymentStatus, error) {
			return appsv1.DeploymentStatus{Replicas: 1, AvailableReplicas: 1, Conditions: []appsv1.DeploymentCondition{refused}}, nil
		}, 10 * time.Second, "there is no room for its new copy"},
		"an earlier refusal clears": {func(since time.Duration) (appsv1.DeploymentStatus, error) {
			if since < 6*time.Second {
				return appsv1.DeploymentStatus{Replicas: 1, AvailableReplicas: 1, Conditions: []appsv1.DeploymentCondition{refused}}, nil
			}

			return settled, nil
		}, 6 * time.Second, ""},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			// Time is made up in here, so a minute passes at once.
			synctest.Test(t, func(t *testing.T) {
				start := time.Now()
				_, err := lifecycle.Restart(t.Context(), answering(test.status), blog, time.Minute, quiet)
				if test.err == "" && err != nil || test.err != "" && (err == nil || !strings.Contains(err.Error(), test.err)) {
					t.Errorf("error is %v, want %q", err, test.err)
				}
				if took := time.Since(start); took < test.took || took > test.took+4*time.Second {
					t.Errorf("took %s, want about %s", took, test.took)
				}
			})
		})
	}
}
