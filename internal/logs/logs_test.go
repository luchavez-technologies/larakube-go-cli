package logs_test

import (
	"errors"
	"strings"
	"testing"
	"time"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/client-go/kubernetes/fake"

	"github.com/luchavez-technologies/larakube-go-cli/internal/logs"
	"github.com/luchavez-technologies/larakube-go-cli/internal/parts"
)

func TestReadSaysWhyThereIsNothing(t *testing.T) {
	t.Parallel()

	ended := corev1.ContainerState{Terminated: &corev1.ContainerStateTerminated{ExitCode: 1}}
	waiting := corev1.ContainerState{Waiting: &corev1.ContainerStateWaiting{Reason: "PodInitializing"}}
	crashing := corev1.ContainerStatus{Name: "web", State: waiting, LastTerminationState: ended}
	failedStep := corev1.ContainerStatus{Name: "migrate", State: waiting, LastTerminationState: ended}

	for name, tt := range map[string]struct {
		pods     []runtime.Object
		previous bool
		want     error
		times    int // the fake server answers every container with "fake logs"
	}{
		"paused":                    {want: logs.ErrNothingRuns},
		"still starting":            {pods: []runtime.Object{pod("a", 1, nil, corev1.ContainerStatus{Name: "web", State: waiting})}, want: logs.ErrStarting},
		"never restarted":           {pods: []runtime.Object{pod("a", 1, nil, corev1.ContainerStatus{Name: "web"})}, previous: true, want: logs.ErrNotRestarted},
		"keeps stopping":            {pods: []runtime.Object{pod("a", 1, nil, crashing)}, times: 1},
		"before it stopped":         {pods: []runtime.Object{pod("a", 1, nil, crashing)}, previous: true, times: 1},
		"a set-up step fails":       {pods: []runtime.Object{pod("a", 1, &failedStep, corev1.ContainerStatus{Name: "web", State: waiting})}, times: 1},
		"the newest copy, not both": {pods: []runtime.Object{pod("a", 1, nil, crashing), pod("b", 2, nil, corev1.ContainerStatus{Name: "web", State: waiting})}, want: logs.ErrStarting},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			deployment := &appsv1.Deployment{
				ObjectMeta: metav1.ObjectMeta{Name: "web", Namespace: "apps"},
				Spec:       appsv1.DeploymentSpec{Selector: &metav1.LabelSelector{MatchLabels: map[string]string{"app": "web"}}},
			}
			client := fake.NewClientset(append(tt.pods, deployment)...)

			var out strings.Builder
			err := logs.Read(t.Context(), client, parts.Part{Namespace: "apps", Name: "web"}, logs.Options{Lines: 10, Previous: tt.previous}, &out)
			if !errors.Is(err, tt.want) {
				t.Fatalf("err = %v, want %v", err, tt.want)
			}
			if got := strings.Count(out.String(), "fake logs"); got != tt.times {
				t.Errorf("read %d containers, want %d", got, tt.times)
			}
		})
	}
}

func pod(name string, minute int, step *corev1.ContainerStatus, main corev1.ContainerStatus) *corev1.Pod {
	made := &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{
			Name: name, Namespace: "apps", Labels: map[string]string{"app": "web"},
			CreationTimestamp: metav1.NewTime(time.Date(2026, 1, 1, 0, minute, 0, 0, time.UTC)),
		},
		Status: corev1.PodStatus{ContainerStatuses: []corev1.ContainerStatus{main}},
	}
	if step != nil {
		made.Status.InitContainerStatuses = []corev1.ContainerStatus{*step}
	}

	return made
}
