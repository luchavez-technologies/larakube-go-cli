package logins

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"strings"
	"time"

	"github.com/luchavez-technologies/larakube-go-cli/internal/appspec"
)

const (
	half          = 32 // Bytes in each number of a P-256 key or signature.
	day           = 24 * time.Hour
	fiveYears     = 1825
	ellipticCurve = "EC"
)

var errNotASigningKey = errors.New("what it is signed with is not a signing key")

// signingKey is a P-256 private key as a JSON Web Key.
type signingKey struct {
	Type  string `json:"kty"`
	Curve string `json:"crv"`
	X     string `json:"x"`
	Y     string `json:"y"`
	D     string `json:"d"`
	ID    string `json:"kid"`
}

func newSigningKey() (string, error) {
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return "", err
	}
	private, err := key.Bytes()
	if err != nil {
		return "", err
	}
	public, err := key.PublicKey.Bytes()
	if err != nil {
		return "", err
	}
	id, err := randomUUID()
	if err != nil {
		return "", err
	}
	// The public key is a byte that says how it is written, then x and y.
	raw, err := json.Marshal(signingKey{ellipticCurve, "P-256", encode(public[1 : 1+half]), encode(public[1+half:]), encode(private), id})

	return string(raw), err
}

func readSigningKey(text string) (signingKey, error) {
	var key signingKey
	if err := json.Unmarshal([]byte(text), &key); err != nil || key.Type != ellipticCurve || key.D == "" {
		return signingKey{}, errNotASigningKey
	}

	return key, nil
}

// keySet lists the keys that tokens can be checked with. A private one can also sign.
func keySet(want map[string]any, all map[string]string) (string, error) {
	private := want["private"] == true
	keys := []map[string]any{}
	for _, name := range texts(want["keys"]) {
		key, err := readSigningKey(all[name])
		if err != nil {
			return "", err
		}
		entry := map[string]any{
			"kty": key.Type, "kid": key.ID, "use": "sig", "key_ops": []string{"verify"}, "alg": "ES256", "ext": true,
			"crv": key.Curve, "x": key.X, "y": key.Y,
		}
		if private {
			entry["d"], entry["key_ops"] = key.D, []string{"sign", "verify"}
		}
		keys = append(keys, entry)
	}
	for _, name := range texts(want["symmetric"]) {
		keys = append(keys, map[string]any{"kty": "oct", "k": encode([]byte(all[name])), "alg": "HS256"})
	}

	var set any = map[string]any{"keys": keys}
	if want["shape"] == "list" {
		set = keys
	}
	raw, err := json.Marshal(set)

	return string(raw), err
}

// token is a JSON Web Token with the package's claims, signed with one of the app's other logins.
func token(want map[string]any, all map[string]string, now time.Time) (string, error) {
	claims := maps.Clone(appspec.Map(want["claims"]))
	if claims == nil {
		claims = map[string]any{}
	}
	claims["iat"] = now.Unix()
	claims["exp"] = now.Add(time.Duration(number(want["ttl_days"], fiveYears)) * day).Unix()

	signer := all[appspec.Text(want["signed_with"])]
	if !strings.EqualFold(appspec.Text(want["alg"]), "ES256") {
		text, err := unsigned(map[string]any{"alg": "HS256", "typ": "JWT"}, claims)
		if err != nil {
			return "", err
		}
		mac := hmac.New(sha256.New, []byte(signer))
		mac.Write([]byte(text))

		return text + "." + encode(mac.Sum(nil)), nil
	}

	key, err := readSigningKey(signer)
	if err != nil {
		return "", err
	}
	secret, err := base64.RawURLEncoding.DecodeString(key.D)
	if err != nil {
		return "", errNotASigningKey
	}
	private, err := ecdsa.ParseRawPrivateKey(elliptic.P256(), secret)
	if err != nil {
		return "", errNotASigningKey
	}
	text, err := unsigned(map[string]any{"alg": "ES256", "typ": "JWT", "kid": key.ID}, claims)
	if err != nil {
		return "", err
	}
	hash := sha256.Sum256([]byte(text))
	r, s, err := ecdsa.Sign(rand.Reader, private, hash[:])
	if err != nil {
		return "", fmt.Errorf("sign: %w", err)
	}
	signature := make([]byte, 2*half)
	r.FillBytes(signature[:half])
	s.FillBytes(signature[half:])

	return text + "." + encode(signature), nil
}

func unsigned(header, claims map[string]any) (string, error) {
	first, err := json.Marshal(header)
	if err != nil {
		return "", err
	}
	second, err := json.Marshal(claims)

	return encode(first) + "." + encode(second), err
}

func encode(raw []byte) string { return base64.RawURLEncoding.EncodeToString(raw) }
