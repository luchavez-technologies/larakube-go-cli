package appspec

import (
	"strings"

	"go.yaml.in/yaml/v3"
)

// Step is one request sent to the app after it is installed or updated, such as making its first user.
type Step struct {
	Name, Method, Path, Component string
	// Port is 0 for the app's own.
	Port    int64
	Headers []Header
	// Body is kept as it was written, so its keys stay in order. It is nil when there is none.
	Body *yaml.Node
	Auth *Auth
	Skip *Skip
}

// Header is one header of a request.
type Header struct{ Name, Value string }

// Auth says which of the app's own logins a request uses.
type Auth struct{ Scheme, SecretKey, Username, Header string }

// Skip is a question asked first. The step is left out when the answer fits.
type Skip struct {
	Method, Path, JSONPath, Contains string
	Body, Equals                     *yaml.Node
	// Status is 0 when any will do.
	Status int64
}

func steps(list *yaml.Node) ([]Step, error) {
	if list == nil || list.Kind != yaml.SequenceNode {
		return nil, nil
	}

	var result []Step
	for _, node := range list.Content {
		if node.Kind != yaml.MappingNode {
			continue
		}
		value, err := Value(node)
		if err != nil {
			return nil, err
		}
		entry := Map(value)
		step := Step{
			Name: trimmed(entry["name"]), Method: strings.ToUpper(trimmed(entry["method"])), Path: trimmed(entry["path"]),
			Component: trimmed(entry["component"]), Body: child(node, "body"), Auth: auth(Map(entry["auth"])),
		}
		if step.Name == "" || step.Method == "" || step.Path == "" {
			continue
		}
		step.Port, _ = entry["port"].(int64)
		if headers := child(node, "headers"); headers != nil && headers.Kind == yaml.MappingNode {
			for i := 0; i+1 < len(headers.Content); i += 2 {
				name := headers.Content[i].Value
				step.Headers = append(step.Headers, Header{Name: name, Value: Text(Map(entry["headers"])[name])})
			}
		}
		step.Skip = skip(Map(entry["skip_when"]), child(node, "skip_when"))
		result = append(result, step)
	}

	return result, nil
}

func auth(entry map[string]any) *Auth {
	result := &Auth{
		Scheme: strings.ToLower(trimmed(entry["scheme"])), SecretKey: trimmed(entry["secret_key"]),
		Username: trimmed(entry["username"]), Header: trimmed(entry["header"]),
	}
	if result.Scheme == "" || result.SecretKey == "" {
		return nil
	}

	return result
}

func skip(entry map[string]any, node *yaml.Node) *Skip {
	result := &Skip{
		Method: strings.ToUpper(trimmed(entry["method"])), Path: trimmed(entry["path"]),
		JSONPath: trimmed(entry["json_path"]), Contains: String(entry["contains"]),
	}
	if result.Method == "" || result.Path == "" {
		return nil
	}
	result.Status, _ = entry["status"].(int64)
	result.Body, result.Equals = child(node, "body"), child(node, "equals")

	return result
}

// child is the value of a key, or nil when it is missing or empty.
func child(node *yaml.Node, key string) *yaml.Node {
	if node == nil || node.Kind != yaml.MappingNode {
		return nil
	}
	for i := 0; i+1 < len(node.Content); i += 2 {
		if node.Content[i].Value == key && node.Content[i+1].ShortTag() != "!!null" {
			return node.Content[i+1]
		}
	}

	return nil
}
