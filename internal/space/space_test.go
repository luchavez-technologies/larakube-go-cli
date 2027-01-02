package space_test

import (
	"errors"
	"strings"
	"testing"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/client-go/kubernetes/fake"

	"github.com/luchavez-technologies/larakube-go-cli/internal/space"
)

const rented = "larakube-guest-team1234ab"

func quota(annotations map[string]string, memory, cpu string) *corev1.ResourceQuota {
	return &corev1.ResourceQuota{
		ObjectMeta: metav1.ObjectMeta{Name: "guest-quota", Namespace: rented, Annotations: annotations},
		Spec:       corev1.ResourceQuotaSpec{Hard: corev1.ResourceList{"requests.memory": resource.MustParse(memory), "requests.cpu": resource.MustParse(cpu)}},
	}
}

func running(app, memory, cpu string) *appsv1.Deployment {
	return &appsv1.Deployment{
		ObjectMeta: metav1.ObjectMeta{Name: app, Namespace: rented, Labels: map[string]string{"luchtech.dev/tool": app, "luchtech.dev/instance": "x"}},
		Spec: appsv1.DeploymentSpec{Template: corev1.PodTemplateSpec{Spec: corev1.PodSpec{Containers: []corev1.Container{{
			Resources: corev1.ResourceRequirements{Requests: corev1.ResourceList{"memory": resource.MustParse(memory), "cpu": resource.MustParse(cpu)}},
		}}}}},
	}
}

func part(copies any, containers ...any) map[string]any {
	return map[string]any{"kind": "Deployment", "spec": map[string]any{"replicas": copies, "template": map[string]any{"spec": map[string]any{"containers": containers}}}}
}

func container(memory, cpu any) map[string]any {
	return map[string]any{"name": "a", "resources": map[string]any{"requests": map[string]any{"memory": memory, "cpu": cpu}}}
}

// The plan has 768 MB and half a core, of which another app takes 256 MB and a tenth of a core.
func TestFits(t *testing.T) {
	t.Parallel()
	first := part(1, container("128Mi", "50m"))
	template, ok := first["spec"].(map[string]any)["template"].(map[string]any)["spec"].(map[string]any)
	if !ok {
		t.Fatal("no template")
	}
	template["initContainers"] = []any{container("600Mi", "50m")}

	for name, test := range map[string]struct {
		objects []map[string]any
		want    string
	}{
		"the last bit of the plan":      {[]map[string]any{part(1, container("384Mi", "50m")), part(1, container("128Mi", "0.05"))}, ""},
		"more than the plan":            {[]map[string]any{part(1, container("400Mi", "50m")), part(1, container("128Mi", "50m"))}, "needs 528 MB of memory, and the space has 512 MB for it out of 768 MB"},
		"two copies":                    {[]map[string]any{part(2, container("300Mi", "50m"))}, "needs 600 MB of memory"},
		"a paused part":                 {[]map[string]any{part(0, container("2Gi", "4"))}, ""},
		"too much processor":            {[]map[string]any{part(1, container("128Mi", "450m"))}, "needs 0.45 of a core of processor, and the space has 0.4 of a core for it out of 0.5 of a core"},
		"both":                          {[]map[string]any{part(1, container("1Gi", 1))}, "; it also needs 1 of a core"},
		"only a limit":                  {[]map[string]any{part(1, map[string]any{"resources": map[string]any{"limits": map[string]any{"memory": "1Gi"}}})}, "needs 1024 MB"},
		"no figures, nine of them":      {[]map[string]any{part(9, map[string]any{"name": "a"})}, "needs 576 MB of memory"},
		"a large first step":            {[]map[string]any{first}, "needs 600 MB of memory"},
		"what runs in neither of these": {[]map[string]any{{"kind": "Service", "spec": map[string]any{"replicas": "many"}}}, ""},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			client := fake.NewClientset(
				quota(map[string]string{"larakube.app/plan-memory": "768Mi", "larakube.app/plan-cpu": "500m"}, "2Gi", "2"), running("other", "256Mi", "100m"), running("blog", "700Mi", "400m"),
			)
			err := space.Fits(t.Context(), client, rented, test.objects, "blog", "x")
			if test.want == "" {
				if err != nil {
					t.Errorf("err = %v, want none", err)
				}

				return
			}
			var tooBig *space.TooBigError
			if !errors.As(err, &tooBig) || !strings.Contains(err.Error(), test.want) || !strings.Contains(err.Error(), "Nothing was changed") {
				t.Errorf("err = %v, want %q", err, test.want)
			}
		})
	}
}

func TestWhereThereIsNoPlan(t *testing.T) {
	t.Parallel()
	huge := []map[string]any{part(1, container("64Gi", "32"))}
	for name, test := range map[string]struct {
		namespace string
		objects   []runtime.Object
		fits      bool
	}{
		"another namespace":                {"larakube-shared", []runtime.Object{quota(nil, "1Gi", "1")}, true},
		"a space without limits":           {rented, nil, true},
		"limits from before plans existed": {rented, []runtime.Object{quota(nil, "1Gi", "1")}, false},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			if err := space.Fits(t.Context(), fake.NewClientset(test.objects...), test.namespace, huge, "blog", "x"); (err == nil) != test.fits {
				t.Errorf("err = %v, fits = %v", err, test.fits)
			}
		})
	}
}
