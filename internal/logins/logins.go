// Package logins makes the passwords, keys and tokens an app needs. It works on values only: reading and
// keeping them on a server is the caller's.
package logins

import (
	"fmt"
	"maps"
	"slices"
	"time"

	"github.com/luchavez-technologies/larakube-go-cli/internal/appspec"
)

const (
	defaultLength = 32
	shortest      = 8
)

// Make returns everything the app should have: what it has now, and what was missing. An app keeps each value
// it has, because its data may be locked with it. What is worked out from another value, such as a token
// signed with a key, is made again when that value is new.
//
// changed says whether there is anything to keep. No error ever holds a value.
func Make(spec *appspec.Spec, facts appspec.Facts, has map[string]string, now time.Time) (all map[string]string, changed bool, err error) {
	all = maps.Clone(has)
	if all == nil {
		all, changed = map[string]string{}, true
	}

	fresh := map[string]bool{}
	var derived []map[string]any
	for _, want := range spec.Secrets {
		name, kind := nameOf(want), kindOf(want)
		wanted, err := facts.Holds(appspec.String(want["when"]))
		if err != nil {
			return nil, false, fmt.Errorf("the login %q: %w", name, err)
		}
		if name == "" || !wanted {
			continue
		}
		if slices.Contains([]string{"argon2id", "jwks", "jwt"}, kind) {
			derived = append(derived, want)

			continue
		}
		mustBeComplex := kind == "password" && want["complex"] == true
		if keeps(want) && all[name] != "" && (!mustBeComplex || isComplex(all[name])) {
			continue
		}
		if all[name], err = generate(kind, want, now); err != nil {
			return nil, false, fmt.Errorf("make the login %q: %w", name, err)
		}
		fresh[name], changed = true, true
	}

	for _, want := range derived {
		name, from := nameOf(want), sources(want)
		if keeps(want) && all[name] != "" && !slices.ContainsFunc(from, func(source string) bool { return fresh[source] }) {
			continue
		}
		for _, source := range from {
			if all[source] == "" {
				return nil, false, fmt.Errorf("the login %q is made from %q, which the app doesn't have", name, source)
			}
		}
		if all[name], err = derive(want, all, now); err != nil {
			return nil, false, fmt.Errorf("make the login %q: %w", name, err)
		}
		fresh[name], changed = true, true
	}

	return all, changed && len(all) > 0, nil
}

func generate(kind string, want map[string]any, now time.Time) (string, error) {
	length := max(shortest, number(want["length"], defaultLength))
	switch kind {
	case "password":
		if want["complex"] == true {
			return complexText(length)
		}

		return randomText(length, letters)
	case "random_string":
		return randomText(length, letters)
	case "hex":
		return randomHex(length / 2)
	case "base64":
		return randomBase64(length)
	case "uuid":
		return randomUUID()
	case "rsa":
		return rsaKey()
	case "pkcs12":
		return certificateBundle(now)
	case "ec_keypair":
		return newSigningKey()
	case "prefixed_token":
		return prefixedToken(want)
	default:
		return "", fmt.Errorf("%q is not a kind of login LaraKube can make", kind)
	}
}

func derive(want map[string]any, all map[string]string, now time.Time) (string, error) {
	switch kindOf(want) {
	case "argon2id":
		return argonHash(all[appspec.Text(want["hash_of"])])
	case "jwks":
		return keySet(want, all)
	default:
		return token(want, all, now)
	}
}

// sources is the other logins that one is made from.
func sources(want map[string]any) []string {
	var names []string
	for _, key := range []string{"hash_of", "signed_with"} {
		if name := appspec.Text(want[key]); name != "" {
			names = append(names, name)
		}
	}
	for _, key := range []string{"keys", "symmetric"} {
		names = append(names, texts(want[key])...)
	}

	return names
}

func nameOf(want map[string]any) string {
	if want["name"] != nil {
		return appspec.Text(want["name"])
	}

	return appspec.Text(want["key"])
}

func kindOf(want map[string]any) string {
	if want["kind"] != nil {
		return appspec.Text(want["kind"])
	}

	return "password"
}

// keeps says whether a value the app has is used again, which it is unless the package says otherwise.
func keeps(want map[string]any) bool { return want["reuse_existing"] != false }

func number(value any, otherwise int) int {
	if given, ok := value.(int64); ok {
		return int(given)
	}

	return otherwise
}

func texts(value any) []string {
	list, ok := value.([]any)
	if !ok && value != nil {
		list = []any{value}
	}
	var result []string
	for _, item := range list {
		if text := appspec.Text(item); text != "" {
			result = append(result, text)
		}
	}

	return result
}
