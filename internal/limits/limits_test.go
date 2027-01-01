package limits_test

import (
	"encoding/json"
	"errors"
	"testing"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/client-go/kubernetes/fake"
	metricsfake "k8s.io/metrics/pkg/client/clientset/versioned/fake"

	"github.com/luchavez-technologies/larakube-go-cli/internal/kube"
	"github.com/luchavez-technologies/larakube-go-cli/internal/limits"
	"github.com/luchavez-technologies/larakube-go-cli/internal/registry"
)

func TestRead(t *testing.T) {
	t.Parallel()

	own := `"appliedResources": [{"kind": "Deployment", "name": "web-blog"}, {"kind": "StatefulSet", "name": "db-blog"}]`
	node := &corev1.Node{ObjectMeta: metav1.ObjectMeta{Name: "one"}, Status: corev1.NodeStatus{Capacity: amounts("4Gi", "2")}}
	plan := &corev1.ResourceQuota{ObjectMeta: metav1.ObjectMeta{
		Name: "guest-quota", Namespace: "larakube-guest-mine",
		Annotations: map[string]string{"larakube.app/plan-memory": "1Gi", "larakube.app/plan-cpu": "500m"},
	}}

	for name, tt := range map[string]struct {
		namespace, record         string
		extra                     runtime.Object
		defaults, chosen, largest string
	}{
		"nothing chosen":             {"apps", `{` + own + `}`, node, `{"memory_mb":512,"cpu_m":250}`, `{"memory_mb":null,"cpu_m":null}`, `{"memory_mb":4096,"cpu_m":2000}`},
		"chosen, the app's own kept": {"apps", `{` + own + `, "limits": {"web/app": {"memory": "512Mi"}}, "package_limits": {"web/app": {"memory": "256Mi"}}}`, node, `{"memory_mb":256,"cpu_m":250}`, `{"memory_mb":512,"cpu_m":null}`, `{"memory_mb":4096,"cpu_m":2000}`},
		"chosen, the app's own lost": {"apps", `{` + own + `, "limits": {"web/app": {"memory": "512Mi"}}}`, node, `{"memory_mb":null,"cpu_m":250}`, `{"memory_mb":512,"cpu_m":null}`, `{"memory_mb":4096,"cpu_m":2000}`},
		"in a rented space":          {"larakube-guest-mine", `{` + own + `}`, plan, `{"memory_mb":512,"cpu_m":250}`, `{"memory_mb":null,"cpu_m":null}`, `{"memory_mb":1024,"cpu_m":500}`},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			app := registry.App{Name: "blog", Instance: "blog", Namespace: tt.namespace, Record: "record"}
			template := func(container string, limit corev1.ResourceList) corev1.PodTemplateSpec {
				return corev1.PodTemplateSpec{Spec: corev1.PodSpec{Containers: []corev1.Container{{
					Name: container, Resources: corev1.ResourceRequirements{Limits: limit},
				}}}}
			}
			client := &kube.Client{Metrics: metricsfake.NewSimpleClientset(), Interface: fake.NewClientset(
				tt.extra,
				&corev1.ConfigMap{ObjectMeta: metav1.ObjectMeta{Name: "record", Namespace: tt.namespace}, Data: map[string]string{"meta.json": tt.record}},
				&appsv1.Deployment{ObjectMeta: metav1.ObjectMeta{Name: "web-blog", Namespace: tt.namespace}, Spec: appsv1.DeploymentSpec{Template: template("app", amounts("512Mi", "250m"))}},
				&appsv1.StatefulSet{ObjectMeta: metav1.ObjectMeta{Name: "db-blog", Namespace: tt.namespace}, Spec: appsv1.StatefulSetSpec{Template: template("db", nil)}},
			)}

			got, err := limits.Read(t.Context(), client, app)
			if err != nil {
				t.Fatal(err)
			}
			if len(got.Parts) != 2 || got.Parts[0].ID != "web/app" || got.Parts[1].ID != "db/db" {
				t.Fatalf("parts = %s, want web/app and db/db", asJSON(t, got.Parts))
			}
			for what, pair := range map[string][2]string{
				"default": {asJSON(t, got.Parts[0].Default), tt.defaults},
				"chosen":  {asJSON(t, got.Parts[0].Chosen), tt.chosen},
				"most":    {asJSON(t, got.Most), tt.largest},
			} {
				if pair[0] != pair[1] {
					t.Errorf("%s = %s, want %s", what, pair[0], pair[1])
				}
			}
		})
	}
}

func TestTheSharedServicesHaveNoLimitsHere(t *testing.T) {
	t.Parallel()

	if _, err := limits.Read(t.Context(), &kube.Client{}, registry.App{Name: "plex"}); !errors.Is(err, limits.ErrShared) {
		t.Errorf("err = %v, want %v", err, limits.ErrShared)
	}
}

func amounts(memory, cpu string) corev1.ResourceList {
	return corev1.ResourceList{corev1.ResourceMemory: resource.MustParse(memory), corev1.ResourceCPU: resource.MustParse(cpu)}
}

func asJSON(t *testing.T, value any) string {
	t.Helper()
	raw, err := json.Marshal(value)
	if err != nil {
		t.Fatal(err)
	}

	return string(raw)
}
