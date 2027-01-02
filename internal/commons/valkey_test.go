package commons_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"slices"
	"strings"
	"testing"
	"time"

	appsv1 "k8s.io/api/apps/v1"
	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/client-go/kubernetes/fake"
	clienttesting "k8s.io/client-go/testing"

	"github.com/luchavez-technologies/larakube-go-cli/internal/commons"
)

func chat() commons.ValkeyLogin {
	return commons.ValkeyLogin{Name: "chat_team", Namespace: "apps", Secret: "chat-redis-team", Pods: "app=chat"}
}

func TestAnAppGetsItsOwnValkeySpace(t *testing.T) {
	t.Parallel()
	client, inside := valkeyServer(tenantList(`{"web_blog":{"db":"web_blog","redis_index":0},"old":{"redis_index":null},"shop":{"redis_index":2}}`)), newValkey()
	first := ensureValkey(t, client, inside, 1)
	password := read(t, client, "apps", "chat-redis-team")["REDIS_PASSWORD"]

	again := ensureValkey(t, client, inside, 1)
	if first != again {
		t.Error("the second run gave the app something else")
	}
	given := read(t, client, "apps", "chat-redis-team")
	if len(password) != 32 || given["REDIS_PASSWORD"] != password || given["REDIS_USERNAME"] != "chat_team" ||
		given["REDIS_URL"] != "redis://chat_team:"+password+"@redis.larakube-plex.svc.cluster.local:6379/1" {
		t.Error("the app should keep its password, and have it in both forms")
	}
	if kept := read(t, client, "larakube-plex", "plex-redis-users"); kept["chat_team.password"] != password || kept["chat_team.db"] != "1" || kept["chat_team.selector"] != "app=chat" {
		t.Error("Valkey would not know the login after a restart")
	}
	if rules := inside.users["chat_team"]; rules.space != "1" || rules.admin {
		t.Error("the login should open one space and nothing of the administrator's")
	}
	for _, command := range inside.ran {
		if strings.Contains(strings.Join(command, " "), password) {
			t.Error("a password is in a command, where anyone on the server can see it")
		}
	}
	// The other app with a space has no login of its own.
	if !inside.open {
		t.Error("an app without a login was locked out")
	}
}

func TestTheOpenLoginClosesWhenNobodyNeedsIt(t *testing.T) {
	t.Parallel()
	made := time.Date(2027, 1, 1, 12, 0, 0, 0, time.UTC)
	login := secret("blog", "redis-login", nil)
	login.CreationTimestamp = metav1.NewTime(made)
	pod := func(started time.Time, secrets ...string) *corev1.Pod {
		return &corev1.Pod{
			ObjectMeta: metav1.ObjectMeta{Name: "web", Namespace: "blog", CreationTimestamp: metav1.NewTime(started)},
			Spec:       loading(secrets...), Status: corev1.PodStatus{Phase: corev1.PodRunning},
		}
	}
	job := &batchv1.CronJob{ObjectMeta: metav1.ObjectMeta{Name: "nightly", Namespace: "blog"}}
	job.Spec.JobTemplate.Spec.Template.Spec = loading("laravel-secrets")
	finished := pod(made.Add(-time.Hour), "laravel-secrets")
	finished.Status.Phase = corev1.PodSucceeded

	for name, test := range map[string]struct {
		objects []runtime.Object
		open    bool
	}{
		"its pods use their login":       {[]runtime.Object{login, pod(made.Add(time.Hour), "laravel-secrets", "redis-login")}, false},
		"a pod that isn't the app's own": {[]runtime.Object{login, pod(made.Add(-time.Hour), "vite")}, false},
		"a pod that is done":             {[]runtime.Object{login, finished}, false},
		"a pod from before the login":    {[]runtime.Object{login, pod(made.Add(-time.Hour), "laravel-secrets", "redis-login")}, true},
		"a pod that doesn't load it":     {[]runtime.Object{login, pod(made.Add(time.Hour), "laravel-secrets")}, true},
		"a scheduled job that doesn't":   {[]runtime.Object{login, job}, true},
		"the app never got one":          {nil, true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			client, inside := valkeyServer(append(slices.Clone(test.objects), tenantList(`{"blog_local":{"redis_index":0}}`))...), newValkey()
			users := read(t, client, "larakube-plex", "plex-redis-users")
			users["blog_local.password"], users["blog_local.namespace"] = "secret", "blog"
			if _, err := client.CoreV1().Secrets("larakube-plex").Update(t.Context(), secret("larakube-plex", "plex-redis-users", users), metav1.UpdateOptions{}); err != nil {
				t.Fatal(err)
			}
			ensureValkey(t, client, inside, 1)

			_, closed := read(t, client, "larakube-plex", "plex-redis-users")["_default"]
			if inside.open != test.open || closed == test.open {
				t.Errorf("open = %v and after a restart %v, want %v", inside.open, !closed, test.open)
			}
		})
	}
}

func TestValkeyIsNeverClosedForEveryone(t *testing.T) {
	t.Parallel()
	for name, prepare := range map[string]func(*fake.Clientset, *valkeyDouble){
		"there is no administrator": func(client *fake.Clientset, _ *valkeyDouble) {
			if err := client.Tracker().Delete(schema.GroupVersionResource{Version: "v1", Resource: "secrets"}, "larakube-plex", "plex-admin"); err != nil {
				panic(err)
			}
		},
		"the administrator can't be made": func(_ *fake.Clientset, inside *valkeyDouble) { inside.noAdmin = true },
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			client, inside := valkeyServer(), newValkey()
			prepare(client, inside)
			ensureValkey(t, client, inside, 0)
			if !inside.open {
				t.Error("nobody can manage Valkey any more")
			}
		})
	}
}

func TestTwoInstallsAtOnceGetDifferentSpaces(t *testing.T) {
	t.Parallel()
	client, inside := valkeyServer(tenantList(`{}`)), newValkey()
	lists := schema.GroupVersionResource{Version: "v1", Resource: "configmaps"}
	met := false
	client.PrependReactor("update", "configmaps", func(clienttesting.Action) (bool, runtime.Object, error) {
		if met {
			return false, nil, nil
		}
		// Another install writes first, and Kubernetes refuses what was made from the older list.
		met = true
		if err := client.Tracker().Update(lists, tenantList(`{"other":{"redis_index":0}}`), "larakube-plex"); err != nil {
			return true, nil, err
		}

		return true, nil, apierrors.NewConflict(lists.GroupResource(), "plex-registry", errors.New("it changed"))
	})
	ensureValkey(t, client, inside, 1)

	list, err := client.CoreV1().ConfigMaps("larakube-plex").Get(t.Context(), "plex-registry", metav1.GetOptions{})
	if err != nil {
		t.Fatal(err)
	}
	var got struct {
		Version int
		Tenants map[string]map[string]int
	}
	if err := json.Unmarshal([]byte(list.Data["registry.json"]), &got); err != nil {
		t.Fatal(err)
	}
	if got.Version != 7 || got.Tenants["other"]["redis_index"] != 0 || got.Tenants["chat_team"]["redis_index"] != 1 {
		t.Errorf("list = %s", list.Data["registry.json"])
	}
}

func TestWhyAnAppGetsNoValkey(t *testing.T) {
	t.Parallel()
	full := make([]string, 16)
	for i := range full {
		full[i] = fmt.Sprintf(`"app%d":{"redis_index":%d}`, i, i)
	}
	broken := tenantList(`{}`)
	broken.Data["registry.json"] = `{"tenants":`
	for name, test := range map[string]struct {
		client *fake.Clientset
		change func(*commons.ValkeyLogin, *valkeyDouble)
		want   string
	}{
		"a name that is a command": {valkeyServer(), func(l *commons.ValkeyLogin, _ *valkeyDouble) { l.Name = "a +@all" }, "can't be the name"},
		"no Valkey":                {server("postgres"), nil, "no shared Valkey"},
		"one from before":          {server("redis"), nil, "update it on the Plex Commons page"},
		"no space left":            {valkeyServer(tenantList("{" + strings.Join(full, ",") + "}")), nil, "all 16 spaces"},
		"a list nobody can read":   {valkeyServer(broken), nil, "note what the app has"},
		"Valkey refuses":           {valkeyServer(), func(_ *commons.ValkeyLogin, v *valkeyDouble) { v.refuse = true }, "make the Valkey login chat_team: Valkey answered: ERR in >[hidden]"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			login, inside := chat(), newValkey()
			if test.change != nil {
				test.change(&login, inside)
			}
			_, err := commons.Server{Client: test.client, Exec: inside.exec}.EnsureValkey(t.Context(), login)
			if err == nil || !strings.Contains(err.Error(), test.want) {
				t.Errorf("err = %v, want %q", err, test.want)
			}
			if !inside.open {
				t.Error("the open login was closed")
			}
		})
	}
}

func ensureValkey(t *testing.T, client *fake.Clientset, inside *valkeyDouble, want int) int {
	t.Helper()
	space, err := commons.Server{Client: client, Exec: inside.exec}.EnsureValkey(t.Context(), chat())
	if err != nil {
		t.Fatal(err)
	}
	if space != want {
		t.Errorf("space = %d, want %d", space, want)
	}

	return space
}

func tenantList(tenants string) *corev1.ConfigMap {
	return &corev1.ConfigMap{
		ObjectMeta: metav1.ObjectMeta{Name: "plex-registry", Namespace: "larakube-plex"},
		Data:       map[string]string{"registry.json": `{"version":7,"tenants":` + tenants + `}`},
	}
}

func valkeyServer(objects ...runtime.Object) *fake.Clientset {
	client := server("redis", append(objects,
		secret("larakube-plex", "plex-admin", map[string]string{"REDIS_ADMIN_PASSWORD": "administrator"}),
		secret("larakube-plex", "plex-redis-users", map[string]string{"_default": "off"}))...)
	deployments := schema.GroupVersionResource{Group: "apps", Version: "v1", Resource: "deployments"}
	found, err := client.Tracker().Get(deployments, "larakube-plex", "redis")
	deployment, ok := found.(*appsv1.Deployment)
	if err != nil || !ok {
		panic(err)
	}
	deployment.Spec.Template.Spec.Volumes = []corev1.Volume{{Name: "users", VolumeSource: corev1.VolumeSource{
		Secret: &corev1.SecretVolumeSource{SecretName: "plex-redis-users"},
	}}}
	if err := client.Tracker().Update(deployments, deployment, "larakube-plex"); err != nil {
		panic(err)
	}

	return client
}

func loading(secrets ...string) corev1.PodSpec {
	container := corev1.Container{Name: "main"}
	for _, name := range secrets {
		reference := corev1.LocalObjectReference{Name: name}
		container.EnvFrom = append(container.EnvFrom, corev1.EnvFromSource{SecretRef: &corev1.SecretEnvSource{LocalObjectReference: reference}})
	}

	return corev1.PodSpec{Containers: []corev1.Container{container}}
}

// valkeyDouble answers as Valkey does: one line for each command, as whoever is signed in by then.
type valkeyDouble struct {
	users           map[string]*valkeyRules
	open            bool
	noAdmin, refuse bool
	ran             [][]string
}

type valkeyRules struct {
	password, space string
	admin           bool
}

func newValkey() *valkeyDouble { return &valkeyDouble{users: map[string]*valkeyRules{}, open: true} }

func (v *valkeyDouble) exec(_ context.Context, _ *corev1.Pod, _ string, command []string, in io.Reader, out, _ io.Writer) error {
	raw, err := io.ReadAll(in)
	if err != nil {
		return err
	}
	v.ran = append(v.ran, command)
	var me *valkeyRules
	if v.open {
		me = &valkeyRules{admin: true}
	}
	space := "0"
	for line := range strings.Lines(string(raw)) {
		words := strings.Fields(line)
		reply := "OK"
		switch {
		case words[0] == "AUTH":
			if user := v.users[words[1]]; user != nil && user.password == words[2] {
				me = user
			} else {
				reply = "WRONGPASS invalid username-password pair or user is disabled."
			}
		case me == nil:
			reply = "NOAUTH Authentication required."
		case words[0] == "ACL" && (!me.admin || v.noAdmin && words[2] == "larakube" || v.refuse):
			reply = "ERR in " + words[5]
		case words[0] == "ACL" && words[2] == "default":
			v.open = words[3] == "on"
		case words[0] == "ACL":
			rules := &valkeyRules{admin: !slices.Contains(words, "-@admin")}
			for _, word := range words[3:] {
				if password, found := strings.CutPrefix(word, ">"); found {
					rules.password = password
				}
				if number, found := strings.CutPrefix(word, "db="); found {
					rules.space = number
				}
			}
			v.users[words[2]] = rules
		case words[0] == "SELECT":
			space = words[1]
		case words[0] == "SET" && me.space != "" && me.space != space:
			reply = "NOPERM no permissions to access database"
		}
		if _, err := fmt.Fprintln(out, reply); err != nil {
			return err
		}
	}

	return nil
}
