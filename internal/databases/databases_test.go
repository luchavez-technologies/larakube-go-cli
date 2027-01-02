package databases_test

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/client-go/kubernetes/fake"

	"github.com/luchavez-technologies/larakube-go-cli/internal/databases"
)

const password = "0123456789abcdef0123456789abcdef"

func blog(engine string) databases.Login {
	return databases.Login{Engine: engine, Name: "web_blog", Namespace: "apps", Secret: "web-database-blog", PasswordKey: "DB_PASSWORD", WithURL: true}
}

func TestSendsWhatTheLaraKubeCLISends(t *testing.T) {
	t.Parallel()
	raw, err := os.ReadFile(filepath.Join("testdata", "answers.json"))
	if err != nil {
		t.Fatal(err)
	}
	var answers []struct{ Engine, SQL, Address, Extra, Admin string }
	if err := json.Unmarshal(raw, &answers); err != nil {
		t.Fatal(err)
	}
	for _, want := range answers {
		t.Run(want.Engine, func(t *testing.T) {
			t.Parallel()
			client := server(want.Engine, secret("larakube-plex", "login-"+want.Engine+"-web-blog", map[string]string{"password": password}))
			login, inside := blog(want.Engine), &database{}
			if want.Extra != "" {
				login.Extra = []string{"web_audit_blog"}
			}
			if err := databases.Ensure(t.Context(), client, inside.exec, login); err != nil {
				t.Fatal(err)
			}
			if inside.sent[0] != want.SQL {
				t.Errorf("sql =\n%s\nwant\n%s", inside.sent[0], want.SQL)
			}
			if want.Extra != "" && inside.sent[1] != want.Extra {
				t.Errorf("sql for the second database =\n%s\nwant\n%s", inside.sent[1], want.Extra)
			}
			if got := inside.ran[0][2]; got != want.Admin {
				t.Errorf("program = %s, want %s", got, want.Admin)
			}
			if got := read(t, client, "apps", "web-database-blog")["DATABASE_URL"]; got != want.Address {
				t.Errorf("address = %s, want %s", got, want.Address)
			}
		})
	}
}

func TestANewLoginIsKeptGivenAndTried(t *testing.T) {
	t.Parallel()
	client, inside := server("postgres", secret("apps", "web-database-blog", map[string]string{"OTHER": "stays"})), &database{}

	for range 2 {
		if err := databases.Ensure(t.Context(), client, inside.exec, blog("postgres")); err != nil {
			t.Fatal(err)
		}
	}

	kept := read(t, client, "larakube-plex", "login-postgres-web-blog")["password"]
	given := read(t, client, "apps", "web-database-blog")
	if len(kept) != 32 || given["DB_PASSWORD"] != kept || given["OTHER"] != "stays" {
		t.Error("the app should have the password that is kept, and everything it had before")
	}
	if len(inside.sent) != 4 || inside.sent[0] != inside.sent[2] {
		t.Error("the second run should send the same as the first")
	}
	if inside.sent[1] != kept+"\n" || !slices.Equal(inside.ran[1][3:], []string{"sh", "web_blog", "web_blog"}) {
		t.Error("the login should be tried with the password the app was given")
	}
	for _, command := range inside.ran {
		if strings.Contains(strings.Join(command, " "), kept) {
			t.Error("a password is in a command, where anyone on the server can see it")
		}
	}

	list, err := client.CoreV1().ConfigMaps("larakube-plex").Get(t.Context(), "larakube-database-logins", metav1.GetOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if got := list.Data["postgres.web_blog"]; !strings.Contains(got, `"owner":"cluster"`) || strings.Contains(got, kept) {
		t.Errorf("record = %s", got)
	}
}

func TestALoginTheVaultOwnsIsLeftAlone(t *testing.T) {
	t.Parallel()
	registry := secret("larakube-shared", "larakube-tools-registry", map[string]string{"registry.json": `[{"tool":"openbao","namespace":"larakube-secrets"}]`})
	list := func(value string) *corev1.ConfigMap {
		return &corev1.ConfigMap{
			ObjectMeta: metav1.ObjectMeta{Name: "larakube-database-logins", Namespace: "larakube-plex"}, Data: map[string]string{"postgres.web_blog": value},
		}
	}
	for name, test := range map[string]struct {
		objects []runtime.Object
		want    error
	}{
		"a new login on a server with a vault":    {[]runtime.Object{registry}, databases.ErrVaultSetsPasswords},
		"one the vault took over":                 {[]runtime.Object{list(`{"owner":"openbao"}`)}, databases.ErrVaultSetsPasswords},
		"one that says something this can't read": {[]runtime.Object{list(`{"owner":"someone"}`)}, databases.ErrVaultSetsPasswords},
		"one from before the vault was there":     {[]runtime.Object{registry, list(`{"owner":"cluster"}`)}, nil},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			client, inside := server("postgres", test.objects...), &database{}
			if err := databases.Ensure(t.Context(), client, inside.exec, blog("postgres")); !errors.Is(err, test.want) {
				t.Fatalf("err = %v, want %v", err, test.want)
			}
			if test.want != nil && len(inside.sent) > 0 {
				t.Error("something was sent to the database")
			}
		})
	}
}

func TestLongNamesNeverShareALogin(t *testing.T) {
	t.Parallel()
	first := databases.Login{Engine: databases.MariaDB, Name: "wordpress_shop_example_company_store_one"}
	second := databases.Login{Engine: databases.MariaDB, Name: "wordpress_shop_example_company_store_two"}
	if a, b := first.User(), second.User(); len(a) > 32 || len(b) > 32 || a == b {
		t.Errorf("users = %s and %s, want two different ones of at most 32", a, b)
	}
	first.Engine = databases.Postgres
	if got := first.User(); got != first.Name {
		t.Errorf("user = %s, want the whole name on Postgres", got)
	}

	client, inside := server("mariadb"), &database{}
	long := blog("mariadb")
	long.Name = second.Name
	if err := databases.Ensure(t.Context(), client, inside.exec, long); err != nil {
		t.Fatal(err)
	}
	address := read(t, client, "apps", "web-database-blog")["DATABASE_URL"]
	if !strings.Contains(inside.sent[0], "'"+second.User()+"'@'%'") || !strings.HasPrefix(address, "mysql://"+second.User()+":") || inside.ran[1][4] != second.User() {
		t.Error("the login that is made, given and tried should be the same one")
	}
}

func TestRolesAreGivenLast(t *testing.T) {
	t.Parallel()
	login, inside := blog("postgres"), &database{}
	login.Roles, login.CreatesDatabases = []string{"web_admin"}, true
	if err := databases.Ensure(t.Context(), server("postgres"), inside.exec, login); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"role web_admin can log in, so it is not granted", `GRANT "web_admin" TO "web_blog";`, `ALTER ROLE "web_blog" CREATEDB;`} {
		if !strings.Contains(inside.sent[1], want) {
			t.Errorf("the second thing sent has no %s", want)
		}
	}
}

func TestWhatGoesWrongIsSaidWithoutThePassword(t *testing.T) {
	t.Parallel()
	with := func(change func(*databases.Login)) databases.Login {
		login := blog("postgres")
		change(&login)

		return login
	}
	for name, test := range map[string]struct {
		login  databases.Login
		inside database
		want   string
	}{
		"a name that is SQL":        {with(func(l *databases.Login) { l.Name = `a"; DROP ROLE b; --` }), database{}, "can't be the name"},
		"an extra one that is SQL":  {with(func(l *databases.Login) { l.Extra = []string{"a'b"} }), database{}, "can't be the name"},
		"an engine nobody knows":    {with(func(l *databases.Login) { l.Engine = "oracle" }), database{}, "oracle"},
		"two databases on MySQL":    {with(func(l *databases.Login) { l.Engine, l.Extra = "mysql", []string{"b"} }), database{}, "only Postgres"},
		"a server without this one": {with(func(l *databases.Login) { l.Engine = "mysql" }), database{}, "no shared mysql"},
		"the database refuses":      {blog("postgres"), database{failAt: 1}, "make the database web_blog: FATAL: no to [hidden]"},
		"the password is refused":   {blog("postgres"), database{failAt: 2}, "doesn't open web_blog: FATAL: no to [hidden]"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			client := server("postgres", secret("larakube-plex", "login-postgres-web-blog", map[string]string{"password": password}))
			err := databases.Ensure(t.Context(), client, test.inside.exec, test.login)
			if err == nil || !strings.Contains(err.Error(), test.want) || strings.Contains(err.Error(), password) {
				t.Errorf("err = %v, want %q and no password", err, test.want)
			}
			if _, err := client.CoreV1().ConfigMaps("larakube-plex").Get(t.Context(), "larakube-database-logins", metav1.GetOptions{}); err == nil {
				t.Error("a login that doesn't work was noted as done")
			}
		})
	}
}

// database stands in for the programs inside the database's container.
type database struct {
	sent   []string
	ran    [][]string
	failAt int
}

func (d *database) exec(_ context.Context, pod *corev1.Pod, container string, command []string, in io.Reader, _, complaints io.Writer) error {
	raw, err := io.ReadAll(in)
	if err != nil {
		return err
	}
	if pod.Name != "new" || container != "main" {
		return errors.New("the wrong container was asked")
	}
	d.sent, d.ran = append(d.sent, string(raw)), append(d.ran, command)
	if len(d.sent) == d.failAt {
		_, err := io.WriteString(complaints, "a hint\nFATAL: no to "+password+"\n")

		return errors.Join(err, errors.New("exit code 1"))
	}

	return nil
}

// server has one shared database, with a copy on its way out and one that runs.
func server(engine string, objects ...runtime.Object) *fake.Clientset {
	labels := map[string]string{"app": engine}
	pod := func(name string, ready corev1.ConditionStatus) *corev1.Pod {
		return &corev1.Pod{
			ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: "larakube-plex", Labels: labels},
			Spec:       corev1.PodSpec{Containers: []corev1.Container{{Name: "main"}}},
			Status:     corev1.PodStatus{Conditions: []corev1.PodCondition{{Type: corev1.PodReady, Status: ready}}},
		}
	}

	return fake.NewClientset(append(objects,
		&appsv1.Deployment{
			ObjectMeta: metav1.ObjectMeta{Name: engine, Namespace: "larakube-plex"},
			Spec:       appsv1.DeploymentSpec{Selector: &metav1.LabelSelector{MatchLabels: labels}},
		}, pod("broken", corev1.ConditionFalse), pod("new", corev1.ConditionTrue))...)
}

func secret(namespace, name string, values map[string]string) *corev1.Secret {
	data := map[string][]byte{}
	for key, value := range values {
		data[key] = []byte(value)
	}

	return &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: namespace}, Data: data}
}

func read(t *testing.T, client *fake.Clientset, namespace, name string) map[string]string {
	t.Helper()
	found, err := client.CoreV1().Secrets(namespace).Get(t.Context(), name, metav1.GetOptions{})
	if err != nil {
		t.Fatal(err)
	}
	values := map[string]string{}
	for key, value := range found.Data {
		values[key] = string(value)
	}

	return values
}
