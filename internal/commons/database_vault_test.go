package commons_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	dynamicfake "k8s.io/client-go/dynamic/fake"
	"k8s.io/client-go/kubernetes/fake"
	"k8s.io/client-go/kubernetes/scheme"
	typedcorev1 "k8s.io/client-go/kubernetes/typed/core/v1"
	"k8s.io/client-go/rest"
	restfake "k8s.io/client-go/rest/fake"
	clienttesting "k8s.io/client-go/testing"
	"k8s.io/client-go/util/exec"

	"github.com/luchavez-technologies/larakube-go-cli/internal/commons"
)

func TestTheVaultSetsThePassword(t *testing.T) {
	t.Parallel()
	for name, test := range map[string]struct {
		prepare func(*world)
		local   bool
		// renewed is how often the vault had to be asked for another password.
		renewed int
		period  string
		want    string
	}{
		"the first app on a new vault":     {func(*world) {}, false, 0, "168h", ""},
		"on someone's own computer":        {func(*world) {}, true, 0, "8760h", ""},
		"after a restart locked the vault": {func(w *world) { w.sealed = true }, false, 0, "168h", ""},
		"again":                            {func(w *world) { w.again = true }, false, 0, "168h", ""},
		"the database was made anew": {func(w *world) {
			w.roles["tenant-web_blog"], w.inVault, w.inDatabase = map[string]string{"rotation_period": "168h"}, "old", "something else"
		}, false, 1, "168h", ""},
		"the key doesn't open it":       {func(w *world) { w.sealed, w.key = true, "another" }, false, 0, "", "its key does not open it"},
		"the vault refuses":             {func(w *world) { w.refuse = "database/static-roles/tenant-web_blog" }, false, 0, "", "code 403"},
		"the password never arrives":    {func(w *world) { w.stuck = true }, false, 0, "168h", "did not reach web-database-blog: no such path"},
		"the database can't be reached": {func(w *world) { w.lost = true }, false, 0, "168h", "try the app's password: connection lost"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			// Time is made up in here, so a minute passes at once.
			synctest.Test(t, func(t *testing.T) {
				w := newWorld()
				test.prepare(w)
				server := commons.Server{Client: w, Objects: w.objects(), Exec: w.exec, Local: test.local}
				login := blog("postgres")
				login.Extra = []string{"web_audit_blog"}
				err := server.EnsureDatabase(t.Context(), login)
				if w.again && err == nil {
					err = server.EnsureDatabase(t.Context(), login)
				}

				if test.want == "" && err != nil || test.want != "" && (err == nil || !strings.Contains(err.Error(), test.want)) {
					t.Fatalf("err = %v, want %q", err, test.want)
				}
				if w.renewed != test.renewed {
					t.Errorf("the vault was asked for another password %d times, want %d", w.renewed, test.renewed)
				}
				if got := w.roles["tenant-web_blog"]["rotation_period"]; got != test.period {
					t.Errorf("period = %q, want %q", got, test.period)
				}
				for _, sql := range w.sent {
					if strings.Contains(sql, "PASSWORD") {
						t.Errorf("only the vault may set the password, and this was sent: %s", sql)
					}
				}
				if test.want == "" {
					w.check(t)
				}
			})
		})
	}
}

func (w *world) check(t *testing.T) {
	t.Helper()
	given := read(t, w.Clientset, "apps", "web-database-blog")
	if given["DB_PASSWORD"] != w.inDatabase || given["DATABASE_URL"] != "postgresql://web_blog:"+w.inDatabase+"@postgres.larakube-plex.svc.cluster.local:5432/web_blog" {
		t.Error("the app doesn't have the password the database has")
	}
	if kept, err := w.Clientset.CoreV1().Secrets("larakube-plex").List(t.Context(), metav1.ListOptions{}); err != nil || len(kept.Items) > 0 {
		t.Error("a password the vault sets was also kept beside the database")
	}
	list, err := w.Clientset.CoreV1().ConfigMaps("larakube-plex").Get(t.Context(), "larakube-database-logins", metav1.GetOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if got := list.Data["postgres.web_blog"]; !strings.Contains(got, `"owner":"openbao"`) || !strings.Contains(got, `"static_role":"tenant-web_blog"`) {
		t.Errorf("record = %s", got)
	}
	if config := w.written["database/config/plex-postgres"]; config["password"] != "administrator" || config["username"] != "postgres" {
		t.Error("the vault has no login of its own on the database")
	}
	if w.written["auth/kubernetes/config"]["kubernetes_ca_cert"] != "certificate" || w.written["auth/kubernetes/role/eso-controller"] == nil {
		t.Error("External Secrets can't sign in to the vault")
	}
}

func TestAMySQLLoginIsLeftToTheVault(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		w := newWorld()
		w.Clientset = server("mysql", vaultObjects()...)
		if err := (commons.Server{Client: w, Objects: w.objects(), Exec: w.exec}).EnsureDatabase(t.Context(), blog("mysql")); err != nil {
			t.Fatal(err)
		}
		if sql := w.sent[0]; !strings.Contains(sql, "CREATE USER IF NOT EXISTS") || strings.Contains(sql, "ALTER USER") || strings.Contains(sql, "BY ''") {
			t.Errorf("a new login needs a password until the vault sets one, and an old one keeps its own: %s", sql)
		}
		if config := w.written["database/config/plex-mysql"]; config["plugin_name"] != "mysql-database-plugin" || config["username"] != "root" {
			t.Errorf("config = %v", config["plugin_name"])
		}
	})
}

func TestAVaultThatWasNeverSetUp(t *testing.T) {
	t.Parallel()
	err := ensure(t, server("postgres", vaultEntry()), &database{}, blog("postgres"))
	if err == nil || !strings.Contains(err.Error(), "has not been set up") {
		t.Errorf("err = %v", err)
	}
}

// world is a made-up server with a vault, a database and External Secrets, which act on one another.
type world struct {
	*fake.Clientset

	sealed, again, stuck, lost bool
	key, refuse                string
	roles, written             map[string]map[string]string
	inVault, inDatabase        string
	made, renewed              int
	sent                       []string
}

func vaultObjects() []runtime.Object {
	return []runtime.Object{
		vaultEntry(),
		secret("larakube-secrets", "openbao-credentials", map[string]string{"root-token": "root", "unseal-key": "key"}),
		&corev1.ConfigMap{ObjectMeta: metav1.ObjectMeta{Name: "kube-root-ca.crt", Namespace: "larakube-secrets"}, Data: map[string]string{"ca.crt": "certificate"}},
	}
}

func newWorld() *world {
	return &world{Clientset: server("postgres", vaultObjects()...), key: "key", roles: map[string]map[string]string{}, written: map[string]map[string]string{}}
}

func (w *world) CoreV1() typedcorev1.CoreV1Interface { return proxied{w.Clientset.CoreV1(), w} }

// proxied passes requests for the vault on, as the Kubernetes API does.
type proxied struct {
	typedcorev1.CoreV1Interface

	world *world
}

func (p proxied) RESTClient() rest.Interface {
	return &restfake.RESTClient{
		NegotiatedSerializer: scheme.Codecs.WithoutConversion(), GroupVersion: corev1.SchemeGroupVersion, VersionedAPIPath: "/api/v1",
		Client: restfake.CreateHTTPClient(p.world.vault),
	}
}

func (w *world) vault(request *http.Request) (*http.Response, error) {
	path, found := strings.CutPrefix(request.URL.Path, "/api/v1/namespaces/larakube-secrets/services/openbao:8200/proxy/v1/")
	if !found || request.Header.Get("X-Vault-Token") != "root" {
		return nil, errors.New("not a request for the vault")
	}
	said := map[string]string{}
	if request.Body != nil {
		raw, err := io.ReadAll(request.Body)
		if err != nil {
			return nil, err
		}
		if len(raw) > 0 && json.Unmarshal(raw, &said) != nil {
			return nil, errors.New("the vault can't read that")
		}
	}
	code, answer := w.answer(request.Method, path, said)
	raw, err := json.Marshal(answer)

	return &http.Response{StatusCode: code, Header: http.Header{"Content-Type": {"application/json"}}, Body: io.NopCloser(strings.NewReader(string(raw)))}, err
}

func (w *world) answer(method, path string, said map[string]string) (int, any) {
	role, isRole := strings.CutPrefix(path, "database/static-roles/")
	switch {
	case path == "sys/unseal":
		w.sealed = said["key"] != w.key

		return http.StatusOK, map[string]bool{"sealed": w.sealed}
	case path == "sys/seal-status":
		return http.StatusOK, map[string]bool{"sealed": w.sealed}
	case w.sealed:
		return http.StatusServiceUnavailable, nil
	case path == w.refuse:
		return http.StatusForbidden, map[string]string{"errors": "a secret"}
	case method == http.MethodGet && (path == "sys/mounts" || path == "sys/auth"):
		on := map[string]any{}
		for _, kind := range []string{"database", "kubernetes"} {
			if w.written[path+"/"+kind] != nil {
				on[kind+"/"] = map[string]any{}
			}
		}

		return http.StatusOK, map[string]any{"data": on}
	case strings.HasPrefix(path, "database/rotate-role/"):
		w.renewed++
		w.set()
	case method == http.MethodGet && (isRole && w.roles[role] == nil || !isRole && w.written[path] == nil):
		return http.StatusNotFound, nil
	case method != http.MethodGet && isRole:
		w.roles[role] = said
		w.set()
	case w.written[path] != nil && (path == "sys/mounts/database" || path == "sys/auth/kubernetes"):
		return http.StatusBadRequest, map[string]string{"errors": "path is already in use"}
	case method != http.MethodGet:
		w.written[path] = said
	}

	return http.StatusOK, map[string]any{}
}

// set gives the login a new password in both places, as the vault does.
func (w *world) set() {
	w.made++
	w.inVault = fmt.Sprintf("made-by-the-vault-%d", w.made)
	w.inDatabase = w.inVault
}

// objects copies the vault's password to the app a few seconds after a copy is made or marked, as External
// Secrets does. Until then a copy still says what came of the last time.
func (w *world) objects() *dynamicfake.FakeDynamicClient {
	copies := schema.GroupVersionResource{Group: "external-secrets.io", Version: "v1", Resource: "externalsecrets"}
	client := dynamicfake.NewSimpleDynamicClientWithCustomListKinds(runtime.NewScheme(), map[schema.GroupVersionResource]string{
		copies: "ExternalSecretList",
		{Group: "generators.external-secrets.io", Version: "v1alpha1", Resource: "vaultdynamicsecrets"}: "VaultDynamicSecretList",
	})
	client.PrependReactor("*", copies.Resource, func(action clienttesting.Action) (bool, runtime.Object, error) {
		change, writes := action.(clienttesting.UpdateAction)
		if !writes || !slices.Contains([]string{"create", "update"}, action.GetVerb()) {
			return false, nil, nil
		}
		object, _ := change.GetObject().(*unstructured.Unstructured)
		later := object.DeepCopy()
		time.AfterFunc(5*time.Second, func() {
			if err := errors.Join(w.copyPassword(later), client.Tracker().Update(copies, later, "apps")); err != nil {
				panic(err)
			}
		})

		return false, nil, nil
	})

	return client
}

func (w *world) copyPassword(object *unstructured.Unstructured) error {
	ready := map[string]any{"type": "Ready", "status": "True", "reason": "SecretSynced", "message": "secret synced"}
	if w.stuck {
		ready = map[string]any{"type": "Ready", "status": "False", "reason": "SecretSyncedError", "message": "no such path"}
	}
	object.Object["status"] = map[string]any{"refreshTime": time.Now().UTC().Format(time.RFC3339), "conditions": []any{ready}}
	values, _, err := unstructured.NestedStringMap(object.Object, "spec", "target", "template", "data")
	if err != nil || w.stuck {
		return err
	}
	secrets := w.Clientset.CoreV1().Secrets("apps")
	given, err := secrets.Get(context.Background(), "web-database-blog", metav1.GetOptions{})
	if err != nil {
		return err
	}
	given.Data = map[string][]byte{}
	for key, value := range values {
		given.Data[key] = []byte(strings.NewReplacer("{{ .username }}", "web_blog", "{{ .password }}", w.inVault).Replace(value))
	}
	_, err = secrets.Update(context.Background(), given, metav1.UpdateOptions{})

	return err
}

func (w *world) exec(_ context.Context, _ *corev1.Pod, _ string, command []string, in io.Reader, out, complaints io.Writer) error {
	raw, err := io.ReadAll(in)
	if err != nil {
		return err
	}
	switch {
	case command[0] == "printenv":
		_, err = io.WriteString(out, "administrator\n")
	case len(command) == 3:
		w.sent = append(w.sent, string(raw))
	case w.lost:
		err = errors.New("connection lost")
	case string(raw) != w.inDatabase+"\n":
		_, err = io.WriteString(complaints, "FATAL: password authentication failed\n")

		return errors.Join(err, exec.CodeExitError{Err: errors.New("exit code 2"), Code: 2})
	}

	return err
}
