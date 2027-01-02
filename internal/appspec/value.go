package appspec

import (
	"errors"
	"fmt"
	"maps"
	"regexp"
	"strconv"
	"strings"
	"time"

	"go.yaml.in/yaml/v3"
)

var leadingZero = regexp.MustCompile(`^[+-]?0[0-9_]+$`)

// Value turns a YAML node into plain data: map[string]any, []any, string, int64, float64, bool or nil.
// A number that starts with a zero stays text, as it was typed.
func Value(node *yaml.Node) (any, error) {
	switch node.Kind {
	case yaml.DocumentNode:
		return Value(node.Content[0])
	case yaml.AliasNode:
		return Value(node.Alias)
	case yaml.SequenceNode:
		list := make([]any, 0, len(node.Content))
		for _, item := range node.Content {
			value, err := Value(item)
			if err != nil {
				return nil, err
			}
			list = append(list, value)
		}

		return list, nil
	case yaml.MappingNode:
		return mapping(node)
	case yaml.ScalarNode:
		return scalar(node)
	default:
		return nil, errors.New("this part of the file can't be read")
	}
}

func mapping(node *yaml.Node) (any, error) {
	result, merged := map[string]any{}, map[string]any{}
	for i := 0; i+1 < len(node.Content); i += 2 {
		value, err := Value(node.Content[i+1])
		if err != nil {
			return nil, err
		}
		if node.Content[i].Tag == "!!merge" {
			from, ok := value.(map[string]any)
			if !ok {
				return nil, fmt.Errorf("line %d: only a mapping can be merged", node.Line)
			}
			maps.Copy(merged, from)

			continue
		}
		result[node.Content[i].Value] = value
	}
	maps.Copy(merged, result)

	return merged, nil
}

func scalar(node *yaml.Node) (any, error) {
	switch node.ShortTag() {
	case "!!null":
		return nil, nil //nolint:nilnil // An empty value is a value.
	case "!!bool":
		return strings.EqualFold(node.Value, "true"), nil
	case "!!int":
		if leadingZero.MatchString(node.Value) {
			return node.Value, nil
		}
		var number int64
		if err := node.Decode(&number); err != nil {
			return nil, fmt.Errorf("line %d: %w", node.Line, err)
		}

		return number, nil
	case "!!float":
		var number float64
		if err := node.Decode(&number); err != nil {
			return nil, fmt.Errorf("line %d: %w", node.Line, err)
		}

		return number, nil
	case "!!timestamp":
		var moment time.Time
		if err := node.Decode(&moment); err != nil {
			return nil, fmt.Errorf("line %d: %w", node.Line, err)
		}

		return moment.Unix(), nil
	default:
		return node.Value, nil
	}
}

// Text is a value as it is written into a manifest. Nothing is empty text.
func Text(value any) string {
	switch value := value.(type) {
	case nil:
		return ""
	case string:
		return value
	case bool:
		if value {
			return "true"
		}

		return "false"
	case float64:
		return strconv.FormatFloat(value, 'f', -1, 64)
	default:
		return fmt.Sprint(value)
	}
}

// Map is the mapping at a path inside a value, or nil when there is none.
func Map(value any, path ...string) map[string]any {
	result, _ := At(value, path...).(map[string]any)

	return result
}

// List is the list at a path inside a value, or nil when there is none.
func List(value any, path ...string) []any {
	result, _ := At(value, path...).([]any)

	return result
}

// String is the text at a path inside a value, or "" when it is missing or not text.
func String(value any, path ...string) string {
	result, _ := At(value, path...).(string)

	return result
}

// At is what a path inside a value leads to, or nil.
func At(value any, path ...string) any {
	for _, key := range path {
		inside, ok := value.(map[string]any)
		if !ok {
			return nil
		}
		value = inside[key]
	}

	return value
}
