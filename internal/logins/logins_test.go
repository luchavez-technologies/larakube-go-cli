package logins_test

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"maps"
	"math/big"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"software.sslmate.com/src/go-pkcs12"

	"github.com/luchavez-technologies/larakube-go-cli/internal/appspec"
	"github.com/luchavez-technologies/larakube-go-cli/internal/logins"
)

const everyKind = `slug: web
secrets:
  - {name: plain}
  - {name: short, kind: password, length: 3}
  - {name: strong, kind: password, complex: true, length: 20}
  - {key: by-key, kind: random_string, length: 40}
  - {name: hex, kind: hex, length: 64}
  - {name: base64, kind: base64, length: 32}
  - {name: uuid, kind: uuid}
  - {name: rsa, kind: rsa}
  - {name: bundle, kind: pkcs12}
  - {name: early-token, kind: jwt, signed_with: hex, claims: {role: early}, ttl_days: 2}
  - {name: signer, kind: ec_keypair}
  - {name: plain-token, kind: prefixed_token, prefix: API}
  - {name: checked-token, kind: prefixed_token, prefix: key_, length: 30, checksum_salt: salt, checksum_length: 6}
  - {name: hashed, kind: argon2id, hash_of: plain}
  - {name: public, kind: jwks, keys: [signer], symmetric: [hex]}
  - {name: private, kind: jwks, keys: [signer], private: true, shape: list}
  - {name: token, kind: jwt, alg: ES256, signed_with: signer, claims: {role: late}}
  - {name: unwanted, when: inputs.extra}
`

func now() time.Time { return time.Unix(1_800_000_000, 0) }

func TestMakesEveryKind(t *testing.T) {
	t.Parallel()
	all, changed := logIns(t, everyKind, nil, nil)
	if !changed {
		t.Error("changed = false, want true")
	}
	if len(all) != 17 || all["unwanted"] != "" {
		t.Errorf("made %d logins, want the 17 the app asks for", len(all))
	}
	for name, pattern := range map[string]string{
		"plain": `^[A-Za-z0-9]{32}$`, "short": `^[A-Za-z0-9]{8}$`, "strong": `^.{20}$`, "by-key": `^[A-Za-z0-9]{40}$`,
		"hex": `^[0-9a-f]{64}$`, "base64": `^[A-Za-z0-9+/]{43}=$`, "uuid": `^[0-9a-f]{8}-[0-9a-f]{4}-4[0-9a-f]{3}-[89ab][0-9a-f]{3}-[0-9a-f]{12}$`,
		"rsa": `^-----BEGIN PRIVATE KEY-----\n`, "plain-token": `^API[\w-]{22}$`, "checked-token": `^key_[\w-]{30}_[\w-]{6}$`,
		"hashed": `^\$argon2id\$v=19\$m=65536,t=4,p=1\$[A-Za-z0-9+/]{22}\$[A-Za-z0-9+/]{43}$`,
	} {
		if !regexp.MustCompile(pattern).MatchString(all[name]) {
			t.Errorf("%s doesn't look like %s", name, pattern)
		}
	}
	for _, set := range []string{"ABCDEFGHJKLMNPQRSTUVWXYZ", "abcdefghijkmnpqrstuvwxyz", "23456789", "!@#%^&*+-"} {
		if !strings.ContainsAny(all["strong"], set) {
			t.Errorf("the strong password has none of %s", set)
		}
	}

	token, _ := strings.CutSuffix(all["checked-token"], all["checked-token"][len(all["checked-token"])-7:])
	check := sha256.Sum256([]byte("salt|" + token))
	if want := token + "_" + base64.RawURLEncoding.EncodeToString(check[:])[:6]; all["checked-token"] != want {
		t.Error("the checksum of the token is wrong")
	}

	bundle, err := base64.StdEncoding.DecodeString(all["bundle"])
	if err != nil {
		t.Fatal(err)
	}
	if _, certificate, err := pkcs12.Decode(bundle, ""); err != nil || certificate.Subject.CommonName != "larakube.local" || !certificate.NotAfter.After(now().AddDate(9, 0, 0)) {
		t.Errorf("the certificate bundle can't be used: %v", err)
	}
}

func TestTokensAreSigned(t *testing.T) {
	t.Parallel()
	all, _ := logIns(t, everyKind, nil, nil)

	text, signature, claims := open(t, all["early-token"])
	mac := hmac.New(sha256.New, []byte(all["hex"]))
	mac.Write([]byte(text))
	if !hmac.Equal(signature, mac.Sum(nil)) {
		t.Error("the HS256 signature is wrong")
	}
	if claims["role"] != "early" || claims["iat"] != 1.8e9 || claims["exp"] != 1.8e9+2*86400 {
		t.Errorf("claims = %v", claims)
	}

	var public struct{ Keys []map[string]any }
	var private []map[string]any
	if err := json.Unmarshal([]byte(all["public"]), &public); err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal([]byte(all["private"]), &private); err != nil {
		t.Fatal(err)
	}
	if len(public.Keys) != 2 || public.Keys[0]["d"] != nil || len(private) != 1 || private[0]["d"] == nil {
		t.Fatal("only the private set may hold the private half of the key")
	}
	if public.Keys[1]["k"] != base64.RawURLEncoding.EncodeToString([]byte(all["hex"])) {
		t.Error("the shared secret in the set is not the app's")
	}

	text, signature, claims = open(t, all["token"])
	point := []byte{4}
	for _, half := range []string{"x", "y"} {
		raw, err := base64.RawURLEncoding.DecodeString(appspec.String(public.Keys[0][half]))
		if err != nil {
			t.Fatal(err)
		}
		point = append(point, raw...)
	}
	key, err := ecdsa.ParseUncompressedPublicKey(elliptic.P256(), point)
	if err != nil {
		t.Fatal(err)
	}
	hash := sha256.Sum256([]byte(text))
	if len(signature) != 64 || !ecdsa.Verify(key, hash[:], new(big.Int).SetBytes(signature[:32]), new(big.Int).SetBytes(signature[32:])) {
		t.Error("the ES256 signature is wrong")
	}
	if claims["exp"] != 1.8e9+1825*86400 {
		t.Errorf("exp = %v, want five years on", claims["exp"])
	}
}

func TestKeepsWhatTheAppHas(t *testing.T) {
	t.Parallel()
	first, _ := logIns(t, everyKind, nil, nil)
	first["added-by-hand"] = "x"

	t.Run("nothing is missing", func(t *testing.T) {
		t.Parallel()
		again, changed := logIns(t, everyKind, nil, first)
		if changed || !maps.Equal(again, first) {
			t.Errorf("changed = %v, want everything as it was", changed)
		}
	})
	t.Run("a lost key renews only what was made from it", func(t *testing.T) {
		t.Parallel()
		has := maps.Clone(first)
		delete(has, "signer")
		again, changed := logIns(t, everyKind, nil, has)
		for name := range first {
			renewed := again[name] != first[name]
			if want := name == "signer" || name == "public" || name == "private" || name == "token"; renewed != want {
				t.Errorf("%s: renewed = %v, want %v", name, renewed, want)
			}
		}
		if !changed {
			t.Error("changed = false, want true")
		}
		if has["signer"] != "" {
			t.Error("the caller's own values were changed")
		}
	})
	t.Run("a new question adds its login", func(t *testing.T) {
		t.Parallel()
		again, changed := logIns(t, everyKind, map[string]any{"extra": true}, first)
		if !changed || again["unwanted"] == "" || again["plain"] != first["plain"] {
			t.Error("want one new login and the rest as it was")
		}
	})
	t.Run("a weak password where a strong one is asked for", func(t *testing.T) {
		t.Parallel()
		has := maps.Clone(first)
		has["strong"] = "alllowercase"
		again, _ := logIns(t, everyKind, nil, has)
		if again["strong"] == "alllowercase" {
			t.Error("the weak password was kept")
		}
	})
	t.Run("one the package always makes again", func(t *testing.T) {
		t.Parallel()
		again, changed := logIns(t, "slug: web\nsecrets: [{name: plain, reuse_existing: false}]", nil, first)
		if !changed || again["plain"] == first["plain"] {
			t.Error("the old value was kept")
		}
	})
}

func TestAnAppWithoutLoginsHasNothingToKeep(t *testing.T) {
	t.Parallel()
	if all, changed := logIns(t, "slug: web", nil, nil); changed || len(all) != 0 {
		t.Errorf("changed = %v with %d logins, want nothing", changed, len(all))
	}
}

func TestMistakesNeverShowAValue(t *testing.T) {
	t.Parallel()
	for name, test := range map[string]struct{ secrets, want string }{
		"an unknown kind":              {"{name: a, kind: magic}", "magic"},
		"made from nothing":            {"{name: a, kind: argon2id, hash_of: gone}", "gone"},
		"signed with a plain password": {"{name: a, kind: jwt, alg: ES256, signed_with: old}", "not a signing key"},
		"a set of plain passwords":     {"{name: a, kind: jwks, keys: [old]}", "not a signing key"},
		"a wrong condition":            {"{name: a, when: nonsense}", "nonsense"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			_, _, err := logins.Make(read(t, "slug: web\nsecrets: ["+test.secrets+"]"), appspec.Facts{}, map[string]string{"old": "hunter2"}, now())
			if err == nil || !strings.Contains(err.Error(), test.want) || strings.Contains(err.Error(), "hunter2") {
				t.Errorf("err = %v, want it to mention %q and no value", err, test.want)
			}
		})
	}
}

func logIns(t *testing.T, app string, inputs map[string]any, has map[string]string) (map[string]string, bool) {
	t.Helper()
	all, changed, err := logins.Make(read(t, app), appspec.Facts{Inputs: inputs}, has, now())
	if err != nil {
		t.Fatal(err)
	}

	return all, changed
}

func read(t *testing.T, app string) *appspec.Spec {
	t.Helper()
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "app.yaml"), []byte(app), 0o600); err != nil {
		t.Fatal(err)
	}
	spec, err := appspec.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = spec.Close() })

	return spec
}

func open(t *testing.T, token string) (signed string, signature []byte, claims map[string]any) {
	t.Helper()
	parts := strings.Split(token, ".")
	if len(parts) != 3 {
		t.Fatalf("a token has %d parts, want 3", len(parts))
	}
	raw, err := base64.RawURLEncoding.DecodeString(parts[1])
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(raw, &claims); err != nil {
		t.Fatal(err)
	}
	if signature, err = base64.RawURLEncoding.DecodeString(parts[2]); err != nil {
		t.Fatal(err)
	}

	return parts[0] + "." + parts[1], signature, claims
}
