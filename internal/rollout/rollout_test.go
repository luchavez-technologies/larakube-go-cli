package rollout

import (
	"strings"
	"testing"
	"testing/synctest"
	"time"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes/fake"

	"github.com/luchavez-technologies/larakube-go-cli/internal/record"
)

var blog = metav1.ObjectMeta{Name: "blog", Namespace: "apps", Generation: 2} //nolint:gochecknoglobals // A fixture that no test changes.

func refs() []record.Ref {
	return []record.Ref{{Kind: "Service", Name: "blog", Namespace: "apps"}, {Kind: "Deployment", Name: "blog", Namespace: "apps"}}
}

func TestLook(t *testing.T) {
	t.Parallel()
	works := appsv1.DeploymentStatus{ObservedGeneration: 2, Replicas: 1, UpdatedReplicas: 1, ReadyReplicas: 1, AvailableReplicas: 1}
	tests := map[string]struct {
		change  func(*appsv1.DeploymentStatus)
		settled bool
	}{
		"it runs":                        {func(*appsv1.DeploymentStatus) {}, true},
		"the server has not looked yet":  {func(s *appsv1.DeploymentStatus) { s.ObservedGeneration = 1 }, false},
		"only the old copy works":        {func(s *appsv1.DeploymentStatus) { s.Replicas, s.UpdatedReplicas = 2, 1 }, false},
		"the new copy has not been made": {func(s *appsv1.DeploymentStatus) { s.UpdatedReplicas = 0 }, false},
	}
	for name, test := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			deployment := &appsv1.Deployment{ObjectMeta: blog, Status: works}
			test.change(&deployment.Status)
			got, err := Look(t.Context(), fake.NewClientset(deployment), refs()[1])
			if err != nil || got.Settled != test.settled {
				t.Errorf("got %+v, %v, want settled %v", got, err, test.settled)
			}
		})
	}
}

func TestWaitSaysWhatTheNewestCopySaid(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		labels := map[string]string{"app": "blog"}
		pod := func(name string, age time.Duration, steps ...corev1.ContainerStatus) *corev1.Pod {
			return &corev1.Pod{
				ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: "apps", Labels: labels, CreationTimestamp: metav1.NewTime(time.Now().Add(-age))},
				Status:     corev1.PodStatus{InitContainerStatuses: steps},
			}
		}
		broken := func(name, message string) corev1.ContainerStatus {
			return corev1.ContainerStatus{Name: name, State: corev1.ContainerState{Waiting: &corev1.ContainerStateWaiting{Message: message}}}
		}
		done := corev1.ContainerStatus{Name: "wait", State: corev1.ContainerState{Terminated: &corev1.ContainerStateTerminated{}}}
		client := fake.NewClientset(
			&appsv1.Deployment{ObjectMeta: blog, Spec: appsv1.DeploymentSpec{Selector: &metav1.LabelSelector{MatchLabels: labels}}},
			pod("old", time.Hour, broken("web", "an older problem")),
			pod("new", time.Minute, done, broken("migrate", `secret "blog" not found`)),
		)
		err := Wait(t.Context(), client, refs(), time.Minute)
		if err == nil {
			t.Fatal("want an error")
		}
		for _, want := range []string{"blog was not ready after 1m0s", `"migrate"`, `secret "blog" not found`, "fake logs"} {
			if !strings.Contains(err.Error(), want) {
				t.Errorf("%q is not in: %v", want, err)
			}
		}
		if strings.Contains(err.Error(), "older") {
			t.Errorf("it blames the old copy: %v", err)
		}
	})
}
