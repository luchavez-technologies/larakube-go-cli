package render

import (
	"bytes"
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"strings"
	"unicode/utf16"

	"github.com/luchavez-technologies/larakube-go-cli/internal/appspec"
)

// withDefaults adds the app's default settings, and notes their hash on the parts that read them. Pods read
// their environment only when they start, so a changed default has to start new ones.
func (r *renderer) withDefaults(objects []Object) []Object {
	name := r.token("defaults")
	if len(r.spec.Defaults) > 0 && find(objects, "ConfigMap", name) == nil {
		objects = slices.Insert(objects, 0, Object{"apiVersion": "v1", "kind": "ConfigMap", "metadata": r.metadata(name), "data": plain(r.spec.Defaults)})
	}
	defaults := find(objects, "ConfigMap", name)
	if defaults == nil {
		return objects
	}

	hash := sum(defaultsText(appspec.Map(defaults["data"])))
	for _, object := range objects {
		if isWorkload(object) && slices.ContainsFunc(containers(object), func(container map[string]any) bool {
			return slices.ContainsFunc(appspec.List(container["envFrom"]), func(source any) bool {
				return appspec.String(source, "configMapRef", "name") == name
			})
		}) {
			annotatePods(object, "larakube.app/defaults-checksum", hash)
		}
	}

	return objects
}

// stampLogins notes a hash of the logins each part reads, so a changed login starts new pods for it.
func (r *renderer) stampLogins(objects []Object) {
	for _, object := range objects {
		if !isWorkload(object) {
			continue
		}
		read := map[string]string{}
		note := func(name string) {
			if hash, ok := r.install.LoginSums[name]; ok {
				read[name] = hash
			}
		}
		for _, container := range containers(object) {
			for _, source := range appspec.List(container["envFrom"]) {
				note(appspec.String(source, "secretRef", "name"))
			}
			for _, variable := range appspec.List(container["env"]) {
				note(appspec.String(variable, "valueFrom", "secretKeyRef", "name"))
			}
		}
		if len(read) == 0 {
			continue
		}
		hashes := make([]string, 0, len(read))
		for _, name := range slices.Sorted(maps.Keys(read)) {
			hashes = append(hashes, read[name])
		}
		annotatePods(object, "larakube.app/logins-checksum", sum(strings.Join(hashes, ",")))
	}
}

// defaultsText is the text whose hash marks an app's defaults. Installed apps carry that hash, so this must
// stay the exact text it was first made from, or every app would restart once: JSON with sorted keys,
// escaped slashes and only ASCII.
func defaultsText(data map[string]any) string {
	if len(data) == 0 {
		return "[]"
	}
	entries := make([]string, 0, len(data))
	for _, key := range slices.Sorted(maps.Keys(data)) {
		value, err := asJSON(data[key])
		if err != nil {
			value = `""`
		}
		if text, ok := data[key].(string); ok {
			value = asciiJSON(text)
		}
		entries = append(entries, asciiJSON(key)+":"+value)
	}

	return "{" + strings.Join(entries, ",") + "}"
}

func asciiJSON(text string) string {
	var result strings.Builder
	result.WriteByte('"')
	for _, char := range text {
		switch {
		case char == '"' || char == '\\' || char == '/':
			result.WriteString(`\` + string(char))
		case char == '\b':
			result.WriteString(`\b`)
		case char == '\f':
			result.WriteString(`\f`)
		case char == '\n':
			result.WriteString(`\n`)
		case char == '\r':
			result.WriteString(`\r`)
		case char == '\t':
			result.WriteString(`\t`)
		case char < ' ' || char > '~'+1:
			for _, unit := range utf16.Encode([]rune{char}) {
				fmt.Fprintf(&result, `\u%04x`, unit)
			}
		default:
			result.WriteRune(char)
		}
	}
	result.WriteByte('"')

	return result.String()
}

// asJSON writes a value without turning <, > and & into escapes.
func asJSON(value any) (string, error) {
	var text bytes.Buffer
	encoder := json.NewEncoder(&text)
	encoder.SetEscapeHTML(false)
	if err := encoder.Encode(value); err != nil {
		return "", err
	}

	return strings.TrimSuffix(text.String(), "\n"), nil
}
