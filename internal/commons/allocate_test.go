package commons_test

import (
	"context"
	"io"
	"strings"
	"testing"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"

	"github.com/luchavez-technologies/larakube-go-cli/internal/appspec"
	"github.com/luchavez-technologies/larakube-go-cli/internal/commons"
)

func shares(services string) *corev1.ConfigMap {
	return &corev1.ConfigMap{ObjectMeta: metav1.ObjectMeta{Name: "plex-commons", Namespace: "larakube-plex"}, Data: map[string]string{"commons.json": `{"services":{` + services + `}}`}}
}

func wanting(t *testing.T, requires string) *appspec.Spec {
	t.Helper()
	spec, err := appspec.FromFiles(map[string]string{"app.yaml": "slug: my-app\nname: My App\nversion: 1.0.0\nrequires: " + requires + "\n"})
	if err != nil {
		t.Fatal(err)
	}

	return spec
}

func TestWhatAnAppIsGiven(t *testing.T) {
	t.Parallel()
	browser := &corev1.Service{ObjectMeta: metav1.ObjectMeta{Name: "headless-shell", Namespace: "larakube-plex"}, Spec: corev1.ServiceSpec{ClusterIP: "10.0.0.9"}}
	for name, test := range map[string]struct {
		requires string
		has      map[string]any
		want     map[string]any
	}{
		"nothing": {`{}`, nil, map[string]any{}},
		"its own database": {`{database: {engines: [mysql, postgres], extra: [auth]}}`, nil, map[string]any{"database": map[string]any{
			"source": "commons", "engine": "postgres", "database": "my_app_blog", "user": "my_app_blog", "host": "postgres.larakube-plex.svc.cluster.local", "port": "5432",
			"credentials_secret": "my-app-database-blog", "password_secret_name": "my-app-database-blog", "password_secret_key": "DB_PASSWORD", "extra": map[string]any{"auth": "my_app_auth_blog"},
		}}},
		"a database as older packages ask for it": {`{postgres: {createdb: true}}`, nil, map[string]any{"postgres": map[string]any{
			"source": "commons", "engine": "postgres", "database": "my_app_blog", "user": "my_app_blog", "host": "postgres.larakube-plex.svc.cluster.local", "port": "5432",
			"credentials_secret": "my-app-credentials-blog", "password_secret_name": "my-app-credentials-blog", "password_secret_key": "db-password",
		}}},
		"a file as its database":       {`{database: {engines: [sqlite, postgres]}}`, nil, map[string]any{"database": map[string]any{"source": "sqlite", "engine": "sqlite"}}},
		"the browser":                  {`{headless_chrome: {}}`, nil, map[string]any{"headless_chrome": map[string]any{"source": "commons", "host": "10.0.0.9", "port": "9222", "url": "http://10.0.0.9:9222"}}},
		"what it can do without":       {`{search: {optional: true}, mariadb: {optional: true}}`, nil, map[string]any{}},
		"what the owner didn't choose": {`{postgres: {when: "inputs.mode == 'new'"}}`, nil, map[string]any{}},
		"what it gets from outside":    {`{postgres: {}}`, map[string]any{"postgres": map[string]any{"source": "external", "host": "a"}}, map[string]any{"postgres": map[string]any{"source": "external", "host": "a"}}},
		"what it has from before":      {`{redis: {}}`, map[string]any{"redis": map[string]any{"db_index": 5}}, map[string]any{"redis": map[string]any{"db_index": 5}}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			inside := &database{}
			client := server("postgres", browser.DeepCopy(), shares(`"postgres":{"enabled":true},"mysql":{"enabled":false},"headless-shell":{"enabled":true}`))
			got, err := commons.Server{Client: client, Exec: inside.exec}.Allocate(t.Context(), commons.Request{
				Spec: wanting(t, test.requires), Namespace: "apps", Instance: "blog", Bindings: test.has, Inputs: map[string]any{"mode": "old"},
			})
			if err != nil {
				t.Fatal(err)
			}
			same(t, got, test.want)
		})
	}
}

func TestAnAppIsGivenValkeyAndStorage(t *testing.T) {
	t.Parallel()
	client, inside := valkeyServer(shares(`"redis":{"enabled":true}`)), newValkey()
	got, err := commons.Server{Client: client, Exec: inside.exec}.Allocate(t.Context(), commons.Request{Spec: wanting(t, `{redis: {}}`), Namespace: "apps", Instance: "blog"})
	if err != nil {
		t.Fatal(err)
	}
	same(t, got, map[string]any{"redis": map[string]any{"source": "commons", "db_index": 0, "user": "my_app_blog", "credentials_secret": "my-app-redis-blog"}})
	if labels := read(t, client, "larakube-plex", "plex-redis-users")["my_app_blog.selector"]; labels != "luchtech.dev/tool=my-app,luchtech.dev/instance=blog" {
		t.Errorf("labels = %s", labels)
	}

	garage := server("garage", shares(`"garage":{"enabled":true,"host":"files.example.com"}`))
	shared := commons.Server{Client: garage, Exec: func(context.Context, *corev1.Pod, string, []string, io.Reader, io.Writer, io.Writer) error {
		return nil
	}}
	got, err = shared.Allocate(t.Context(), commons.Request{Spec: wanting(t, `{s3: {public_url: required, buckets: [files, {name: more}]}}`), Namespace: "apps", Instance: "blog", New: true})
	if err != nil {
		t.Fatal(err)
	}
	same(t, got, map[string]any{"s3": map[string]any{
		"source": "commons", "engine": "garage", "bucket": "my-app-files-blog", "buckets": map[string]any{"files": "my-app-files-blog", "more": "my-app-more-blog"},
		"host": "garage.larakube-plex.svc.cluster.local", "port": "3900", "internal_url": "http://garage.larakube-plex.svc.cluster.local:3900",
		"public_url": "https://files.example.com", "credentials_secret": "my-app-storage-blog",
	}})
}

func TestAnAppThatCantHaveEverythingGetsNothing(t *testing.T) {
	t.Parallel()
	all := `"postgres":{"enabled":true},"seaweedfs":{"enabled":true},"meilisearch":{"enabled":true}`
	for name, test := range map[string]struct {
		requires string
		objects  []runtime.Object
		has      map[string]any
		want     string
	}{
		"nothing is shared":           {`{database: {}}`, nil, nil, "install that on the server first"},
		"one thing is missing":        {`{database: {}, redis: {}}`, []runtime.Object{shares(all)}, nil, "needs redis, which the server doesn't share yet"},
		"its files can't be opened":   {`{database: {}, s3: {public_url: required}}`, []runtime.Object{shares(all)}, nil, "no public address yet"},
		"it searches":                 {`{database: {}, search: {}}`, []runtime.Object{shares(all)}, nil, "apps can't get yet"},
		"its database has other name": {`{database: {extra: [auth]}}`, []runtime.Object{shares(all)}, map[string]any{"database": map[string]any{"database": "mine"}}, "beside mine"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			inside := &database{}
			_, err := commons.Server{Client: server("postgres", test.objects...), Exec: inside.exec}.Allocate(t.Context(), commons.Request{
				Spec: wanting(t, test.requires), Namespace: "apps", Instance: "blog", Bindings: test.has, New: true,
			})
			if err == nil || !strings.Contains(err.Error(), test.want) {
				t.Errorf("err = %v, want %q", err, test.want)
			}
			if len(inside.sent) > 0 {
				t.Error("a database was made for an app that can't be installed")
			}
		})
	}
}

func same(t *testing.T, got, want map[string]any) {
	t.Helper()
	if sortedKeys(got) != sortedKeys(want) {
		t.Fatalf("given %s, want %s", sortedKeys(got), sortedKeys(want))
	}
	for key, value := range want {
		inside, nested := value.(map[string]any)
		if !nested {
			if got[key] != value {
				t.Errorf("%s = %v, want %v", key, got[key], value)
			}

			continue
		}
		found, _ := got[key].(map[string]any)
		same(t, found, inside)
	}
}
