package render_test

import (
	"bufio"
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"sigs.k8s.io/yaml"

	"github.com/luchavez-technologies/larakube-go-cli/internal/appspec"
	"github.com/luchavez-technologies/larakube-go-cli/internal/render"
)

// TestMatchesTheLaraKubeCLI compares what this package makes with what the LaraKube CLI makes. The two
// packages in testdata use every feature between them.
func TestMatchesTheLaraKubeCLI(t *testing.T) {
	t.Parallel()
	compare(t, filepath.Join("testdata", "packages"), filepath.Join("testdata", "answers.jsonl"))
}

// TestMatchesTheLaraKubeCLIOnRealApps does the same for the apps in the store. Those packages are not public,
// so it runs only where RENDER_PACKAGES names their folder and RENDER_CASES a file of answers.
func TestMatchesTheLaraKubeCLIOnRealApps(t *testing.T) {
	t.Parallel()

	packages, cases := os.Getenv("RENDER_PACKAGES"), os.Getenv("RENDER_CASES")
	if packages == "" || cases == "" {
		t.Skip("RENDER_PACKAGES and RENDER_CASES are not set")
	}
	compare(t, packages, cases)
}

func compare(t *testing.T, packages, cases string) {
	t.Helper()
	file, err := os.Open(cases)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = file.Close() })

	lines := bufio.NewScanner(file)
	lines.Buffer(nil, 16<<20)
	compared := 0
	for lines.Scan() {
		var want struct {
			App, Name, YAML, Error string
			Context                map[string]any
		}
		if err := json.Unmarshal(lines.Bytes(), &want); err != nil {
			t.Fatal(err)
		}
		compared++
		t.Run(want.App+"/"+want.Name, func(t *testing.T) {
			spec, err := appspec.Open(filepath.Join(packages, want.App))
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = spec.Close() })
			got, err := render.Render(spec, install(t, want.Context))
			if (err != nil) != (want.Error != "") {
				t.Fatalf("err = %v, want %q", err, want.Error)
			}
			var expected []any
			for _, document := range strings.Split(want.YAML, "\n---\n") {
				var object any
				if err := yaml.Unmarshal([]byte(document), &object); err != nil {
					t.Fatal(err)
				}
				if object != nil {
					expected = append(expected, object)
				}
			}
			if len(got) != len(expected) {
				t.Fatalf("%d objects, want %d", len(got), len(expected))
			}
			for i := range got {
				differences(t, appspec.String(got[i]["kind"])+" "+appspec.String(got[i], "metadata", "name"), asData(t, got[i]), expected[i])
			}
		})
	}
	if err := lines.Err(); err != nil || compared == 0 {
		t.Fatalf("compared %d cases, err = %v", compared, err)
	}
	t.Logf("compared %d cases", compared)
}

func install(t *testing.T, context map[string]any) render.Install {
	t.Helper()
	text := func(key string) string { return appspec.String(context[key]) }
	texts := func(key string) map[string]string {
		result := map[string]string{}
		for name, value := range appspec.Map(context[key]) {
			result[name] = appspec.Text(value)
		}

		return result
	}
	result := render.Install{
		Host: text("host"), Instance: text("instance"), Local: text("environment") == "local",
		Managed: text("clusterType") == "managed", Provider: text("cloudProvider"), Guest: text("guestToken"),
		Inputs: appspec.Map(context["inputs"]), Bindings: appspec.Map(context["bindings"]), Hosts: texts("hosts"), Volumes: texts("volumeSizes"),
		SharedNamespace: "larakube-plex", CertResolver: "letsencrypt", VPNOnly: context["vpnOnly"] == true, VPNRule: text("vpnMiddleware"),
		SignInRule: text("forwardAuthMiddleware"), Proxied: context["proxied"] == true, WithoutDigests: context["includeDigests"] == false,
		LoginSums: texts("secretChecksums"), Limits: map[string]render.Limit{},
	}
	if name := text("plexNamespace"); name != "" {
		result.SharedNamespace = name
	}
	if name := text("certResolver"); name != "" {
		result.CertResolver = name
	}
	for _, alias := range appspec.List(context["aliasHosts"]) {
		result.Aliases = append(result.Aliases, appspec.Text(alias))
	}
	for part, limit := range appspec.Map(context["partLimits"]) {
		result.Limits[part] = render.Limit{Memory: appspec.String(limit, "memory"), CPU: appspec.String(limit, "cpu")}
	}

	return result
}

func asData(t *testing.T, value any) any {
	t.Helper()
	raw, err := json.Marshal(value)
	if err != nil {
		t.Fatal(err)
	}
	var result any
	if err := json.Unmarshal(raw, &result); err != nil {
		t.Fatal(err)
	}

	return result
}

func differences(t *testing.T, path string, got, want any) {
	t.Helper()
	left, leftOK := got.(map[string]any)
	right, rightOK := want.(map[string]any)
	if leftOK && rightOK {
		for key := range right {
			if _, ok := left[key]; !ok {
				t.Errorf("%s.%s is missing, want %v", path, key, right[key])
			}
		}
		for key := range left {
			if _, ok := right[key]; !ok {
				t.Errorf("%s.%s = %v, want nothing", path, key, left[key])
			} else {
				differences(t, path+"."+key, left[key], right[key])
			}
		}

		return
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("%s = %#v, want %#v", path, got, want)
	}
}
