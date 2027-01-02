package render

import (
	"encoding/json"
	"fmt"
	"maps"
	"regexp"
	"slices"
	"strings"

	"go.yaml.in/yaml/v3"

	"github.com/luchavez-technologies/larakube-go-cli/internal/appspec"
)

// literal stands in for `$${`, which a package writes when it means the characters `${`.
const literal = "\x00literal\x00"

var (
	placeholder = regexp.MustCompile(`\$\{([^}]+)\}`)
	wholeMap    = regexp.MustCompile(`(?m)^([ \t]*)\$\{(labels_yaml|ingress\.annotations_yaml)\}[ \t]*$`)
)

// placeholders is every `${...}` a package may use, with what it stands for in this install.
func (r *renderer) placeholders() map[string]string {
	spec, install := r.spec, r.install
	values := map[string]string{
		"app.slug":                       spec.Slug,
		"app.version":                    spec.Version,
		"namespace":                      r.namespace,
		"name":                           r.stem,
		"instance":                       install.Instance,
		"host":                           install.Host,
		"plex.namespace":                 install.SharedNamespace,
		"defaults_configmap":             r.token("defaults"),
		"custom_env_configmap":           r.token("custom"),
		"custom_env_secret":              r.token("custom"),
		"credentials_secret":             spec.CredentialsSecret(install.Instance),
		"smtp_secret":                    r.token("smtp"),
		"oidc_secret":                    r.token("oidc"),
		"wiring.vpn.middleware":          r.vpnRule(),
		"wiring.forward_auth.middleware": install.SignInRule,
		"white_label.app_name":           textOr(r.inputs["app_name"], textOr(spec.WhiteLabel["default_app_name"], "LaraKube "+spec.Name)),
		"white_label.logo_url":           textOr(r.inputs["logo_url"], appspec.Text(spec.WhiteLabel["default_logo_url"])),
	}
	for key := range spec.Images {
		values["image:"+key] = spec.Image(key, !install.WithoutDigests)
	}
	for key, value := range r.inputs {
		values["input:"+key] = appspec.Text(value)
	}
	for prefix, host := range install.Hosts {
		values["hosts."+prefix] = host
	}
	for prefix, host := range spec.HostNames(install.Host, install.Hosts) {
		values["hosts."+prefix] = host
	}
	for _, component := range spec.Components {
		if name := appspec.Text(component["name"]); name != "" {
			requests := appspec.Map(component, "resources", "requests")
			values["components."+name+".memory"] = textOr(requests["memory"], "256Mi")
			values["components."+name+".cpu"] = textOr(requests["cpu"], "100m")
		}
	}
	for _, secret := range spec.Secrets {
		if name := textOr(secret["name"], appspec.Text(secret["key"])); name != "" {
			values["secret:"+name+".name"] = spec.CredentialsSecret(install.Instance)
		}
	}

	sizes := map[string]string{"storage": "2Gi"}
	for _, entry := range appspec.List(spec.Backup, "volumes") {
		if volume := appspec.Map(entry); volume["claim"] != nil {
			size := appspec.String(volume["size"])
			if size == "" {
				size = "2Gi"
			}
			sizes[appspec.Text(volume["claim"])] = size
		}
	}
	maps.Copy(sizes, install.Volumes)
	for volume, size := range sizes {
		values["volume:"+volume+".name"] = r.token(volume)
		values["volume:"+volume+".size"] = size
	}

	services := slices.Collect(maps.Keys(spec.Requires))
	for _, name := range slices.AppendSeq(services, maps.Keys(install.Bindings)) {
		for field, value := range r.service(name) {
			values["requires."+name+"."+field] = value
		}
		binding := appspec.Map(install.Bindings[name])
		if name == "database" {
			for _, extra := range spec.ExtraDatabases() {
				values["requires.database.extra."+extra] = textOr(appspec.At(binding, "extra", extra), spec.ExtraDatabase(install.Instance, extra))
			}
		}
		if name == "s3" {
			for _, bucket := range spec.Buckets() {
				values["requires.s3.buckets."+bucket] = textOr(appspec.At(binding, "buckets", bucket), spec.Bucket(install.Instance, bucket))
			}
		}
	}

	return values
}

func (r *renderer) token(name string) string { return r.spec.TokenName(name, r.install.Instance, "") }

// fillManifest puts an install's values into a manifest. A value never starts a new line, so it can't add
// anything to the manifest.
func (r *renderer) fillManifest(text string) (string, error) {
	text = strings.ReplaceAll(text, "$${", literal)
	text = wholeMap.ReplaceAllStringFunc(text, func(line string) string {
		found := wholeMap.FindStringSubmatch(line)
		entries := r.labels
		if found[2] != "labels_yaml" {
			entries = r.routeNotes()
		}
		lines := make([]string, 0, len(entries))
		for _, key := range slices.Sorted(maps.Keys(entries)) {
			lines = append(lines, fmt.Sprintf("%s%s: %q", found[1], key, entries[key]))
		}

		return strings.Join(lines, "\n")
	})

	return r.replace(text, strings.NewReplacer("\r", " ", "\n", " ").Replace)
}

// fill puts an install's values into text that is not a manifest.
func (r *renderer) fill(text string) (string, error) {
	return r.replace(strings.ReplaceAll(text, "$${", literal), func(value string) string { return value })
}

func (r *renderer) replace(text string, write func(string) string) (string, error) {
	var unknown string
	text = placeholder.ReplaceAllStringFunc(text, func(found string) string {
		value, ok := r.values[found[2:len(found)-1]]
		if !ok {
			unknown = found
		}

		return write(value)
	})
	if unknown != "" {
		return "", fmt.Errorf("nothing is known by the name %s", unknown)
	}

	return strings.ReplaceAll(text, literal, "${"), nil
}

// fillNode is a value as ordered JSON, with its text filled in. Its keys stay as the package wrote them.
func (r *renderer) fillNode(node *yaml.Node) (any, error) {
	switch node.Kind {
	case yaml.AliasNode:
		return r.fillNode(node.Alias)
	case yaml.SequenceNode:
		list := make([]any, 0, len(node.Content))
		for _, item := range node.Content {
			value, err := r.fillNode(item)
			if err != nil {
				return nil, err
			}
			list = append(list, value)
		}

		return list, nil
	case yaml.MappingNode:
		var fields ordered
		for i := 0; i+1 < len(node.Content); i += 2 {
			value, err := r.fillNode(node.Content[i+1])
			if err != nil {
				return nil, err
			}
			fields = append(fields, field{node.Content[i].Value, value})
		}

		return fields, nil
	default:
		value, err := appspec.Value(node)
		if text, ok := value.(string); ok && err == nil {
			return r.fill(text)
		}

		return value, err
	}
}

// ordered is a JSON object whose keys keep their order.
type ordered []field

type field struct {
	name  string
	value any
}

// MarshalJSON writes an empty one as a list. That is how a step without fields has always been written, and
// a different text would run an app's setup again for no reason.
func (o ordered) MarshalJSON() ([]byte, error) {
	if len(o) == 0 {
		return []byte("[]"), nil
	}
	var text strings.Builder
	for i, field := range o {
		separator := ","
		if i == 0 {
			separator = "{"
		}
		name, err := json.Marshal(field.name)
		if err != nil {
			return nil, err
		}
		value, err := asJSON(field.value)
		if err != nil {
			return nil, err
		}
		text.WriteString(separator + string(name) + ":" + value)
	}

	return []byte(text.String() + "}"), nil
}
