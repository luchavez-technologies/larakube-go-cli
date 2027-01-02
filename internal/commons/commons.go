// Package commons gives an app its own part of what a server shares between its apps: a database, a
// space in Valkey and storage, each with a login that opens nothing else.
package commons

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"slices"
	"strings"
	"time"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/dynamic"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/util/exec"

	"github.com/luchavez-technologies/larakube-go-cli/internal/parts"
)

// Namespace is where the shared services run.
const Namespace = "larakube-plex"

const answerWithin = time.Minute

// Exec runs a program in a container. What it complains about is kept apart from what it prints.
type Exec func(ctx context.Context, pod *corev1.Pod, container string, command []string, in io.Reader, out, complaints io.Writer) error

// Server is where the shared services are. Objects reaches the kinds Kubernetes doesn't have of its own. On
// someone's own computer, Local keeps a password until it is asked to change.
type Server struct {
	Client  kubernetes.Interface
	Objects dynamic.Interface
	Exec    Exec
	Local   bool
}

// put sets some keys of a Secret, removes those with nothing, and leaves its others alone.
func put(ctx context.Context, client kubernetes.Interface, namespace, name string, values map[string][]byte) error {
	patch, err := json.Marshal(map[string]any{"data": values})
	if err != nil {
		return err
	}
	secrets := client.CoreV1().Secrets(namespace)
	_, err = secrets.Patch(ctx, name, types.MergePatchType, patch, metav1.PatchOptions{})
	if apierrors.IsNotFound(err) {
		maps.DeleteFunc(values, func(_ string, value []byte) bool { return value == nil })
		_, err = secrets.Create(ctx, &corev1.Secret{
			ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: namespace, Labels: map[string]string{"app.kubernetes.io/managed-by": "larakube"}},
			Data:       values,
		}, metav1.CreateOptions{})
	}

	return err
}

func runningPod(ctx context.Context, client kubernetes.Interface, name string) (*corev1.Pod, error) {
	copies, err := parts.Copies(ctx, client, parts.Part{Namespace: Namespace, Name: name})
	if apierrors.IsNotFound(err) {
		return nil, fmt.Errorf("the server has no shared %s: add it on its Plex Commons page first", name)
	}
	if err != nil {
		return nil, err
	}
	for i := range copies {
		ready := slices.ContainsFunc(copies[i].Status.Conditions, func(condition corev1.PodCondition) bool {
			return condition.Type == corev1.PodReady && condition.Status == corev1.ConditionTrue
		})
		if ready && copies[i].DeletionTimestamp == nil {
			return &copies[i], nil
		}
	}

	return nil, fmt.Errorf("the server's shared %s isn't running", name)
}

// refusedError is a program that ran and said no, which is not the same as one that could not be reached.
type refusedError struct{ reason string }

func (e *refusedError) Error() string { return e.reason }

// run gives a program something to read, and turns its last complaint into the error, without the password.
func run(ctx context.Context, do Exec, pod *corev1.Pod, command []string, in, password string, out io.Writer) error {
	ctx, cancel := context.WithTimeout(ctx, answerWithin)
	defer cancel()

	var complaints bytes.Buffer
	err := do(ctx, pod, pod.Spec.Containers[0].Name, command, strings.NewReader(in), out, &complaints)
	var exit exec.ExitError
	if err == nil || !errors.As(err, &exit) {
		return err
	}
	lines := strings.Split(strings.TrimSpace(complaints.String()), "\n")
	reason := strings.TrimSpace(lines[len(lines)-1])
	if password != "" {
		reason = strings.ReplaceAll(reason, password, "[hidden]")
	}
	if reason == "" {
		reason = err.Error()
	}

	return &refusedError{reason}
}
