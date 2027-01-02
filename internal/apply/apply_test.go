package apply_test

import (
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
	dynamicfake "k8s.io/client-go/dynamic/fake"
	"k8s.io/client-go/kubernetes/fake"
	"k8s.io/client-go/kubernetes/scheme"
	clienttesting "k8s.io/client-go/testing"

	"github.com/luchavez-technologies/larakube-go-cli/internal/apply"
	"github.com/luchavez-technologies/larakube-go-cli/internal/record"
)

const copyOfFile = "kubectl.kubernetes.io/last-applied-configuration"

// server is a made-up one that writes down what it is asked, and refuses the objects named in refuses.
type server struct {
	apply.Server

	asked   []string
	sent    map[string]map[string]any
	refuses []string
}

func newServer(objects ...runtime.Object) *server {
	kinds := meta.NewDefaultRESTMapper(nil)
	for _, kind := range []schema.GroupVersionKind{
		{Version: "v1", Kind: "ConfigMap"}, {Version: "v1", Kind: "Service"}, {Group: "batch", Version: "v1", Kind: "Job"}, {Group: "apps", Version: "v1", Kind: "Deployment"},
	} {
		kinds.Add(kind, meta.RESTScopeNamespace)
	}
	kinds.Add(schema.GroupVersionKind{Group: "rbac.authorization.k8s.io", Version: "v1", Kind: "ClusterRole"}, meta.RESTScopeRoot)

	client := dynamicfake.NewSimpleDynamicClient(scheme.Scheme, objects...)
	s := &server{Server: apply.Server{Client: fake.NewClientset(), Objects: client, Kinds: kinds}, sent: map[string]map[string]any{}}
	client.PrependReactor("patch", "*", func(action clienttesting.Action) (bool, runtime.Object, error) {
		patch, ok := action.(clienttesting.PatchActionImpl)
		if !ok {
			return true, nil, errors.New("not a patch")
		}
		word := "apply "
		if patch.PatchType == types.JSONPatchType {
			word = "take over "
		} else if len(patch.PatchOptions.DryRun) > 0 {
			word = "try "
		}
		s.asked = append(s.asked, word+patch.Namespace+"/"+patch.Name)
		if slices.Contains(s.refuses, patch.Name) {
			return true, nil, errors.New("it is broken")
		}
		if word == "apply " {
			var object map[string]any
			if err := json.Unmarshal(patch.Patch, &object); err != nil {
				return true, nil, err
			}
			s.sent[patch.Name] = object
		}

		return true, &unstructured.Unstructured{}, nil
	})
	client.PrependReactor("delete", "*", func(action clienttesting.Action) (bool, runtime.Object, error) {
		if gone, ok := action.(clienttesting.DeleteAction); ok {
			s.asked = append(s.asked, "delete "+gone.GetNamespace()+"/"+gone.GetName())
		}

		return false, nil, nil
	})

	return s
}

func object(version, kind, name string) map[string]any {
	return map[string]any{"apiVersion": version, "kind": kind, "metadata": map[string]any{"name": name}}
}

func (s *server) expect(t *testing.T, want ...string) {
	t.Helper()
	if !slices.Equal(s.asked, want) {
		t.Errorf("asked %q\nwant  %q", s.asked, want)
	}
}

func TestEverythingIsCheckedBeforeAnythingChanges(t *testing.T) {
	t.Parallel()
	objects := []map[string]any{object("v1", "ConfigMap", "a"), object("v1", "Service", "b"), object("rbac.authorization.k8s.io/v1", "ClusterRole", "c")}

	s := newServer()
	if err := s.Apply(t.Context(), objects, "apps"); err != nil {
		t.Fatal(err)
	}
	s.expect(t, "try apps/a", "try apps/b", "try /c", "apply apps/a", "apply apps/b", "apply /c")

	s = newServer()
	s.refuses = []string{"a", "b"}
	err := s.Apply(t.Context(), objects, "apps")
	if err == nil || !strings.Contains(err.Error(), "nothing was changed") || !strings.Contains(err.Error(), "ConfigMap a") || !strings.Contains(err.Error(), "Service b") {
		t.Errorf("err = %v, want both names", err)
	}
	s.expect(t, "try apps/a", "try apps/b", "try /c")
}

func TestAKindTheServerDoesNotHave(t *testing.T) {
	t.Parallel()
	s := newServer()
	err := s.Apply(t.Context(), []map[string]any{object("v1", "ConfigMap", "a"), object("traefik.io/v1alpha1", "Middleware", "door")}, "apps")
	if err == nil || !strings.Contains(err.Error(), "Middleware door") {
		t.Errorf("err = %v", err)
	}
	s.expect(t)
}

func TestTakesOverFromKubectlApply(t *testing.T) {
	t.Parallel()
	before := &corev1.ConfigMap{ObjectMeta: metav1.ObjectMeta{
		Name: "a", Namespace: "apps", Annotations: map[string]string{copyOfFile: "old"},
		ManagedFields: []metav1.ManagedFieldsEntry{{
			Manager: "kubectl-client-side-apply", Operation: metav1.ManagedFieldsOperationUpdate, APIVersion: "v1", FieldsType: "FieldsV1", FieldsV1: metav1.NewFieldsV1(`{"f:data":{"f:x":{}}}`),
		}},
	}}
	s := newServer(before)
	if err := s.Apply(t.Context(), []map[string]any{object("v1", "ConfigMap", "a"), object("v1", "ConfigMap", "new")}, "apps"); err != nil {
		t.Fatal(err)
	}
	s.expect(t, "take over apps/a", "try apps/a", "try apps/new", "apply apps/a", "apply apps/new")

	kept := (&unstructured.Unstructured{Object: s.sent["a"]}).GetAnnotations()[copyOfFile]
	if !strings.Contains(kept, `"name":"a"`) || strings.Contains(kept, copyOfFile) {
		t.Errorf("the copy kubectl compares with = %q", kept)
	}
	if (&unstructured.Unstructured{Object: s.sent["new"]}).GetAnnotations() != nil {
		t.Error("a new object got a copy it doesn't need")
	}
}

func TestOnlyTheSetupRunsAgain(t *testing.T) {
	t.Parallel()
	job := func(name string) *batchv1.Job {
		return &batchv1.Job{ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: "apps"}}
	}
	objects := []map[string]any{object("batch/v1", "Job", "setup"), object("batch/v1", "Job", "migrate")}

	s := newServer(job("setup"), job("migrate"))
	if err := s.Apply(t.Context(), objects, "apps", "setup"); err != nil {
		t.Fatal(err)
	}
	s.expect(t, "try apps/larakube-check", "try apps/migrate", "delete apps/setup", "apply apps/setup", "apply apps/migrate")

	s = newServer(job("setup"), job("migrate"))
	s.refuses = []string{"migrate"}
	if s.Apply(t.Context(), objects, "apps", "setup") == nil {
		t.Error("a broken job was accepted")
	}
	s.expect(t, "try apps/larakube-check", "try apps/migrate")
}

func TestRemove(t *testing.T) {
	t.Parallel()
	s := newServer(&corev1.ConfigMap{ObjectMeta: metav1.ObjectMeta{Name: "a", Namespace: "apps"}})
	err := s.Remove(t.Context(), []record.Ref{
		{Kind: "Middleware", Name: "door", Namespace: "apps"}, {Kind: "Deployment", Name: "gone", Namespace: "apps"}, {Kind: "ConfigMap", Name: "a", Namespace: "apps"},
	})
	if err != nil {
		t.Errorf("err = %v, want none for what is gone or unknown", err)
	}
	s.expect(t, "delete apps/gone", "delete apps/a")
}

func TestWaitForJob(t *testing.T) {
	t.Parallel()
	for name, test := range map[string]struct {
		status batchv1.JobStatus
		pods   int
		want   string
	}{
		"done":               {batchv1.JobStatus{Succeeded: 1}, 1, ""},
		"failed":             {batchv1.JobStatus{Failed: 1}, 1, "it failed: fake logs"},
		"failed with no pod": {batchv1.JobStatus{Failed: 1}, 0, "it failed"},
		"still busy":         {batchv1.JobStatus{Active: 1}, 1, "it was not done after 1m0s: fake logs"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				objects := []runtime.Object{&batchv1.Job{ObjectMeta: metav1.ObjectMeta{Name: "setup", Namespace: "apps"}, Status: test.status}}
				if test.pods > 0 {
					objects = append(objects, &corev1.Pod{ObjectMeta: metav1.ObjectMeta{Name: "setup-1", Namespace: "apps", Labels: map[string]string{"batch.kubernetes.io/job-name": "setup"}}})
				}
				err := apply.Server{Client: fake.NewClientset(objects...)}.WaitForJob(t.Context(), "apps", "setup", time.Minute)
				if got := errorText(err); got != test.want {
					t.Errorf("err = %q, want %q", got, test.want)
				}
			})
		})
	}
}

func errorText(err error) string {
	if err == nil {
		return ""
	}

	return err.Error()
}
