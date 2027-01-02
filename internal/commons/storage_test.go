package commons_test

import (
	"context"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/url"
	"slices"
	"strings"
	"testing"
	"testing/synctest"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/client-go/kubernetes/fake"
	clienttesting "k8s.io/client-go/testing"
	"k8s.io/client-go/util/exec"

	"github.com/luchavez-technologies/larakube-go-cli/internal/commons"
)

func files(buckets ...commons.Bucket) commons.StorageLogin {
	return commons.StorageLogin{Engine: "seaweedfs", Namespace: "apps", Secret: "web-storage-blog", Buckets: buckets}
}

func TestAnAppGetsItsOwnStorage(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		w := newStorage(t, secret("larakube-plex", "plex-s3-keys", map[string]string{"other.access": "a", "other.secret": "b"}), publicList("shop"))
		login := files(commons.Bucket{Name: "web-files-blog"}, commons.Bucket{Name: "web-avatars-blog", Public: true})
		for range 2 {
			if err := w.ensure(t, login); err != nil {
				t.Fatal(err)
			}
		}

		if w.restarts != 1 {
			t.Errorf("the storage restarted %d times, want once: each takes every app's files away", w.restarts)
		}
		kept, given := read(t, w.Clientset, "larakube-plex", "plex-s3-keys"), read(t, w.Clientset, "apps", "web-storage-blog")
		if kept["web-files-blog.buckets"] != "web-avatars-blog" || kept["other.access"] != "a" {
			t.Error("the storage would not know the second bucket, or has lost another app's key")
		}
		if given["AWS_ACCESS_KEY_ID"] != kept["web-files-blog.access"] || given["AWS_SECRET_ACCESS_KEY"] != kept["web-files-blog.secret"] || len(given["AWS_SECRET_ACCESS_KEY"]) != 64 {
			t.Error("the app doesn't have the key that is kept")
		}
		if got := w.public(t); got != "shop\nweb-avatars-blog" {
			t.Errorf("public buckets = %q", got)
		}
		for _, command := range w.ran {
			if strings.Contains(strings.Join(command, " "), given["AWS_SECRET_ACCESS_KEY"]) {
				t.Error("the key is in a command, where anyone on the server can see it")
			}
		}
	})
}

func TestANewPublicBucketNeedsARestartToo(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		w := newStorage(t)
		for _, public := range []bool{false, true, true} {
			if err := w.ensure(t, files(commons.Bucket{Name: "web-files-blog", Public: public})); err != nil {
				t.Fatal(err)
			}
		}
		if w.restarts != 2 || w.public(t) != "web-files-blog" {
			t.Errorf("restarts = %d and public = %q, want one for the key and one for the bucket", w.restarts, w.public(t))
		}
	})
}

func TestWhyAnAppGetsNoStorage(t *testing.T) {
	t.Parallel()
	one := commons.Bucket{Name: "web-files-blog"}
	for name, test := range map[string]struct {
		login   commons.StorageLogin
		prepare func(*storage)
		want    string
		tried   bool
	}{
		"a name that is a command":     {files(commons.Bucket{Name: "a; rm -rf /"}), nil, "can't be the name of a bucket", false},
		"no bucket":                    {files(), nil, "names no bucket", false},
		"a storage nobody knows":       {commons.StorageLogin{Engine: "disk", Buckets: []commons.Bucket{one}}, nil, "disk", false},
		"public on Garage":             {commons.StorageLogin{Engine: "garage", Buckets: []commons.Bucket{{Name: "web-files-blog", Public: true}}}, nil, "needs SeaweedFS", false},
		"from before apps had keys":    {files(one), func(w *storage) { w.change(t, func(s *corev1.PodSpec) { s.Volumes = s.Volumes[1:] }) }, "too old", false},
		"from before public buckets":   {files(commons.Bucket{Name: "web-files-blog", Public: true}), func(w *storage) { w.change(t, func(s *corev1.PodSpec) { s.Volumes = s.Volumes[:1] }) }, "too old", false},
		"from before several buckets":  {files(one, commons.Bucket{Name: "web-more-blog"}), func(w *storage) { w.change(t, func(s *corev1.PodSpec) { s.InitContainers = nil }) }, "too old", false},
		"the key never works":          {files(one), func(w *storage) { w.deaf = true }, "the app's key doesn't open web-files-blog: 403", true},
		"the storage can't be reached": {files(one), func(w *storage) { w.lost = true }, "connection lost", false},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				w := newStorage(t)
				if test.prepare != nil {
					test.prepare(w)
				}
				err := w.ensure(t, test.login)
				if err == nil || !strings.Contains(err.Error(), test.want) {
					t.Errorf("err = %v, want %q", err, test.want)
				}
				if got := w.restarts > 0; got != test.tried {
					t.Errorf("restarted = %v, want %v", got, test.tried)
				}
			})
		})
	}
}

func TestGarageIsToldAboutTheKey(t *testing.T) {
	t.Parallel()
	var said []string
	knows := map[string]bool{}
	client := server("garage")
	shared := commons.Server{Client: client, Exec: func(_ context.Context, _ *corev1.Pod, _ string, command []string, _ io.Reader, _, _ io.Writer) error {
		words := strings.Join(command[1:3], " ")
		said = append(said, words)
		if words == "bucket info" && !knows["bucket create"] || words == "key info" && !knows["key import"] {
			return exec.CodeExitError{Err: errors.New("exit code 1"), Code: 1}
		}
		knows[words] = true

		return nil
	}}
	login := files(commons.Bucket{Name: "web-files-blog"})
	login.Engine = "garage"
	for range 2 {
		if err := shared.EnsureStorage(t.Context(), login); err != nil {
			t.Fatal(err)
		}
	}
	want := "bucket info,bucket create,bucket allow,key info,key import,bucket allow,bucket info,bucket allow,key info,bucket allow"
	if got := strings.Join(said, ","); got != want {
		t.Errorf("said %s\nwant %s", got, want)
	}
}

// storage is a made-up SeaweedFS: it knows only the keys that were there when it last started.
type storage struct {
	*fake.Clientset

	made, known map[string]string
	restarts    int
	deaf, lost  bool
	ran         [][]string
}

func deployments() schema.GroupVersionResource {
	return schema.GroupVersionResource{Group: "apps", Version: "v1", Resource: "deployments"}
}

func publicList(names string) *corev1.ConfigMap {
	return &corev1.ConfigMap{ObjectMeta: metav1.ObjectMeta{Name: "plex-public-buckets", Namespace: "larakube-plex"}, Data: map[string]string{"buckets": names}}
}

func newStorage(t *testing.T, objects ...runtime.Object) *storage {
	t.Helper()
	w := &storage{Clientset: server("seaweedfs", objects...), made: map[string]string{}, known: map[string]string{}}
	one := int32(1)
	w.change(t, func(spec *corev1.PodSpec) {
		spec.Volumes = []corev1.Volume{
			{Name: "keys", VolumeSource: corev1.VolumeSource{Secret: &corev1.SecretVolumeSource{SecretName: "plex-s3-keys"}}},
			{Name: "public", VolumeSource: corev1.VolumeSource{ConfigMap: &corev1.ConfigMapVolumeSource{LocalObjectReference: corev1.LocalObjectReference{Name: "plex-public-buckets"}}}},
		}
		spec.InitContainers = []corev1.Container{{Args: []string{"cat /keys/a.buckets"}}}
	})
	w.PrependReactor("get", "deployments", func(clienttesting.Action) (bool, runtime.Object, error) {
		found, err := w.Tracker().Get(deployments(), "larakube-plex", "seaweedfs")
		deployment, ok := found.(*appsv1.Deployment)
		if err != nil || !ok {
			return true, nil, errors.Join(err, errors.New("no storage"))
		}
		deployment = deployment.DeepCopy()
		deployment.Spec.Replicas = &one
		deployment.Status = appsv1.DeploymentStatus{Replicas: 1, UpdatedReplicas: 1, AvailableReplicas: 1}

		return true, deployment, nil
	})
	w.PrependReactor("patch", "deployments", func(clienttesting.Action) (bool, runtime.Object, error) {
		w.restarts++
		// The client waits for this answer, so what is stored is read from behind it.
		found, err := w.Tracker().Get(schema.GroupVersionResource{Version: "v1", Resource: "secrets"}, "larakube-plex", "plex-s3-keys")
		keys, ok := found.(*corev1.Secret)
		if err != nil || !ok {
			return true, nil, errors.Join(err, errors.New("no keys"))
		}
		kept := map[string]string{}
		for name, value := range keys.Data {
			kept[name] = string(value)
		}
		for name, id := range kept {
			bucket, found := strings.CutSuffix(name, ".access")
			if !found || w.deaf {
				continue
			}
			for _, each := range append(strings.Fields(kept[bucket+".buckets"]), bucket) {
				w.known[id+"/"+each] = kept[bucket+".secret"]
			}
		}

		return false, nil, nil
	})

	return w
}

func (w *storage) change(t *testing.T, change func(*corev1.PodSpec)) {
	t.Helper()
	found, err := w.Tracker().Get(deployments(), "larakube-plex", "seaweedfs")
	deployment, ok := found.(*appsv1.Deployment)
	if err != nil || !ok {
		t.Fatal("no storage", err)
	}
	change(&deployment.Spec.Template.Spec)
	if err := w.Tracker().Update(deployments(), deployment, "larakube-plex"); err != nil {
		t.Fatal(err)
	}
}

func (w *storage) ensure(t *testing.T, login commons.StorageLogin) error {
	t.Helper()

	return commons.Server{Client: w, Exec: w.exec}.EnsureStorage(t.Context(), login)
}

func (w *storage) public(t *testing.T) string {
	t.Helper()
	list, err := w.Clientset.CoreV1().ConfigMaps("larakube-plex").Get(t.Context(), "plex-public-buckets", metav1.GetOptions{})
	if err != nil {
		t.Fatal(err)
	}

	return list.Data["buckets"]
}

func (w *storage) exec(_ context.Context, _ *corev1.Pod, _ string, command []string, in io.Reader, out, complaints io.Writer) error {
	w.ran = append(w.ran, command)
	raw, err := io.ReadAll(in)
	if err != nil {
		return err
	}
	no := exec.CodeExitError{Err: errors.New("exit code 1"), Code: 1}
	said := strings.TrimSpace(string(raw))
	if bucket, found := strings.CutPrefix(said, "s3.bucket.create -name "); found {
		if w.made[bucket] != "" {
			_, err = fmt.Fprintln(out, "error: bucket already exists")

			return errors.Join(err, no)
		}
		w.made[bucket] = "yes"

		return nil
	}
	if w.lost {
		return errors.New("connection lost")
	}
	address, err := url.Parse(said)
	if err != nil {
		return err
	}
	bucket := address.Path[1:]
	id, _, _ := strings.Cut(address.Query().Get("X-Amz-Credential"), "/")
	if w.made[bucket] == "" || w.known[id+"/"+bucket] == "" {
		_, err = fmt.Fprintln(complaints, "403 Forbidden")

		return errors.Join(err, no)
	}

	return nil
}

func sortedKeys(values map[string]any) string {
	return strings.Join(slices.Sorted(maps.Keys(values)), ",")
}
