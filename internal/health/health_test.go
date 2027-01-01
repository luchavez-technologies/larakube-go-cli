package health_test

import (
	"testing"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/client-go/kubernetes/fake"
	k8stesting "k8s.io/client-go/testing"
	metricsv1beta1 "k8s.io/metrics/pkg/apis/metrics/v1beta1"
	metricsfake "k8s.io/metrics/pkg/client/clientset/versioned/fake"

	"github.com/luchavez-technologies/larakube-go-cli/internal/health"
	"github.com/luchavez-technologies/larakube-go-cli/internal/kube"
	"github.com/luchavez-technologies/larakube-go-cli/internal/registry"
)

const namespace = "larakube-blog"

// What the naming rule calls the one Deployment of blog.
const blogPart = "blog-blog-example-com"

var blog = registry.App{Name: "blog", Instance: "blog-example-com", Host: "blog.example.com", Namespace: namespace}

func deployment(name string, replicas int32, conditions ...appsv1.DeploymentCondition) *appsv1.Deployment {
	return &appsv1.Deployment{
		ObjectMeta: metav1.ObjectMeta{Namespace: namespace, Name: name},
		Spec: appsv1.DeploymentSpec{
			Replicas: &replicas,
			Selector: &metav1.LabelSelector{MatchLabels: map[string]string{"app": name}},
			Template: corev1.PodTemplateSpec{Spec: corev1.PodSpec{Containers: []corev1.Container{{
				Name:      "web",
				Resources: corev1.ResourceRequirements{Limits: corev1.ResourceList{corev1.ResourceMemory: resource.MustParse("352Mi")}},
			}}}},
		},
		Status: appsv1.DeploymentStatus{Conditions: conditions},
	}
}

func pod(status corev1.PodStatus) *corev1.Pod {
	return &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{Namespace: namespace, Name: blogPart + "-abc", Labels: map[string]string{"app": blogPart}},
		Status:     status,
	}
}

func web(ready bool, state corev1.ContainerState) corev1.PodStatus {
	return corev1.PodStatus{ContainerStatuses: []corev1.ContainerStatus{{Name: "web", Ready: ready, State: state}}}
}

func waiting(reason string) corev1.ContainerState {
	return corev1.ContainerState{Waiting: &corev1.ContainerStateWaiting{Reason: reason}}
}

func ended(reason string, code int32) corev1.ContainerState {
	return corev1.ContainerState{Terminated: &corev1.ContainerStateTerminated{Reason: reason, ExitCode: code}}
}

func check(t *testing.T, app registry.App, objects ...runtime.Object) []health.Part {
	t.Helper()

	parts, err := health.Check(t.Context(), &kube.Client{
		Interface: fake.NewClientset(objects...), Metrics: metricsfake.NewSimpleClientset(),
	}, app)
	if err != nil {
		t.Fatal(err)
	}

	return parts
}

func TestCopyStates(t *testing.T) {
	t.Parallel()

	running := corev1.ContainerState{Running: &corev1.ContainerStateRunning{}}
	migrating := func(state corev1.ContainerState) corev1.PodStatus {
		status := web(false, waiting("PodInitializing"))
		status.InitContainerStatuses = []corev1.ContainerStatus{{Name: "migrate", RestartCount: 4, State: state}}

		return status
	}

	tests := map[string]struct {
		status corev1.PodStatus
		want   health.Copy
	}{
		"running":                    {web(true, running), health.Copy{State: health.Running}},
		"up but not ready yet":       {web(false, running), health.Copy{State: health.Starting}},
		"container being made":       {web(false, waiting("ContainerCreating")), health.Copy{State: health.Starting, Reason: "ContainerCreating"}},
		"nothing known yet":          {corev1.PodStatus{}, health.Copy{State: health.Starting}},
		"keeps crashing":             {web(false, waiting("CrashLoopBackOff")), health.Copy{State: health.Failing, Reason: "CrashLoopBackOff"}},
		"stopped":                    {web(false, ended("OOMKilled", 137)), health.Copy{State: health.Failing, Reason: "OOMKilled"}},
		"image not found":            {web(false, waiting("ImagePullBackOff")), health.Copy{State: health.NoImage, Reason: "ImagePullBackOff"}},
		"set-up step keeps crashing": {migrating(waiting("CrashLoopBackOff")), health.Copy{State: health.Failing, Reason: "CrashLoopBackOff", Step: "migrate", Restarts: 4}},
		"set-up step failed":         {migrating(ended("", 1)), health.Copy{State: health.Failing, Reason: "Error", Step: "migrate", Restarts: 4}},
		"set-up step passed":         {migrating(ended("Completed", 0)), health.Copy{State: health.Starting, Reason: "PodInitializing"}},
		"set-up image not found":     {migrating(waiting("ErrImagePull")), health.Copy{State: health.NoImage, Reason: "ErrImagePull"}},
		"no room": {
			corev1.PodStatus{Conditions: []corev1.PodCondition{{Type: corev1.PodScheduled, Status: corev1.ConditionFalse, Reason: "Unschedulable"}}},
			health.Copy{State: health.NoRoom, Reason: "Unschedulable"},
		},
	}

	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			parts := check(t, blog, deployment(blogPart, 1), pod(tt.status))
			if len(parts) != 1 || len(parts[0].Copies) != 1 {
				t.Fatalf("parts = %+v, want one part with one copy", parts)
			}
			got := parts[0].Copies[0]
			if got.State != tt.want.State || got.Reason != tt.want.Reason || got.Step != tt.want.Step || got.Restarts != tt.want.Restarts {
				t.Errorf("copy = %+v, want %+v", got, tt.want)
			}
		})
	}
}

func TestLastEndIsKeptWhileACopyWaitsToRestart(t *testing.T) {
	t.Parallel()

	status := web(false, waiting("CrashLoopBackOff"))
	status.ContainerStatuses[0].LastTerminationState = ended("OOMKilled", 137)

	end := check(t, blog, deployment(blogPart, 1), pod(status))[0].Copies[0].LastEnd
	if end == nil || end.Reason != "OOMKilled" || end.ExitCode != 137 {
		t.Errorf("last end = %+v, want OOMKilled with 137", end)
	}
}

func TestPartWithoutPods(t *testing.T) {
	t.Parallel()

	if part := check(t, blog, deployment(blogPart, 0))[0]; part.Wanted != 0 || len(part.Copies) != 0 || part.Missing {
		t.Errorf("a paused part = %+v", part)
	}

	refused := appsv1.DeploymentCondition{Type: appsv1.DeploymentReplicaFailure, Status: corev1.ConditionTrue, Reason: "FailedCreate"}
	part := check(t, blog, deployment(blogPart, 1, refused))[0]
	if len(part.Copies) != 1 || part.Copies[0].State != health.NoRoom {
		t.Errorf("a part its quota refused = %+v, want no room", part)
	}
}

func TestPartsComeFromWhatTheInstallRecorded(t *testing.T) {
	t.Parallel()

	app := blog
	app.Record = "blog-app-spec"
	record := &corev1.ConfigMap{
		ObjectMeta: metav1.ObjectMeta{Namespace: namespace, Name: app.Record},
		Data: map[string]string{"meta.json": `{"appliedResources":[
			{"kind":"Secret","name":"blog-secret"},
			{"kind":"Deployment","name":"blog-web"},
			{"kind":"Deployment","name":"blog-worker"},
			{"kind":"Deployment","name":"blog-web"}
		]}`},
	}

	parts := check(t, app, record, deployment("blog-web", 1), deployment("someone-else-blog-example-com", 1))
	if len(parts) != 2 || parts[0].Name != "blog-web" || parts[1].Name != "blog-worker" {
		t.Fatalf("parts = %+v, want blog-web then blog-worker", parts)
	}
	if parts[0].Missing || !parts[1].Missing {
		t.Errorf("missing = %v, %v; want only the worker to be missing", parts[0].Missing, parts[1].Missing)
	}
}

func TestMemoryIsReportedOrLeftOut(t *testing.T) {
	t.Parallel()

	running := web(true, corev1.ContainerState{Running: &corev1.ContainerStateRunning{}})

	part := check(t, blog, deployment(blogPart, 1), pod(running))[0]
	if part.Copies[0].MemoryUsedMB != nil || part.MemoryLimitMB == nil || *part.MemoryLimitMB != 352 {
		t.Errorf("without metrics: used = %v, limit = %v", part.Copies[0].MemoryUsedMB, part.MemoryLimitMB)
	}

	metrics := metricsfake.NewSimpleClientset()
	metrics.PrependReactor("list", "*", func(k8stesting.Action) (bool, runtime.Object, error) {
		return true, &metricsv1beta1.PodMetricsList{Items: []metricsv1beta1.PodMetrics{{
			ObjectMeta: metav1.ObjectMeta{Name: blogPart + "-abc", Labels: map[string]string{"app": blogPart}},
			Containers: []metricsv1beta1.ContainerMetrics{
				{Usage: corev1.ResourceList{corev1.ResourceMemory: resource.MustParse("100Mi")}},
				{Usage: corev1.ResourceList{corev1.ResourceMemory: resource.MustParse("21Mi")}},
			},
		}}}, nil
	})
	parts, err := health.Check(t.Context(), &kube.Client{Interface: fake.NewClientset(deployment(blogPart, 1), pod(running)), Metrics: metrics}, blog)
	if err != nil {
		t.Fatal(err)
	}
	if used := parts[0].Copies[0].MemoryUsedMB; used == nil || *used != 121 {
		t.Errorf("with metrics: used = %v, want 121", used)
	}
}

func TestAnAppWithoutPartsIsAnError(t *testing.T) {
	t.Parallel()

	_, err := health.Check(t.Context(), &kube.Client{Interface: fake.NewClientset(), Metrics: metricsfake.NewSimpleClientset()}, blog)
	if err == nil {
		t.Error("an app with no parts was reported as healthy")
	}
}
