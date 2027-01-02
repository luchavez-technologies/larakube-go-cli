package render

import (
	"fmt"
	"maps"
	"reflect"

	"github.com/luchavez-technologies/larakube-go-cli/internal/appspec"
)

// applyPatch changes an object from an earlier file, the one with the same kind and name.
func applyPatch(objects []Object, patch Object) error {
	kind, name := appspec.String(patch["kind"]), appspec.String(patch, "metadata", "name")
	object := find(objects, kind, name)
	if object == nil {
		return fmt.Errorf("there is no %s %q in an earlier file to change", kind, name)
	}
	merge(object, patch)

	return nil
}

func merge(base, patch map[string]any) {
	for key, value := range patch {
		existing, _ := base[key].([]any)
		list, _ := value.([]any)
		switch key {
		case "containers", "initContainers":
			base[key] = mergeList(existing, list, "name", merge)
		case "env":
			base[key] = mergeList(existing, list, "name", func(a, b map[string]any) { maps.Copy(a, b) })
		case "volumeMounts":
			base[key] = mergeList(existing, list, "mountPath", func(a, b map[string]any) { maps.Copy(a, b) })
		case "volumes":
			base[key] = mergeList(existing, list, "name", mergeDeep)
		case "envFrom":
			for _, source := range list {
				if !contains(existing, source) {
					existing = append(existing, source)
				}
			}
			base[key] = existing
		default:
			into, from := appspec.Map(base[key]), appspec.Map(value)
			if len(into) > 0 && len(from) > 0 {
				merge(into, from)
			} else {
				base[key] = value
			}
		}
	}
}

// mergeList changes the items that have the same name, and adds the others.
func mergeList(base, patch []any, name string, change func(a, b map[string]any)) []any {
	result := make([]any, 0, len(base)+len(patch))
	known := map[string]map[string]any{}
	for _, item := range base {
		if entry := appspec.Map(item); entry != nil {
			known[appspec.Text(entry[name])] = entry
			result = append(result, entry)
		}
	}
	for _, item := range patch {
		entry := appspec.Map(item)
		if entry == nil {
			continue
		}
		key := appspec.Text(entry[name])
		if existing, ok := known[key]; ok && key != "" {
			change(existing, entry)

			continue
		}
		known[key] = entry
		result = append(result, entry)
	}

	return result
}

// mergeDeep changes a volume. Lists inside it are changed item by item, by place.
func mergeDeep(base, patch map[string]any) {
	for key, value := range patch {
		base[key] = mergedValue(base[key], value)
	}
}

func mergedValue(base, patch any) any {
	switch patch := patch.(type) {
	case map[string]any:
		if into := appspec.Map(base); into != nil {
			mergeDeep(into, patch)

			return into
		}
	case []any:
		if into, ok := base.([]any); ok {
			for i, item := range patch {
				if i < len(into) {
					into[i] = mergedValue(into[i], item)
				} else {
					into = append(into, item)
				}
			}

			return into
		}
	}

	return patch
}

func contains(list []any, value any) bool {
	for _, item := range list {
		if reflect.DeepEqual(item, value) {
			return true
		}
	}

	return false
}
