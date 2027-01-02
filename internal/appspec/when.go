package appspec

import (
	"fmt"
	"regexp"
	"strconv"
	"strings"
)

var (
	comparison = regexp.MustCompile(`^(inputs|cluster|requires)\.([A-Za-z0-9_.-]+)\s*(==|!=)\s*(.+)$`)
	operand    = regexp.MustCompile(`^(inputs|cluster|requires)\.([A-Za-z0-9_.-]+)$`)
	number     = regexp.MustCompile(`^-?\d+(?:\.\d+)?$`)
	quoted     = regexp.MustCompile(`^(?:'((?:[^'\\]|\\.)*)'|"((?:[^"\\]|\\.)*)")$`)
	escaped    = regexp.MustCompile(`\\(.)`)
)

// Facts is what a condition can ask about: the owner's answers, the server, and what it gave the app.
type Facts struct {
	Inputs, Cluster, Requires map[string]any
}

// Holds says whether a `when:` condition is true. It knows only `&&`, `!`, `==` and `!=`, so a package
// can't run anything through one. An empty condition always holds.
func (f Facts) Holds(condition string) (bool, error) {
	if strings.TrimSpace(condition) == "" {
		return true, nil
	}
	clauses, err := split(condition)
	if err != nil {
		return false, err
	}

	// Every clause is read, so a mistake in a later one is found even when an earlier one is false.
	all := true
	for _, clause := range clauses {
		holds, err := f.clause(strings.TrimSpace(clause))
		if err != nil {
			return false, err
		}
		all = all && holds
	}

	return all, nil
}

func (f Facts) clause(clause string) (bool, error) {
	if strings.ContainsAny(clause, "()") {
		return false, fmt.Errorf("the condition %q can't have parentheses", clause)
	}
	if found := comparison.FindStringSubmatch(clause); found != nil {
		equal, err := equals(f.fact(found[1], found[2]), strings.TrimSpace(found[4]))
		if err != nil {
			return false, fmt.Errorf("the condition %q: %w", clause, err)
		}

		return equal == (found[3] == "=="), nil
	}
	found := operand.FindStringSubmatch(strings.TrimLeft(clause, "! \t"))
	if found == nil {
		return false, fmt.Errorf("the condition %q is not one LaraKube understands", clause)
	}

	return truthy(f.fact(found[1], found[2])) != strings.HasPrefix(clause, "!"), nil
}

func (f Facts) fact(about, path string) any {
	source := f.Inputs
	switch about {
	case "cluster":
		source = f.Cluster
	case "requires":
		source = f.Requires
	}
	if value, ok := source[path]; ok {
		return value
	}

	return At(source, strings.Split(path, ".")...)
}

func equals(actual any, literal string) (bool, error) {
	if text := quoted.FindStringSubmatch(literal); text != nil {
		if actual == nil {
			return false, nil
		}
		// A switch compared with text is never the word for it: a package must write == true.
		if on, ok := actual.(bool); ok {
			return escaped.ReplaceAllString(text[1]+text[2], "$1") == map[bool]string{true: "1", false: ""}[on], nil
		}

		return Text(actual) == escaped.ReplaceAllString(text[1]+text[2], "$1"), nil
	}

	switch {
	case literal == "null":
		return actual == nil, nil
	case literal == "true" || literal == "false":
		return actual != nil && truthy(actual) == (literal == "true"), nil
	case number.MatchString(literal):
		want, err := strconv.ParseFloat(literal, 64)
		if err != nil {
			return false, err
		}
		if _, ok := actual.(bool); ok || actual == nil {
			return false, nil
		}
		got, err := strconv.ParseFloat(strings.TrimSpace(Text(actual)), 64)

		return err == nil && got == want, nil
	default:
		return false, fmt.Errorf("%s is not text in quotes, a number, true, false or null", literal)
	}
}

func truthy(value any) bool {
	switch value := value.(type) {
	case nil:
		return false
	case bool:
		return value
	case string:
		return value != "" && value != "0" && !strings.EqualFold(value, "false")
	case int64:
		return value != 0
	case float64:
		return value != 0
	case []any:
		return len(value) > 0
	case map[string]any:
		return len(value) > 0
	default:
		return true
	}
}

// split cuts a condition at each `&&` that is not inside quotes.
func split(condition string) ([]string, error) {
	var clauses []string
	var quote byte
	start := 0
	for i := 0; i < len(condition); i++ {
		switch char := condition[i]; {
		case quote != 0 && char == '\\':
			i++
		case quote != 0:
			if char == quote {
				quote = 0
			}
		case char == '\'' || char == '"':
			quote = char
		case strings.HasPrefix(condition[i:], "||"):
			return nil, fmt.Errorf("the condition %q can't use ||", condition)
		case strings.HasPrefix(condition[i:], "&&"):
			clauses = append(clauses, condition[start:i])
			i++
			start = i + 1
		}
	}
	if quote != 0 {
		return nil, fmt.Errorf("the condition %q has text without a closing quote", condition)
	}
	clauses = append(clauses, condition[start:])
	for _, clause := range clauses {
		if strings.TrimSpace(clause) == "" {
			return nil, fmt.Errorf("the condition %q has nothing on one side of &&", condition)
		}
	}

	return clauses, nil
}
