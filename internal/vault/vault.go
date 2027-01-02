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
	// folder is where the PHP LaraKube CLI keeps what belongs to apps.
	folder = "production"
)

// Vault is a server's vault, ready to be written to.
type Vault struct {
	client  kubernetes.Interface
	service string
	token   string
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
		token, err := rootToken(ctx, client, app.Instance)
		if err != nil || token == "" {
			return nil, err
		}

		return &Vault{client, named(appName, app.Instance), token}, nil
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
	body, err := json.Marshal(map[string]any{"data": map[string]string{"value": value}})
	if err != nil {
		return err
	}

	// The Kubernetes API passes the request on, so the vault needs no address of its own.
	err = v.client.CoreV1().RESTClient().Post().
		Namespace(namespace).Resource("services").Name(v.service+":"+port).SubResource("proxy").
		Suffix("v1", "secret", "data", folder, key).
		SetHeader("X-Vault-Token", v.token).SetHeader("Content-Type", "application/json").
		Body(body).Do(ctx).Error()

	// The answer is not repeated: nothing promises that it leaves the value out.
	var status apierrors.APIStatus
	switch {
	case err == nil:
		return nil
	case errors.As(err, &status) && status.Status().Code == http.StatusServiceUnavailable:
		return errors.New("the vault is locked or not running")
	case errors.As(err, &status):
		return fmt.Errorf("the vault refused it with code %d", status.Status().Code)
	default:
		return errors.New("the vault did not answer")
	}
}

// rootToken reads the vault's own key. Its Secret has an older and a newer name.
func rootToken(ctx context.Context, client kubernetes.Interface, instance string) (string, error) {
	for _, name := range []string{named("openbao-secrets", instance), named("openbao-credentials", instance)} {
		secret, err := client.CoreV1().Secrets(namespace).Get(ctx, name, metav1.GetOptions{})
		if apierrors.IsNotFound(err) {
			continue
		}
		if err != nil {
			return "", fmt.Errorf("open the vault: %w", err)
		}

		return string(secret.Data[tokenKey]), nil
	}

	return "", nil
}

func named(what, instance string) string {
	if instance == "" {
		return what
	}

	return what + "-" + instance
}
