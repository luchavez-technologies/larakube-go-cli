// Package vault writes to the OpenBao a server has for its own secrets.
package vault

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes"

	"github.com/luchavez-technologies/larakube-go-cli/internal/registry"
)

// Where the vault is. The PHP LaraKube CLI relies on these names too. A vault someone runs elsewhere, such as
// in a rented space, is their own app and not the server's.
const (
	appName   = "openbao"
	namespace = "larakube-secrets"
	port      = "8200"
	tokenKey  = "root-token"
	unlockKey = "unseal-key"
	// folder is where the PHP LaraKube CLI keeps what belongs to apps.
	folder = "production"
)

// Vault is a server's vault, ready to be written to.
type Vault struct {
	client  kubernetes.Interface
	service string
	token   string
	// unlock opens it after a restart.
	unlock string
}

// Open finds the server's vault. It is nil when the server has none, or one that was never set up.
func Open(ctx context.Context, client kubernetes.Interface) (*Vault, error) {
	apps, err := registry.List(ctx, client, namespace)
	if err != nil {
		return nil, err
	}

	for _, app := range apps {
		if app.Name != appName {
			continue
		}
		keys, err := ownKeys(ctx, client, app.Instance)
		if err != nil || len(keys[tokenKey]) == 0 {
			return nil, err
		}

		return &Vault{client, named(appName, app.Instance), string(keys[tokenKey]), string(keys[unlockKey])}, nil
	}

	return nil, nil
}

// Installed says whether the server has a vault, even one that isn't set up. Where there is one, it alone sets
// the passwords of the shared databases.
func Installed(ctx context.Context, client kubernetes.Interface) (bool, error) {
	apps, err := registry.List(ctx, client, namespace)

	return slices.ContainsFunc(apps, func(app registry.App) bool { return app.Name == appName }), err
}

// Put stores one value, over an older one with the same key.
func (v *Vault) Put(ctx context.Context, key, value string) error {
	return v.ask(ctx, http.MethodPost, "secret/data/"+folder+"/"+key, map[string]any{"data": map[string]string{"value": value}}, nil)
}

var errNotFound = errors.New("the vault has nothing by that name")

// ask sends one request to the vault, and reads its answer when there is somewhere to put it.
func (v *Vault) ask(ctx context.Context, method, path string, question, answer any) error {
	// The Kubernetes API passes the request on, so the vault needs no address of its own.
	request := v.client.CoreV1().RESTClient().Verb(method).
		Namespace(namespace).Resource("services").Name(v.service+":"+port).SubResource("proxy").
		Suffix("v1", path).SetHeader("X-Vault-Token", v.token)
	if question != nil {
		body, err := json.Marshal(question)
		if err != nil {
			return err
		}
		request = request.SetHeader("Content-Type", "application/json").Body(body)
	}
	raw, err := request.DoRaw(ctx)

	// What it says is not repeated: nothing promises that it leaves the values out.
	var status apierrors.APIStatus
	switch {
	case err == nil && answer == nil:
		return nil
	case err == nil:
		if json.Unmarshal(raw, answer) != nil {
			return errors.New("the vault's answer can't be read")
		}

		return nil
	case errors.As(err, &status) && status.Status().Code == http.StatusNotFound:
		return errNotFound
	case errors.As(err, &status) && status.Status().Code == http.StatusServiceUnavailable:
		return errors.New("the vault is locked or not running")
	case errors.As(err, &status):
		return fmt.Errorf("the vault refused it with code %d", status.Status().Code)
	default:
		return errors.New("the vault did not answer")
	}
}

// ownKeys reads the vault's own keys. Their Secret has an older and a newer name.
func ownKeys(ctx context.Context, client kubernetes.Interface, instance string) (map[string][]byte, error) {
	for _, name := range []string{named("openbao-secrets", instance), named("openbao-credentials", instance)} {
		secret, err := client.CoreV1().Secrets(namespace).Get(ctx, name, metav1.GetOptions{})
		if apierrors.IsNotFound(err) {
			continue
		}
		if err != nil {
			return nil, fmt.Errorf("open the vault: %w", err)
		}

		return secret.Data, nil
	}

	return nil, nil
}

func named(what, instance string) string {
	if instance == "" {
		return what
	}

	return what + "-" + instance
}
