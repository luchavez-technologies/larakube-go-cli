// Package releases gets an app's package from LaraKube Cloud and makes sure that it is what was signed. Nothing of
// a package is used before its signature, its app, its version and each of its files are right.
package releases

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strings"
)

const (
	// Cloud is where the store is.
	Cloud = "https://cloud.larakube.app"

	// Far more than a package has.
	longestAnswer = 20 << 20
)

var (
	validName    = regexp.MustCompile(`^[a-z0-9][a-z0-9-]*$`)
	validVersion = regexp.MustCompile(`^\d+\.\d+\.\d+$`)
	validFile    = regexp.MustCompile(`^(app\.yaml|manifests/[a-z0-9][a-z0-9_./-]*\.yaml)$`)
)

// What a person can do something about.
var (
	ErrNeedsPlan = errors.New("this app needs a LaraKube Cloud plan")
	ErrNotSigned = errors.New("the package is not one that LaraKube Cloud signed, so it was not used")
)

// Store is a LaraKube Cloud and the keys it signs with, by their names. A team's own releases have keys apart, so
// one can't pass for a release that staff looked at.
type Store struct {
	URL            string
	HTTP           *http.Client
	Keys, TeamKeys map[string]string
}

// Production is the store everyone uses. A key that is no longer used is taken out here, and not only revoked.
func Production(client *http.Client) Store {
	return Store{
		URL: Cloud, HTTP: client,
		Keys:     map[string]string{"production-2026-12-11": "hyZUuTs0Q7YzdwMckl7X+ITiPQvLX01B0gYACDY3jaI="},
		TeamKeys: map[string]string{"production-team-2026-12-20": "wkaC+OCrvDphOZ0aIY4yxh2JY+HrnElbQGs7Dk+t8Q0="},
	}
}

// Package is one version of an app and its files, by their paths.
type Package struct {
	Version string
	Files   map[string]string
}

// answer is what LaraKube Cloud sends. The manifest stays as it came, because that is what was signed.
type answer struct {
	Manifest  json.RawMessage
	Signature string
	KeyID     string `json:"key_id"`
	Files     []struct{ Path, Content string }
}

type manifest struct {
	App, Version string
	Team         *string
	Files        map[string]string
}

// Get downloads a version of a store app, or its newest when version is empty.
func (s Store) Get(ctx context.Context, app, version string) (*Package, error) {
	if !validName.MatchString(app) {
		return nil, fmt.Errorf("%q can't be the name of an app", app)
	}
	query := url.Values{"engine": {"default"}, "contracts[0]": {"1"}}
	which := version
	if version == "" {
		which = "latest"
		query.Set("format", "app-yaml")
	} else if !validVersion.MatchString(version) {
		return nil, fmt.Errorf("%q can't be a version of an app", version)
	}

	raw, err := s.ask(ctx, "/api/v1/apps/"+app+"/releases/"+which+"?"+query.Encode())
	if err != nil {
		return nil, fmt.Errorf("download %s: %w", app, err)
	}
	found, err := s.open(ctx, raw, app, nil, s.Keys)
	if err != nil {
		return nil, fmt.Errorf("download %s: %w", app, err)
	}
	if version != "" && found.Version != version {
		return nil, fmt.Errorf("download %s: asked for %s and got %s", app, version, found.Version)
	}

	return found, nil
}

// OpenTeam checks a release that a team built itself and LaraKube Cloud handed over for one install. It is good
// for that team only.
func (s Store) OpenTeam(ctx context.Context, raw []byte, app, team string) (*Package, error) {
	if team == "" {
		return nil, errors.New("a team's release needs the team that installs it")
	}
	found, err := s.open(ctx, raw, app, &team, s.TeamKeys)
	if err != nil {
		return nil, fmt.Errorf("open the team's release of %s: %w", app, err)
	}

	return found, nil
}

func (s Store) open(ctx context.Context, raw []byte, app string, team *string, keys map[string]string) (*Package, error) {
	var got answer
	if err := json.Unmarshal(raw, &got); err != nil {
		return nil, fmt.Errorf("read the release: %w", err)
	}
	if err := s.checkSignature(ctx, got, keys); err != nil {
		return nil, err
	}

	var signed manifest
	if err := json.Unmarshal(got.Manifest, &signed); err != nil {
		return nil, fmt.Errorf("read what was signed: %w", err)
	}
	switch {
	case signed.App != app:
		return nil, fmt.Errorf("%w: it is %s", ErrNotSigned, signed.App)
	case team == nil && signed.Team != nil:
		return nil, errors.New("it belongs to one team, so it can't come from the store")
	case team != nil && (signed.Team == nil || *signed.Team != *team):
		return nil, errors.New("it was made for another team")
	case !validVersion.MatchString(signed.Version):
		return nil, fmt.Errorf("%q can't be a version of an app", signed.Version)
	case signed.Files["app.yaml"] == "":
		return nil, errors.New("it has no app.yaml")
	}

	files := map[string]string{}
	for _, file := range got.Files {
		sum := sha256.Sum256([]byte(file.Content))
		if !validFile.MatchString(file.Path) || strings.Contains(file.Path, "..") || signed.Files[file.Path] != "sha256:"+hex.EncodeToString(sum[:]) {
			return nil, fmt.Errorf("%w: %s is another file", ErrNotSigned, file.Path)
		}
		files[file.Path] = file.Content
	}
	if len(files) != len(signed.Files) {
		return nil, fmt.Errorf("%w: %d of its %d files came", ErrNotSigned, len(files), len(signed.Files))
	}

	return &Package{signed.Version, files}, nil
}

func (s Store) checkSignature(ctx context.Context, got answer, keys map[string]string) error {
	key, err := base64.StdEncoding.DecodeString(keys[got.KeyID])
	if err != nil || len(key) != ed25519.PublicKeySize {
		return fmt.Errorf("%w: its key is %q", ErrNotSigned, got.KeyID)
	}
	signature, err := base64.StdEncoding.DecodeString(got.Signature)
	if err != nil {
		return ErrNotSigned
	}
	message, err := canonical(got.Manifest)
	if err != nil {
		return fmt.Errorf("read what was signed: %w", err)
	}
	if !ed25519.Verify(key, message, signature) {
		return ErrNotSigned
	}

	// Without an answer there is no telling whether the key is still good, so that stops it too.
	raw, err := s.ask(ctx, "/api/v1/signing-keys")
	if err != nil {
		return fmt.Errorf("check that the key is still in use: %w", err)
	}
	var list struct {
		Keys []struct {
			ID      string  `json:"key_id"`
			Revoked *string `json:"revoked_at"`
		}
	}
	if err := json.Unmarshal(raw, &list); err != nil {
		return fmt.Errorf("check that the key is still in use: %w", err)
	}
	for _, one := range list.Keys {
		if one.ID == got.KeyID && one.Revoked == nil {
			return nil
		}
	}

	return fmt.Errorf("%w: its key %q is no longer in use", ErrNotSigned, got.KeyID)
}

func (s Store) ask(ctx context.Context, path string) ([]byte, error) {
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, strings.TrimSuffix(s.URL, "/")+path, nil)
	if err != nil {
		return nil, err
	}
	request.Header.Set("Accept", "application/json")
	response, err := s.HTTP.Do(request)
	if err != nil {
		return nil, err
	}
	defer func() { _ = response.Body.Close() }()
	raw, err := io.ReadAll(io.LimitReader(response.Body, longestAnswer))
	if err != nil {
		return nil, err
	}
	if response.StatusCode == http.StatusPaymentRequired {
		return nil, ErrNeedsPlan
	}
	if response.StatusCode != http.StatusOK {
		var said struct{ Message string }
		if json.Unmarshal(raw, &said) == nil && said.Message != "" {
			return nil, errors.New(said.Message)
		}

		return nil, fmt.Errorf("LaraKube Cloud answered %s", response.Status)
	}

	return raw, nil
}

// canonical writes JSON the one way LaraKube Cloud signs it: no spaces, and the keys in order.
func canonical(raw []byte) ([]byte, error) {
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.UseNumber()
	var value any
	if err := decoder.Decode(&value); err != nil {
		return nil, err
	}
	value, err := asPHP(value)
	if err != nil {
		return nil, err
	}
	var text bytes.Buffer
	encoder := json.NewEncoder(&text)
	encoder.SetEscapeHTML(false)
	if err := encoder.Encode(value); err != nil {
		return nil, err
	}

	return bytes.TrimSuffix(text.Bytes(), []byte("\n")), nil
}

// asPHP does what LaraKube Cloud's PHP does to the manifest before it signs: it can't tell an empty mapping from
// an empty list, and refuses fractions.
func asPHP(value any) (any, error) {
	var err error
	switch value := value.(type) {
	case json.Number:
		if strings.ContainsAny(value.String(), ".eE") {
			return nil, errors.New("a fraction can't be signed")
		}
	case []any:
		for i := range value {
			if value[i], err = asPHP(value[i]); err != nil {
				return nil, err
			}
		}
	case map[string]any:
		if len(value) == 0 {
			return []any{}, nil
		}
		for key := range value {
			if value[key], err = asPHP(value[key]); err != nil {
				return nil, err
			}
		}
	}

	return value, nil
}
