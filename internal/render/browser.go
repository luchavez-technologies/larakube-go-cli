package render

import "github.com/luchavez-technologies/larakube-go-cli/internal/appspec"

const (
	browserImage = "docker.io/chromedp/headless-shell:160.0.8195.45"
	browserPort  = int64(9222)
)

// browser is a Chrome of the app's own, for an app in a rented space. Chrome's control port has no login,
// so renters never share one.
func (r *renderer) browser() []Object {
	name := r.token("browser")
	probe := func(delay, every int64) map[string]any {
		return map[string]any{
			"httpGet":             map[string]any{"path": "/json/version", "port": browserPort},
			"initialDelaySeconds": delay, "periodSeconds": every,
		}
	}
	podLabels := plain(r.labels)
	podLabels["app"] = name

	return []Object{
		{
			"apiVersion": "apps/v1", "kind": "Deployment", "metadata": r.metadata(name),
			"spec": map[string]any{
				"replicas": int64(1),
				"selector": map[string]any{"matchLabels": map[string]any{"app": name}},
				"template": map[string]any{
					"metadata": map[string]any{"labels": podLabels},
					"spec": map[string]any{
						"automountServiceAccountToken": false,
						"containers": []any{map[string]any{
							"name": "browser", "image": browserImage,
							"ports":        []any{map[string]any{"name": "cdp", "containerPort": browserPort}},
							"volumeMounts": []any{map[string]any{"name": "dshm", "mountPath": "/dev/shm"}},
							"resources": map[string]any{
								"requests": map[string]any{"cpu": "50m", "memory": "256Mi"},
								"limits":   map[string]any{"cpu": "500m", "memory": "512Mi"},
							},
							"readinessProbe": probe(3, 10), "livenessProbe": probe(5, 20),
						}},
						// Chrome crashes on the 64 MB of shared memory a pod gets by itself.
						"volumes": []any{map[string]any{"name": "dshm", "emptyDir": map[string]any{"medium": "Memory", "sizeLimit": "256Mi"}}},
					},
				},
			},
		},
		BrowserService(r.spec, r.install.Instance, r.namespace),
	}
}

// BrowserService is how the app reaches its own browser.
func BrowserService(spec *appspec.Spec, instance, namespace string) Object {
	name := spec.TokenName("browser", instance, "")

	return Object{
		"apiVersion": "v1", "kind": "Service",
		"metadata": map[string]any{"name": name, "namespace": namespace, "labels": plain(Labels(spec, instance))},
		"spec": map[string]any{
			"type": "ClusterIP", "selector": map[string]any{"app": name},
			"ports": []any{map[string]any{"name": "cdp", "protocol": "TCP", "port": browserPort, "targetPort": browserPort}},
		},
	}
}
