package logins

import (
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/base64"
	"encoding/hex"
	"encoding/pem"
	"fmt"
	"math/big"
	"strings"
	"time"

	"github.com/google/uuid"
	"golang.org/x/crypto/argon2"
	"software.sslmate.com/src/go-pkcs12"

	"github.com/luchavez-technologies/larakube-go-cli/internal/appspec"
)

const (
	// In a complex password, letters and digits that look alike are left out of the ones always present.
	upper   = "ABCDEFGHJKLMNPQRSTUVWXYZ"
	lower   = "abcdefghijkmnpqrstuvwxyz"
	digits  = "23456789"
	signs   = "!@#%^&*+-"
	letters = "ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789"

	rsaBits  = 2048
	tenYears = 3650 * 24 * time.Hour
)

func randomText(length int, from string) (string, error) {
	text := make([]byte, length)
	for i := range text {
		at, err := below(len(from))
		if err != nil {
			return "", err
		}
		text[i] = from[at]
	}

	return string(text), nil
}

// complexText has at least one capital, one small letter, one digit and one sign, in no fixed place.
func complexText(length int) (string, error) {
	var text []byte
	for _, set := range []string{upper, lower, digits, signs} {
		one, err := randomText(1, set)
		if err != nil {
			return "", err
		}
		text = append(text, one...)
	}
	rest, err := randomText(length-len(text), letters)
	if err != nil {
		return "", err
	}
	text = append(text, rest...)
	for i := len(text) - 1; i > 0; i-- {
		at, err := below(i + 1)
		if err != nil {
			return "", err
		}
		text[i], text[at] = text[at], text[i]
	}

	return string(text), nil
}

func isComplex(text string) bool {
	has := func(in func(char rune) bool) bool { return strings.ContainsFunc(text, in) }
	between := func(from, to rune) func(rune) bool {
		return func(char rune) bool { return char >= from && char <= to }
	}
	isUpper, isLower, isDigit := between('A', 'Z'), between('a', 'z'), between('0', '9')

	return len(text) >= shortest && has(isUpper) && has(isLower) && has(isDigit) &&
		has(func(char rune) bool { return !isUpper(char) && !isLower(char) && !isDigit(char) })
}

func randomHex(size int) (string, error) {
	raw, err := randomBytes(size)

	return hex.EncodeToString(raw), err
}

func randomBase64(size int) (string, error) {
	raw, err := randomBytes(size)

	return base64.StdEncoding.EncodeToString(raw), err
}

func randomUUID() (string, error) {
	id, err := uuid.NewRandom()

	return id.String(), err
}

// prefixedToken is a prefix and random characters. With a salt it ends in a checksum, so the app can tell a
// mistyped token without looking it up.
func prefixedToken(want map[string]any) (string, error) {
	length := max(shortest, number(want["length"], 22))
	raw, err := randomBytes(length)
	if err != nil {
		return "", err
	}
	value := appspec.Text(want["prefix"]) + base64.RawURLEncoding.EncodeToString(raw)[:length]
	salt := appspec.String(want["checksum_salt"])
	if salt == "" {
		return value, nil
	}
	check := sha256.Sum256([]byte(salt + "|" + value))
	text := base64.RawURLEncoding.EncodeToString(check[:])

	return value + "_" + text[:min(len(text), max(4, number(want["checksum_length"], 8)))], nil
}

// argonHash is the PHC text form, with the settings PHP uses by default.
func argonHash(password string) (string, error) {
	const memory, passes, threads, size = 64 * 1024, 4, 1, 32
	salt, err := randomBytes(16)
	if err != nil {
		return "", err
	}
	hash := argon2.IDKey([]byte(password), salt, passes, memory, threads, size)

	return fmt.Sprintf("$argon2id$v=%d$m=%d,t=%d,p=%d$%s$%s", argon2.Version, memory, passes, threads,
		base64.RawStdEncoding.EncodeToString(salt), base64.RawStdEncoding.EncodeToString(hash)), nil
}

func rsaKey() (string, error) {
	key, err := rsa.GenerateKey(rand.Reader, rsaBits)
	if err != nil {
		return "", err
	}
	raw, err := x509.MarshalPKCS8PrivateKey(key)
	if err != nil {
		return "", err
	}

	return string(pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: raw})), nil
}

// certificateBundle is a key with a certificate it signed itself, for apps that sign documents.
func certificateBundle(now time.Time) (string, error) {
	key, err := rsa.GenerateKey(rand.Reader, rsaBits)
	if err != nil {
		return "", err
	}
	template := &x509.Certificate{
		SerialNumber: big.NewInt(now.UnixNano()), Subject: pkix.Name{CommonName: "larakube.local"},
		NotBefore: now, NotAfter: now.Add(tenYears),
	}
	raw, err := x509.CreateCertificate(rand.Reader, template, template, &key.PublicKey, key)
	if err != nil {
		return "", err
	}
	certificate, err := x509.ParseCertificate(raw)
	if err != nil {
		return "", err
	}
	bundle, err := pkcs12.Modern.Encode(key, certificate, nil, "")

	return base64.StdEncoding.EncodeToString(bundle), err
}

func randomBytes(size int) ([]byte, error) {
	raw := make([]byte, size)
	_, err := rand.Read(raw)

	return raw, err
}

func below(limit int) (int64, error) {
	number, err := rand.Int(rand.Reader, big.NewInt(int64(limit)))
	if err != nil {
		return 0, err
	}

	return number.Int64(), nil
}
