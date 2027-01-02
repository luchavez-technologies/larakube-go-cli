package vault

import (
	"context"
	"errors"
	"fmt"
	"net/http"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

const (
	// Reader is the role a server's External Secrets signs in with, to read the passwords the vault sets.
	Reader = "eso-controller"

	readerAccount = "external-secrets"
	readerPolicy  = "db-static-creds-reader-policy"
)

// Engine is a database server the vault can set passwords on.
type Engine struct {
	// Name is what the vault calls it. Plugin is the part of the vault that speaks its language, and Address
	// where it is, with {{username}} and {{password}} where the vault fills in its own login.
	Name, Plugin, Address, User string
	// Password is only asked for when the vault doesn't know this server yet.
	Password func(context.Context) (string, error)
}

// Address is where the rest of the server finds the vault.
func (v *Vault) Address() string {
	return "http://" + v.service + "." + namespace + ".svc.cluster.local:" + port
}

// Unlock opens the vault when a restart has locked it.
func (v *Vault) Unlock(ctx context.Context) error {
	var state struct{ Sealed bool }
	if err := v.ask(ctx, http.MethodGet, "sys/seal-status", nil, &state); err != nil || !state.Sealed {
		return err
	}
	if v.unlock == "" {
		return errors.New("the vault is locked, and its key is not on this server")
	}
	if err := v.ask(ctx, http.MethodPost, "sys/unseal", map[string]string{"key": v.unlock}, &state); err != nil {
		return err
	}
	if state.Sealed {
		return errors.New("the vault is locked, and its key does not open it")
	}

	return nil
}

// Connect lets the vault set passwords on a database server, and External Secrets read them. Nothing that is
// already there changes.
func (v *Vault) Connect(ctx context.Context, engine Engine) error {
	if err := v.enable(ctx, "sys/mounts", "database"); err != nil {
		return err
	}

	config := "database/config/" + engine.Name
	err := v.ask(ctx, http.MethodGet, config, nil, nil)
	if errors.Is(err, errNotFound) {
		var password string
		if password, err = engine.Password(ctx); err != nil {
			return err
		}
		err = v.ask(ctx, http.MethodPost, config, map[string]string{
			"plugin_name": engine.Plugin, "allowed_roles": "*", "connection_url": engine.Address, "username": engine.User, "password": password,
		}, nil)
	}
	if err != nil {
		return err
	}

	return v.letReaderIn(ctx)
}

// letReaderIn lets External Secrets sign in as itself, so that no namespace needs a key to the vault.
func (v *Vault) letReaderIn(ctx context.Context) error {
	if err := v.enable(ctx, "sys/auth", "kubernetes"); err != nil {
		return err
	}
	// The vault asks Kubernetes who is signing in, and trusts it by this certificate, which every namespace has.
	root, err := v.client.CoreV1().ConfigMaps(namespace).Get(ctx, "kube-root-ca.crt", metav1.GetOptions{})
	if err != nil {
		return fmt.Errorf("read the server's certificate: %w", err)
	}

	for _, step := range []struct {
		method, path string
		question     map[string]string
	}{
		{http.MethodPost, "auth/kubernetes/config", map[string]string{
			"kubernetes_host": "https://kubernetes.default.svc", "kubernetes_ca_cert": root.Data["ca.crt"],
		}},
		{http.MethodPut, "sys/policies/acl/" + readerPolicy, map[string]string{
			"policy": `path "database/static-creds/*" { capabilities = ["read"] }`,
		}},
		{http.MethodPost, "auth/kubernetes/role/" + Reader, map[string]string{
			"bound_service_account_names": readerAccount, "bound_service_account_namespaces": namespace, "policies": readerPolicy, "ttl": "15m",
		}},
	} {
		if err := v.ask(ctx, step.method, step.path, step.question, nil); err != nil {
			return err
		}
	}

	return nil
}

// enable turns on a part of the vault that isn't on yet.
func (v *Vault) enable(ctx context.Context, list, kind string) error {
	var on struct{ Data map[string]any }
	if err := v.ask(ctx, http.MethodGet, list, nil, &on); err != nil {
		return err
	}
	if _, found := on.Data[kind+"/"]; found {
		return nil
	}

	return v.ask(ctx, http.MethodPost, list+"/"+kind, map[string]string{"type": kind}, nil)
}

// Manage hands a login over to the vault, which sets a password at once and a new one every period. A login it
// has already is left alone.
func (v *Vault) Manage(ctx context.Context, role, engine, user, period string) error {
	path := "database/static-roles/" + role
	err := v.ask(ctx, http.MethodGet, path, nil, nil)
	if !errors.Is(err, errNotFound) {
		return err
	}

	return v.ask(ctx, http.MethodPost, path, map[string]string{"db_name": engine, "username": user, "rotation_period": period}, nil)
}

// Renew makes the vault set a new password now.
func (v *Vault) Renew(ctx context.Context, role string) error {
	return v.ask(ctx, http.MethodPost, "database/rotate-role/"+role, nil, nil)
}
