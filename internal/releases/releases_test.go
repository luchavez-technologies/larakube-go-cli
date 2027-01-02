package releases_test

import (
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"os"
	"strings"
	"testing"

	"github.com/luchavez-technologies/larakube-go-cli/internal/releases"
)

// cloud is a made-up LaraKube Cloud. Each test changes one thing about what it sends.
type cloud struct {
	key                   ed25519.PrivateKey
	manifest              string
	files                 []map[string]string
	keyID, keys, asked    string
	releaseCode, keysCode int
}

func newCloud(t *testing.T) *cloud {
	t.Helper()
	_, key, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	app, more := "slug: blog <b> é", "kind: Service"
	sum := func(text string) string {
		hash := sha256.Sum256([]byte(text))

		return "sha256:" + hex.EncodeToString(hash[:])
	}

	return &cloud{
		key: key, keyID: "one", releaseCode: http.StatusOK, keysCode: http.StatusOK,
		// As PHP signs it: keys in order, no spaces, and an empty mapping written as a list.
		manifest: `{"app":"blog","contract":1,"files":{"app.yaml":"` + sum(app) + `","manifests/web.yaml":"` + sum(more) + `"},"images":[],"note":"a/b <é>","version":"1.2.3"}`,
		files:    []map[string]string{{"path": "app.yaml", "content": app}, {"path": "manifests/web.yaml", "content": more}},
		keys:     `{"keys":[{"key_id":"old","revoked_at":"2026-12-11T13:00:27Z"},{"key_id":"one","revoked_at":null}]}`,
	}
}

func (c *cloud) payload(t *testing.T) []byte {
	t.Helper()
	// It arrives in another order and with an empty mapping, which must not matter.
	var manifest map[string]any
	if err := json.Unmarshal([]byte(c.manifest), &manifest); err != nil {
		t.Fatal(err)
	}
	if list, ok := manifest["images"].([]any); ok && len(list) == 0 {
		manifest["images"] = map[string]any{}
	}
	raw, err := json.MarshalIndent(map[string]any{
		"manifest": manifest, "key_id": c.keyID, "files": c.files, "signature": base64.StdEncoding.EncodeToString(ed25519.Sign(c.key, []byte(c.manifest))),
	}, "", "  ")
	if err != nil {
		t.Fatal(err)
	}

	return raw
}

func (c *cloud) store(t *testing.T) releases.Store {
	t.Helper()
	public, ok := c.key.Public().(ed25519.PublicKey)
	if !ok {
		t.Fatal("no public key")
	}
	payload := string(c.payload(t))
	keys := map[string]string{"one": base64.StdEncoding.EncodeToString(public), "old": base64.StdEncoding.EncodeToString(public)}

	return releases.Store{URL: "https://cloud.example.com/", Keys: keys, TeamKeys: keys, HTTP: &http.Client{Transport: answers(func(request *http.Request) (int, string) {
		if strings.HasSuffix(request.URL.Path, "/signing-keys") {
			return c.keysCode, c.keys
		}
		c.asked = request.URL.Path
		if c.releaseCode != http.StatusOK {
			return c.releaseCode, `{"message":"There is no such app."}`
		}

		return http.StatusOK, payload
	})}}
}

type answers func(*http.Request) (int, string)

func (a answers) RoundTrip(request *http.Request) (*http.Response, error) {
	code, text := a(request)

	return &http.Response{StatusCode: code, Status: http.StatusText(code), Body: io.NopCloser(strings.NewReader(text)), Request: request}, nil
}

func TestGet(t *testing.T) {
	t.Parallel()
	for version, path := range map[string]string{"": "/api/v1/apps/blog/releases/latest", "1.2.3": "/api/v1/apps/blog/releases/1.2.3"} {
		c := newCloud(t)
		got, err := c.store(t).Get(t.Context(), "blog", version)
		if err != nil {
			t.Fatal(err)
		}
		if got.Version != "1.2.3" || len(got.Files) != 2 || got.Files["manifests/web.yaml"] != "kind: Service" || c.asked != path {
			t.Errorf("got %v from %s", got, c.asked)
		}
	}
}

func TestWhatIsNotUsed(t *testing.T) {
	t.Parallel()
	for name, test := range map[string]struct {
		change func(*cloud)
		want   string
	}{
		"a changed file":             {func(c *cloud) { c.files[1]["content"] = "kind: Secret" }, "manifests/web.yaml is another file"},
		"a file too many":            {func(c *cloud) { c.files = append(c.files, map[string]string{"path": "manifests/more.yaml"}) }, "manifests/more.yaml is another file"},
		"a file too few":             {func(c *cloud) { c.files = c.files[:1] }, "1 of its 2 files"},
		"the same file twice":        {func(c *cloud) { c.files[1] = c.files[0] }, "1 of its 2 files"},
		"a file outside the package": {func(c *cloud) { c.rename("manifests/web.yaml", "manifests/../../web.yaml") }, "is another file"},
		"another app":                {func(c *cloud) { c.manifest = strings.Replace(c.manifest, `"blog"`, `"wiki"`, 1) }, "it is wiki"},
		"another version":            {func(c *cloud) { c.manifest = strings.Replace(c.manifest, "1.2.3", "1.2.4", 1) }, "got 1.2.4"},
		"a team's release":           {func(c *cloud) { c.manifest = strings.Replace(c.manifest, `"version"`, `"team":"a","version"`, 1) }, "belongs to one team"},
		"an unknown key":             {func(c *cloud) { c.keyID = "two" }, `its key is "two"`},
		"a revoked key":              {func(c *cloud) { c.keyID = "old" }, "no longer in use"},
		"a key nobody lists":         {func(c *cloud) { c.keys = `{"keys":[]}` }, "no longer in use"},
		"no list of keys":            {func(c *cloud) { c.keysCode = http.StatusBadGateway }, "still in use"},
		"an app that needs a plan":   {func(c *cloud) { c.releaseCode = http.StatusPaymentRequired }, "needs a LaraKube Cloud plan"},
		"no such app":                {func(c *cloud) { c.releaseCode = http.StatusNotFound }, "There is no such app."},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			c := newCloud(t)
			test.change(c)
			if got, err := c.store(t).Get(t.Context(), "blog", "1.2.3"); err == nil || got != nil || !strings.Contains(err.Error(), test.want) {
				t.Errorf("got %v, err = %v, want %q", got, err, test.want)
			}
		})
	}
}

func (c *cloud) rename(from, to string) {
	c.manifest = strings.Replace(c.manifest, from, to, 1)
	c.files[1]["path"] = to
}

func TestSomeoneElsesSignature(t *testing.T) {
	t.Parallel()
	c, other := newCloud(t), newCloud(t)
	store := c.store(t)
	store.Keys = other.store(t).Keys
	if _, err := store.Get(t.Context(), "blog", ""); !errors.Is(err, releases.ErrNotSigned) {
		t.Errorf("err = %v", err)
	}
}

func TestNamesThatAreNotNames(t *testing.T) {
	t.Parallel()
	c := newCloud(t)
	for _, ask := range [][2]string{{"../admin", ""}, {"", ""}, {"blog", "latest/../x"}} {
		if _, err := c.store(t).Get(t.Context(), ask[0], ask[1]); err == nil || c.asked != "" {
			t.Errorf("%q was asked for: err = %v", ask, err)
		}
	}
}

func TestOpenTeam(t *testing.T) {
	t.Parallel()
	c := newCloud(t)
	if _, err := c.store(t).OpenTeam(t.Context(), c.payload(t), "blog", "a"); err == nil {
		t.Error("a store release passed for a team's")
	}
	c.manifest = strings.Replace(c.manifest, `"version"`, `"team":"a","version"`, 1)
	for team, fine := range map[string]bool{"a": true, "b": false, "": false} {
		if _, err := c.store(t).OpenTeam(t.Context(), c.payload(t), "blog", team); (err == nil) != fine {
			t.Errorf("team %q: err = %v", team, err)
		}
	}
}

// TestTheRealStore downloads every app named in STORE_APPS from LaraKube Cloud.
func TestTheRealStore(t *testing.T) {
	t.Parallel()
	apps := strings.Fields(os.Getenv("STORE_APPS"))
	if len(apps) == 0 {
		t.Skip("STORE_APPS is not set")
	}
	for _, app := range apps {
		got, err := releases.Production(http.DefaultClient).Get(t.Context(), app, "")
		if err != nil {
			t.Errorf("%s: %v", app, err)

			continue
		}
		t.Logf("%s %s, %d files", app, got.Version, len(got.Files))
	}
}
