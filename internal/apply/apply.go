// Package apply gives a server an app's objects, as "kubectl apply --server-side" does. The server then knows
// which fields are ours, so a field that a newer version leaves out is removed.
package apply

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"
	"time"

	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/apimachinery/pkg/util/sets"
	"k8s.io/client-go/dynamic"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/util/csaupgrade"

	"github.com/luchavez-technologies/larakube-go-cli/internal/record"
)

const (
	// The LaraKube CLI uses this name too, for the apps it applies this way.
	manager = "larakube"
	// What plain "kubectl apply" leaves on an object: its name as the owner of fields, and a copy of the file.
	plainApply  = "kubectl-client-side-apply"
	lastApplied = "kubectl.kubernetes.io/last-applied-configuration"

	pollEvery   = 2 * time.Second
	linesToShow = 100
)

// Server is where the objects go.
type Server struct {
	Client  kubernetes.Interface
	Objects dynamic.Interface
	// Kinds knows which address on the server belongs to which kind.
	Kinds meta.RESTMapper
}

// item is one object and the address it goes to.
type item struct {
	object *unstructured.Unstructured
	home   dynamic.ResourceInterface
	live   *unstructured.Unstructured
}

func (i item) name() string { return i.object.GetKind() + " " + i.object.GetName() }

// Apply makes or changes every object. The server checks all of them first, and when it refuses one, the app
// stays exactly as it was. Jobs named in again run once more, which needs them removed first.
func (s Server) Apply(ctx context.Context, objects []map[string]any, namespace string, again ...string) error {
	var items []item
	var refused []error
	for _, object := range objects {
		one, err := s.prepare(ctx, object, namespace)
		if err != nil {
			refused = append(refused, err)

			continue
		}
		items = append(items, one)
	}
	if len(refused) > 0 {
		return fmt.Errorf("nothing was changed: %w", errors.Join(refused...))
	}

	repeat := sets.New(again...)
	for _, one := range items {
		if err := one.check(ctx, repeat); err != nil {
			refused = append(refused, fmt.Errorf("the server refuses %s: %w", one.name(), err))
		}
	}
	if len(refused) > 0 {
		return fmt.Errorf("nothing was changed: %w", errors.Join(refused...))
	}

	for _, one := range items {
		if one.repeats(repeat) {
			if err := one.remove(ctx); err != nil {
				return fmt.Errorf("remove the finished %s: %w", one.name(), err)
			}
		}
		if err := one.send(ctx, one.object, false); err != nil {
			return fmt.Errorf("apply %s: %w", one.name(), err)
		}
	}

	return nil
}

func (s Server) prepare(ctx context.Context, object map[string]any, namespace string) (item, error) {
	// The server's own types hold no plain int, which an object made here may.
	raw, err := json.Marshal(object)
	if err != nil {
		return item{}, err
	}
	one := item{object: &unstructured.Unstructured{}}
	if err := one.object.UnmarshalJSON(raw); err != nil {
		return item{}, err
	}
	kind := one.object.GroupVersionKind()
	address, err := s.Kinds.RESTMapping(kind.GroupKind(), kind.Version)
	if err != nil {
		return item{}, fmt.Errorf("find what %s is on this server: %w", one.name(), err)
	}
	one.home = s.Objects.Resource(address.Resource)
	if address.Scope.Name() == meta.RESTScopeNameNamespace {
		if one.object.GetNamespace() == "" {
			one.object.SetNamespace(namespace)
		}
		one.home = s.Objects.Resource(address.Resource).Namespace(one.object.GetNamespace())
	}

	one.live, err = one.home.Get(ctx, one.object.GetName(), metav1.GetOptions{})
	if apierrors.IsNotFound(err) {
		one.live = nil

		return one, nil
	}
	if err != nil {
		return item{}, fmt.Errorf("read %s: %w", one.name(), err)
	}

	return one, one.takeOver(ctx, string(raw))
}

// takeOver makes the fields ours that "kubectl apply" set before. Only the server's notes on who set what change,
// so nothing restarts. Without this, a field that is no longer wanted would stay forever.
func (i item) takeOver(ctx context.Context, file string) error {
	if _, kept := i.live.GetAnnotations()[lastApplied]; kept {
		// A later "kubectl apply" compares with this copy, so it has to be true.
		annotations := i.object.GetAnnotations()
		if annotations == nil {
			annotations = map[string]string{}
		}
		annotations[lastApplied] = file + "\n"
		i.object.SetAnnotations(annotations)
	}
	patch, err := csaupgrade.UpgradeManagedFieldsPatch(i.live, sets.New(plainApply), manager)
	if err != nil || patch == nil {
		return err
	}
	if _, err := i.home.Patch(ctx, i.object.GetName(), types.JSONPatchType, patch, metav1.PatchOptions{FieldManager: manager}); err != nil {
		return fmt.Errorf("take over %s: %w", i.name(), err)
	}

	return nil
}

func (i item) repeats(again sets.Set[string]) bool {
	return i.live != nil && i.object.GetKind() == "Job" && again.Has(i.object.GetName())
}

func (i item) check(ctx context.Context, again sets.Set[string]) error {
	if !i.repeats(again) {
		return i.send(ctx, i.object, true)
	}
	// A job can't be changed while the last one is there, so this one is checked under another name.
	other := i.object.DeepCopy()
	other.SetName("larakube-check")

	return i.send(ctx, other, true)
}

func (i item) send(ctx context.Context, object *unstructured.Unstructured, tryOnly bool) error {
	raw, err := object.MarshalJSON()
	if err != nil {
		return err
	}
	force := true
	options := metav1.PatchOptions{FieldManager: manager, Force: &force}
	if tryOnly {
		options.DryRun = []string{metav1.DryRunAll}
	}
	_, err = i.home.Patch(ctx, object.GetName(), types.ApplyPatchType, raw, options)

	return err
}

// remove waits until the object is gone, so another with its name can take its place.
func (i item) remove(ctx context.Context) error {
	withCopies := metav1.DeletePropagationForeground
	if err := i.home.Delete(ctx, i.object.GetName(), metav1.DeleteOptions{PropagationPolicy: &withCopies}); err != nil && !apierrors.IsNotFound(err) {
		return err
	}
	for range 60 {
		if _, err := i.home.Get(ctx, i.object.GetName(), metav1.GetOptions{}); apierrors.IsNotFound(err) {
			return nil
		}
		if err := pause(ctx); err != nil {
			return err
		}
	}

	return errors.New("it is still there after two minutes")
}

// Remove deletes what an update left behind. What is gone already, or of a kind the server doesn't know, is fine.
func (s Server) Remove(ctx context.Context, refs []record.Ref) error {
	var failed []error
	for _, ref := range refs {
		address, err := s.Kinds.RESTMapping(kindOf(ref.Kind))
		if meta.IsNoMatchError(err) {
			continue
		}
		if err == nil {
			// Without this the server can leave its copies running.
			withCopies := metav1.DeletePropagationBackground
			err = s.Objects.Resource(address.Resource).Namespace(ref.Namespace).Delete(ctx, ref.Name, metav1.DeleteOptions{PropagationPolicy: &withCopies})
		}
		if err != nil && !apierrors.IsNotFound(err) {
			failed = append(failed, fmt.Errorf("remove %s %s: %w", ref.Kind, ref.Name, err))
		}
	}

	return errors.Join(failed...)
}

// kindOf adds the group and version a kind belongs to, which the record leaves out.
func kindOf(kind string) (schema.GroupKind, string) {
	groups := map[string]string{"Deployment": "apps", "StatefulSet": "apps", "Ingress": "networking.k8s.io", "Job": "batch", "Middleware": "traefik.io"}
	version := "v1"
	if kind == "Middleware" {
		version = "v1alpha1"
	}

	return schema.GroupKind{Group: groups[kind], Kind: kind}, version
}

// WaitForJob returns once a job has finished. When it fails or takes too long, the error has its last lines.
func (s Server) WaitForJob(ctx context.Context, namespace, name string, timeout time.Duration) error {
	deadline := time.Now().Add(timeout)
	for {
		job, err := s.Client.BatchV1().Jobs(namespace).Get(ctx, name, metav1.GetOptions{})
		switch {
		case apierrors.IsNotFound(err):
			return err
		case err != nil:
			// A small server can be too busy to answer while an app starts. The deadline still holds.
		case job.Status.Succeeded > 0:
			return nil
		case job.Status.Failed > 0:
			return s.withLines(ctx, job, "it failed")
		}
		if time.Now().After(deadline) {
			return s.withLines(ctx, job, fmt.Sprintf("it was not done after %s", timeout))
		}
		if err := pause(ctx); err != nil {
			return err
		}
	}
}

func (s Server) withLines(ctx context.Context, job *batchv1.Job, what string) error {
	pods, err := s.Client.CoreV1().Pods(job.Namespace).List(ctx, metav1.ListOptions{LabelSelector: batchv1.JobNameLabel + "=" + job.Name})
	if err != nil || len(pods.Items) == 0 {
		return errors.New(what)
	}
	lines := int64(linesToShow)
	stream, err := s.Client.CoreV1().Pods(job.Namespace).GetLogs(pods.Items[0].Name, &corev1.PodLogOptions{TailLines: &lines}).Stream(ctx)
	if err != nil {
		return errors.New(what)
	}
	defer func() { _ = stream.Close() }()
	text, err := io.ReadAll(stream)
	if said := strings.TrimSpace(string(text)); err == nil && said != "" {
		what += ": " + said
	}

	return errors.New(what)
}

func pause(ctx context.Context) error {
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-time.After(pollEvery):
		return nil
	}
}
