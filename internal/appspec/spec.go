// Package appspec reads an app's package: the app.yaml that says what the app is, what it needs and
// how its parts are named.
package appspec

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"go.yaml.in/yaml/v3"
)

const maxBucketName = 63

var notInBucketName = regexp.MustCompile(`[^a-z0-9-]+`)

// Spec is an app's package.
type Spec struct {
	Name, Slug, Version string
	// AppVersion is the version of the app inside, and Version that of the package.
	AppVersion string
	// Namespace is where the app lives unless it is in a rented space.
	Namespace string
	Images    map[string]any
	Inputs    []map[string]any
	// Requires is what the app needs from the server, such as a database, by name.
	Requires   map[string]any
	Components []map[string]any
	Hosts      []map[string]any
	Secrets    []map[string]any
	Manifests  []Manifest
	Ports      []Port
	Steps      []Step
	WhiteLabel map[string]any
	Backup     map[string]any
	// Provides is what other apps can use this one for, such as signing in, by name.
	Provides map[string]any
	// RestartsAfterSetup means the app only notices what its setup changed when it starts again.
	RestartsAfterSetup bool
	// Defaults is what the app reads from its environment unless an owner says otherwise.
	Defaults map[string]string

	raw              []byte
	files            fs.FS
	close            func() error
	wiring           map[string]any
	credentialsToken string
	vpsOnly          bool
}

// Manifest is one file with parts of the app, or changes to parts from an earlier file.
type Manifest struct {
	File, When string
	Patch      bool
}

// Port is a port, or a range of them, that the app opens beside its web address.
type Port struct {
	Name, Protocol, Component string
	// Port and Target are 0 when Range is set.
	Port, Target     int64
	Range            string
	PreserveClientIP bool
}

// Open reads the package in a folder. Close it when its files are no longer needed.
func Open(dir string) (*Spec, error) {
	root, err := os.OpenRoot(dir)
	if err != nil {
		return nil, fmt.Errorf("open the package: %w", err)
	}
	spec, err := read(root.FS())
	if err != nil {
		return nil, fmt.Errorf("read the package in %s: %w", filepath.Base(dir), errors.Join(err, root.Close()))
	}
	spec.close = root.Close

	return spec, nil
}

// FromFiles reads a package that is already in memory, such as the one kept beside an installed app.
func FromFiles(files map[string]string) (*Spec, error) {
	return read(memory(files))
}

func read(files fs.FS) (*Spec, error) {
	raw, err := fs.ReadFile(files, "app.yaml")
	if err != nil {
		return nil, err
	}
	spec, err := parse(raw)
	if err != nil {
		return nil, err
	}
	spec.raw, spec.files, spec.close = raw, files, func() error { return nil }

	return spec, nil
}

// Close lets go of the package's folder.
func (s *Spec) Close() error { return s.close() }

// ReadFile reads one of the package's own files. It never leaves the package's folder.
func (s *Spec) ReadFile(name string) ([]byte, error) { return fs.ReadFile(s.files, name) }

// Files is the text of app.yaml and of every manifest it names.
func (s *Spec) Files() (app string, manifests map[string]string, err error) {
	manifests = map[string]string{}
	for _, manifest := range s.Manifests {
		raw, err := s.ReadFile(manifest.File)
		if err != nil {
			return "", nil, err
		}
		manifests[manifest.File] = string(raw)
	}

	return string(s.raw), manifests, nil
}

// NeedsSignIn says whether the app can't start without an app or service that signs people in.
func (s *Spec) NeedsSignIn() bool { return At(s.wiring, "oidc", "required") == true }

// NeedsApps is what other apps must be there for this one to work.
func (s *Spec) NeedsApps() []string {
	var needed []string
	for _, entry := range mappings(s.Requires["app"]) {
		if entry["hard"] == true {
			needed = append(needed, Text(entry["provides"]))
		}
	}

	return needed
}

// SecretInputs is the questions whose answers must not be kept in the clear.
func (s *Spec) SecretInputs() []string {
	var keys []string
	for _, input := range s.Inputs {
		if input["type"] == "secret" {
			keys = append(keys, Text(input["key"]))
		}
	}

	return keys
}

func parse(raw []byte) (*Spec, error) {
	var file yaml.Node
	if err := yaml.Unmarshal(raw, &file); err != nil {
		return nil, err
	}
	if file.Kind != yaml.DocumentNode || file.Content[0].Kind != yaml.MappingNode {
		return nil, errors.New("app.yaml must be a mapping")
	}
	value, err := Value(&file)
	if err != nil {
		return nil, err
	}

	top := Map(value)
	spec := &Spec{
		Name: Text(top["name"]), Slug: Text(top["slug"]), Version: Text(top["version"]), AppVersion: Text(top["app_version"]), Namespace: Text(top["namespace"]),
		Images: Map(top["images"]), Inputs: mappings(top["inputs"]), Requires: map[string]any{},
		Components: mappings(top["components"]), Hosts: mappings(top["hosts"]), Secrets: mappings(top["secrets"]),
		WhiteLabel: Map(top["white_label"]), Backup: Map(top["backup"]), Provides: Map(top["provides"]), Defaults: map[string]string{},
		wiring: Map(top["wiring"]), credentialsToken: "credentials", vpsOnly: top["vps_only"] == true,
	}
	if spec.Slug == "" {
		return nil, errors.New("app.yaml has no slug")
	}
	if spec.Namespace == "" {
		spec.Namespace = "larakube-" + spec.Slug
	}
	if token, ok := top["credentials_token"]; ok && token != nil {
		spec.credentialsToken = Text(token)
	}
	for name, config := range Map(top["requires"]) {
		switch config.(type) {
		case map[string]any, []any:
			spec.Requires[name] = config
		default:
			if name == "app" {
				spec.Requires[name] = []any{config}
			}
		}
	}
	for _, setting := range mappings(top["settings"]) {
		if value, ok := setting["default"]; ok && Text(setting["key"]) != "" {
			spec.Defaults[Text(setting["key"])] = Text(value)
		}
	}
	for key, value := range Map(top["env"]) {
		spec.Defaults[key] = Text(value)
	}
	for _, entry := range mappings(top["manifests"]) {
		spec.Manifests = append(spec.Manifests, Manifest{File: Text(entry["file"]), When: Text(entry["when"]), Patch: entry["patch"] == true})
	}
	spec.Ports = ports(top["ports"])
	spec.RestartsAfterSetup = slices.ContainsFunc(mappings(top["setup"]), func(entry map[string]any) bool { return entry["restart"] == true })
	if spec.Steps, err = steps(child(file.Content[0], "setup")); err != nil {
		return nil, err
	}

	return spec, nil
}

// NeedsVPS says whether the app can only run on a server of one's own, not on a managed cluster.
func (s *Spec) NeedsVPS() bool {
	return s.vpsOnly || slices.ContainsFunc(s.Ports, func(port Port) bool { return port.Range != "" })
}

// DefaultInputs is the answer to each question of the package that has one.
func (s *Spec) DefaultInputs() map[string]any {
	defaults := map[string]any{}
	for _, input := range s.Inputs {
		if value, ok := input["default"]; ok && Text(input["key"]) != "" {
			defaults[Text(input["key"])] = value
		}
	}

	return defaults
}

// Image is where one of the app's images comes from, with its digest when asked for.
func (s *Spec) Image(key string, digest bool) string {
	image := Map(s.Images[key])
	ref := Text(image["repository"])
	if tag := Text(image["tag"]); tag != "" {
		ref += ":" + tag
	}
	if sum := Text(image["digest"]); digest && sum != "" {
		ref += "@" + sum
	}

	return ref
}

// MainComponent is the part of the app that answers on its address.
func (s *Spec) MainComponent() string {
	if len(s.Components) > 0 {
		if name := String(s.Components[0]["name"]); name != "" {
			return name
		}
	}

	return s.Slug
}

// PartName is the name of a part of one install: web-blog. Without a component it is the main part's.
func (s *Spec) PartName(instance, component string) string {
	return join("-", s.componentOrMain(component), instance)
}

// TokenName is the name of something that belongs to a part: web-setup-blog.
func (s *Spec) TokenName(token, instance, component string) string {
	return join("-", s.componentOrMain(component), token, instance)
}

// CredentialsSecret is the Secret with the logins made for the app.
func (s *Spec) CredentialsSecret(instance string) string {
	return s.TokenName(s.credentialsToken, instance, "")
}

// VPNMiddleware is the rule that lets in only people on the VPN.
func (s *Spec) VPNMiddleware(instance string) string {
	if name := String(s.wiring, "vpn", "middleware_name"); name != "" {
		return strings.NewReplacer("${instance}", instance, "${name}", s.PartName(instance, "")).Replace(name)
	}

	return s.TokenName("vpn-only", instance, "")
}

// HostNames is the address behind each host prefix. The first is the one the app was installed on.
func (s *Spec) HostNames(main string, given map[string]string) map[string]string {
	names := map[string]string{}
	for i, host := range s.Hosts {
		prefix := s.Prefix(host)
		if _, taken := names[prefix]; prefix == "" || taken {
			continue
		}
		switch name, ok := given[prefix]; {
		case ok:
			names[prefix] = name
		case i > 0 && host["subdomain"] == true:
			names[prefix] = prefix + "." + main
		default:
			names[prefix] = main
		}
	}

	return names
}

// Prefix is what the package calls one of its hosts.
func (s *Spec) Prefix(host map[string]any) string {
	if prefix := host["prefix"]; prefix != nil {
		return Text(prefix)
	}

	return s.Slug
}

// ServiceKind groups what a package can ask for. Older packages name the engine instead of the kind.
func ServiceKind(name string) string {
	switch name {
	case "database", "postgres", "mysql", "mariadb":
		return "database"
	case "search", "meilisearch":
		return "search"
	case "headless_chrome":
		return "browser"
	default:
		return name
	}
}

// PublicBucket says whether anyone may read what is in a bucket.
func (s *Spec) PublicBucket(name string) bool {
	return slices.ContainsFunc(List(s.Requires["s3"], "buckets"), func(entry any) bool {
		public, _ := At(entry, "public").(bool)

		return public && String(entry, "name") == name
	})
}

// Buckets is the storage buckets the app asks for, in order. One that names none gets "storage".
func (s *Spec) Buckets() []string {
	var names []string
	for _, entry := range List(s.Requires["s3"], "buckets") {
		name := String(entry)
		if inside := Map(entry); inside != nil {
			name = String(inside["name"])
		}
		if name != "" && !slices.Contains(names, name) {
			names = append(names, name)
		}
	}
	if len(names) == 0 {
		return []string{"storage"}
	}

	return names
}

// Bucket is the name of one of the app's buckets on the server's shared storage.
func (s *Spec) Bucket(instance, bucket string) string {
	name := strings.Trim(notInBucketName.ReplaceAllString(strings.ToLower(join("-", s.Slug, bucket, instance)), "-"), "-")

	return name[:min(len(name), maxBucketName)]
}

// Tenant is the app's database, login and Redis space on the server's shared services.
func (s *Spec) Tenant(instance string) string {
	return strings.ReplaceAll(join("_", s.Slug, instance), "-", "_")
}

// ExtraDatabases is the databases the app wants beside its main one.
func (s *Spec) ExtraDatabases() []string {
	var names []string
	for _, entry := range List(s.Requires["database"], "extra") {
		if name := String(entry); name != "" && !slices.Contains(names, name) {
			names = append(names, name)
		}
	}

	return names
}

// ExtraDatabase is the name of one of those on the server's shared database.
func (s *Spec) ExtraDatabase(instance, name string) string {
	return strings.ReplaceAll(join("_", s.Slug, name, instance), "-", "_")
}

func (s *Spec) componentOrMain(component string) string {
	if component != "" {
		return component
	}

	return s.MainComponent()
}

func ports(raw any) []Port {
	var result []Port
	for _, entry := range mappings(raw) {
		port := Port{
			Name: trimmed(entry["name"]), Protocol: strings.ToLower(trimmed(entry["protocol"])), Component: trimmed(entry["component"]),
			Range: trimmed(entry["range"]), PreserveClientIP: entry["preserve_client_ip"] == true,
		}
		number, hasPort := entry["port"].(int64)
		if port.Name == "" || port.Protocol == "" || port.Component == "" || (!hasPort && port.Range == "") {
			continue
		}
		if port.Range == "" {
			port.Port, port.Target = number, number
			if target, ok := entry["target_port"].(int64); ok {
				port.Target = target
			}
		}
		result = append(result, port)
	}

	return result
}

func mappings(raw any) []map[string]any {
	var result []map[string]any
	for _, item := range List(raw) {
		if inside := Map(item); inside != nil {
			result = append(result, inside)
		}
	}

	return result
}

func trimmed(value any) string { return strings.TrimSpace(String(value)) }

// join leaves out an empty last part, so an install without a name of its own has no trailing dash.
func join(separator string, words ...string) string {
	if words[len(words)-1] == "" {
		words = words[:len(words)-1]
	}

	return strings.Join(words, separator)
}
