package render

import (
	"bytes"
	"encoding/json"
	"fmt"
	"regexp"
	"slices"
	"strings"

	"github.com/luchavez-technologies/larakube-go-cli/internal/appspec"
)

// stepImage is a small program that sends the requests from inside the cluster.
const stepImage = "ghcr.io/luchavez-technologies/larakube-http-step:v0.1.0@sha256:b40b3520f57b1d47ee5a91bd1b1a468d12b07bb3419b80de4c63ebb4b4ccff0b"

var notInVariable = regexp.MustCompile(`[^A-Za-z0-9]+`)

// withSetup adds the Job that sends the package's requests to the app, and the list it reads.
func (r *renderer) withSetup(objects []Object) ([]Object, error) {
	if len(r.spec.Steps) == 0 {
		return objects, nil
	}
	list := make([]any, 0, len(r.spec.Steps))
	for _, step := range r.spec.Steps {
		filled, err := r.step(step)
		if err != nil {
			return nil, fmt.Errorf("the setup step %q: %w", step.Name, err)
		}
		list = append(list, filled)
	}
	compact, err := asJSON(list)
	if err != nil {
		return nil, err
	}
	var text bytes.Buffer
	if err := json.Indent(&text, []byte(compact), "", "    "); err != nil {
		return nil, err
	}

	name := r.token("setup")

	return append(objects,
		Object{"apiVersion": "v1", "kind": "ConfigMap", "metadata": r.metadata(name), "data": map[string]any{"steps.json": text.String() + "\n"}},
		r.setupJob(name),
	), nil
}

func (r *renderer) step(step appspec.Step) (ordered, error) {
	path, err := r.fill(step.Path)
	if err != nil {
		return nil, err
	}
	request := ordered{{"name", step.Name}, {"method", step.Method}, {"path", path}}
	if address := r.stepAddress(step.Component, step.Port); address != r.stepAddress("", 0) {
		request = append(request, field{"base_url", address})
	}
	if len(step.Headers) > 0 {
		var headers ordered
		for _, header := range step.Headers {
			value, err := r.fill(header.Value)
			if err != nil {
				return nil, err
			}
			headers = append(headers, field{header.Name, value})
		}
		request = append(request, field{"headers", headers})
	}
	if step.Body != nil {
		body, err := r.fillNode(step.Body)
		if err != nil {
			return nil, err
		}
		request = append(request, field{"body", body})
	}
	if auth := step.Auth; auth != nil {
		login := ordered{{"scheme", auth.Scheme}, {"secret_env", secretVariable(auth.SecretKey)}}
		login = withText(login, "username", auth.Username)
		request = append(request, field{"auth", withText(login, "header", auth.Header)})
	}
	if step.Skip != nil {
		question, err := r.skip(step.Skip)
		if err != nil {
			return nil, err
		}
		request = append(request, field{"skip_when", question})
	}

	return request, nil
}

func (r *renderer) skip(skip *appspec.Skip) (ordered, error) {
	path, err := r.fill(skip.Path)
	if err != nil {
		return nil, err
	}
	question := ordered{{"method", skip.Method}, {"path", path}}
	if skip.Body != nil {
		body, err := r.fillNode(skip.Body)
		if err != nil {
			return nil, err
		}
		question = append(question, field{"body", body})
	}
	if skip.Status != 0 {
		question = append(question, field{"status", skip.Status})
	}
	question = withText(question, "json_path", skip.JSONPath)
	if skip.Equals != nil {
		equals, err := r.fillNode(skip.Equals)
		if err != nil {
			return nil, err
		}
		question = append(question, field{"equals", equals})
	}
	contains, err := r.fill(skip.Contains)
	if err != nil {
		return nil, err
	}

	return withText(question, "contains", contains), nil
}

// stepAddress is where a part of the app answers inside the cluster.
func (r *renderer) stepAddress(component string, port int64) string {
	if port == 0 {
		port = 80
		if len(r.spec.Hosts) > 0 {
			if own, ok := r.spec.Hosts[0]["port"].(int64); ok {
				port = own
			}
		}
	}

	return fmt.Sprintf("http://%s.%s.svc.cluster.local:%d", r.spec.PartName(r.install.Instance, component), r.namespace, port)
}

func (r *renderer) setupJob(name string) Object {
	container := map[string]any{
		"name": "setup", "image": stepImage,
		"args": []any{"--base-url=" + r.stepAddress("", 0), "--steps=/steps/steps.json"},
		"resources": map[string]any{
			"requests": map[string]any{"cpu": "10m", "memory": "16Mi"},
			"limits":   map[string]any{"memory": "64Mi"},
		},
		"securityContext": map[string]any{
			"allowPrivilegeEscalation": false, "readOnlyRootFilesystem": true,
			"capabilities": map[string]any{"drop": []any{"ALL"}},
		},
		"volumeMounts": []any{map[string]any{"name": "steps", "mountPath": "/steps", "readOnly": true}},
	}
	var variables []any
	for _, key := range r.stepSecrets() {
		variables = append(variables, map[string]any{"name": secretVariable(key), "valueFrom": map[string]any{
			"secretKeyRef": map[string]any{"name": r.spec.CredentialsSecret(r.install.Instance), "key": key},
		}})
	}
	if len(variables) > 0 {
		container["env"] = variables
	}

	return Object{
		"apiVersion": "batch/v1", "kind": "Job", "metadata": r.metadata(name),
		"spec": map[string]any{
			"backoffLimit": int64(1), "activeDeadlineSeconds": int64(180), "ttlSecondsAfterFinished": int64(600),
			"template": map[string]any{
				"metadata": map[string]any{"labels": plain(r.labels)},
				"spec": map[string]any{
					"restartPolicy": "Never", "automountServiceAccountToken": false,
					"securityContext": map[string]any{
						"runAsNonRoot": true, "runAsUser": int64(65532), "runAsGroup": int64(65532),
						"seccompProfile": map[string]any{"type": "RuntimeDefault"},
					},
					"containers": []any{container},
					"volumes":    []any{map[string]any{"name": "steps", "configMap": map[string]any{"name": name}}},
				},
			},
		},
	}
}

// stepSecrets is the logins the steps use, each once, in the order of their variables.
func (r *renderer) stepSecrets() []string {
	var keys []string
	for _, step := range r.spec.Steps {
		if step.Auth != nil && !slices.Contains(keys, step.Auth.SecretKey) {
			keys = append(keys, step.Auth.SecretKey)
		}
	}
	slices.SortFunc(keys, func(a, b string) int { return strings.Compare(secretVariable(a), secretVariable(b)) })

	return keys
}

func secretVariable(key string) string {
	return "SETUP_SECRET_" + strings.ToUpper(notInVariable.ReplaceAllString(key, "_"))
}

func withText(fields ordered, name, value string) ordered {
	if value == "" {
		return fields
	}

	return append(fields, field{name, value})
}
