package commons

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"

	"github.com/luchavez-technologies/larakube-go-cli/internal/vault"
)

const (
	// How often the vault changes a password. It needs a period, and a laptop that slept must not wake up to
	// another password.
	everyWeek = "168h"
	everyYear = "8760h"

	syncWithin = time.Minute
	lookEvery  = 1500 * time.Millisecond
)

// vaultRole is what the vault calls this login.
func (l DatabaseLogin) vaultRole() string { return "tenant-" + l.User() }

// withVault leaves the password to the server's vault. This program never sets or keeps it: External Secrets
// brings it from the vault to the app, now and after every change.
func (s Server) withVault(ctx context.Context, pod *corev1.Pod, login DatabaseLogin, kind engine) error {
	server, err := vault.Open(ctx, s.Client)
	if err != nil {
		return err
	}
	if server == nil {
		return errors.New("the server's OpenBao has not been set up, so it can't set database passwords")
	}
	if err := server.Unlock(ctx); err != nil {
		return err
	}
	engine := s.vaultEngine(pod, login.Engine, kind)
	if err := server.Connect(ctx, engine); err != nil {
		return fmt.Errorf("let OpenBao set passwords on %s: %w", login.Engine, err)
	}

	if err := s.create(ctx, pod, login, kind, newPassword(), true); err != nil {
		return err
	}
	period := everyWeek
	if s.Local {
		period = everyYear
	}
	if err := server.Manage(ctx, login.vaultRole(), engine.Name, login.User(), period); err != nil {
		return fmt.Errorf("hand %s to OpenBao: %w", login.Name, err)
	}
	if err := s.bring(ctx, server.Address(), login); err != nil {
		return err
	}

	err = s.opens(ctx, pod, login, kind)
	if !errors.Is(err, errLockedOut) {
		return err
	}
	// The vault and the database disagree, as they do when the database was made anew. A new password from the
	// vault brings them together.
	if err := server.Renew(ctx, login.vaultRole()); err != nil {
		return fmt.Errorf("renew the password of %s: %w", login.Name, err)
	}
	if err := s.bring(ctx, server.Address(), login); err != nil {
		return err
	}

	return s.opens(ctx, pod, login, kind)
}

func (s Server) vaultEngine(pod *corev1.Pod, name string, kind engine) vault.Engine {
	host := name + "." + Namespace + ".svc:" + kind.port
	setting := "MYSQL_ROOT_PASSWORD"
	engine := vault.Engine{Name: "plex-" + name, Plugin: "mysql-database-plugin", Address: "{{username}}:{{password}}@tcp(" + host + ")/", User: "root"}
	if name == Postgres {
		setting = "POSTGRES_PASSWORD"
		engine.Plugin, engine.User = "postgresql-database-plugin", "postgres"
		engine.Address = "postgresql://{{username}}:{{password}}@" + host + "/postgres?sslmode=disable"
	}
	engine.Password = func(ctx context.Context) (string, error) {
		var out bytes.Buffer
		if err := run(ctx, s.Exec, pod, []string{"printenv", setting}, "", "", &out); err != nil {
			return "", fmt.Errorf("read the administrator's password of %s: %w", name, err)
		}

		return strings.TrimSpace(out.String()), nil
	}

	return engine
}

// bring has External Secrets copy the password to the app, and waits until it has done so after this moment: an
// earlier copy may hold an older password.
func (s Server) bring(ctx context.Context, address string, login DatabaseLogin) error {
	secrets := s.Client.CoreV1().Secrets(login.Namespace)
	// External Secrets fills in an app's Secret, and doesn't make one.
	_, err := secrets.Get(ctx, login.Secret, metav1.GetOptions{})
	if apierrors.IsNotFound(err) {
		err = put(ctx, s.Client, login.Namespace, login.Secret, map[string][]byte{})
	}
	if err != nil {
		return fmt.Errorf("make room for the database password: %w", err)
	}

	name := login.Secret + "-db"
	source := map[string]any{"apiVersion": "generators.external-secrets.io/v1alpha1", "kind": "VaultDynamicSecret", "name": name}
	if _, err := s.set(ctx, generators(), login.Namespace, name, "VaultDynamicSecret", map[string]any{
		"path": "database/static-creds/" + login.vaultRole(), "method": "GET",
		"provider": map[string]any{
			"server": address, "auth": map[string]any{"kubernetes": map[string]any{"mountPath": "kubernetes", "role": vault.Reader}},
		},
	}); err != nil {
		return fmt.Errorf("say where the database password is: %w", err)
	}

	values := map[string]any{login.PasswordKey: "{{ .password }}"}
	if login.WithURL {
		values[urlKey] = login.address("{{ .username }}", "{{ .password }}")
	}
	before, err := s.set(ctx, copies(), login.Namespace, name, "ExternalSecret", map[string]any{
		"refreshInterval": "5m",
		"target": map[string]any{
			"name": login.Secret, "creationPolicy": "Merge",
			"template": map[string]any{
				"engineVersion": "v2",
				"metadata":      map[string]any{"annotations": map[string]any{"reloader.stakater.com/auto": "true"}},
				"data":          values,
			},
		},
		"dataFrom": []any{map[string]any{"sourceRef": map[string]any{"generatorRef": source}}},
	})
	if err != nil {
		return fmt.Errorf("have the database password copied: %w", err)
	}

	return s.copied(ctx, login, name, before)
}

// set makes an object, or gives one that is there this spec and nothing else. It answers when the object was
// last copied, before this. The mark makes External Secrets look at it now instead of at its next round.
func (s Server) set(ctx context.Context, kind schema.GroupVersionResource, namespace, name, title string, spec map[string]any) (string, error) {
	objects := s.Objects.Resource(kind).Namespace(namespace)
	object, err := objects.Get(ctx, name, metav1.GetOptions{})
	missing := apierrors.IsNotFound(err)
	if err != nil && !missing {
		return "", err
	}
	if missing {
		object = &unstructured.Unstructured{Object: map[string]any{
			"apiVersion": kind.GroupVersion().String(), "kind": title, "metadata": map[string]any{"name": name, "namespace": namespace},
		}}
	}
	before, _, _ := unstructured.NestedString(object.Object, "status", "refreshTime")
	object.Object["spec"] = spec
	marks := object.GetAnnotations()
	if marks == nil {
		marks = map[string]string{}
	}
	marks["force-sync"] = time.Now().UTC().Format(time.RFC3339Nano)
	object.SetAnnotations(marks)

	if missing {
		_, err = objects.Create(ctx, object, metav1.CreateOptions{})
	} else {
		_, err = objects.Update(ctx, object, metav1.UpdateOptions{})
	}

	return before, err
}

func (s Server) copied(ctx context.Context, login DatabaseLogin, name, before string) error {
	late := time.After(syncWithin)
	look := time.NewTicker(lookEvery)
	defer look.Stop()

	reason := "External Secrets didn't answer"
	for {
		// Waiting comes first: the time of a copy is in whole seconds, and two in the same one look alike.
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-late:
			return fmt.Errorf("the database password did not reach %s: %s", login.Secret, reason)
		case <-look.C:
		}

		object, err := s.Objects.Resource(copies()).Namespace(login.Namespace).Get(ctx, name, metav1.GetOptions{})
		if err != nil {
			return fmt.Errorf("see whether the database password was copied: %w", err)
		}
		at, _, _ := unstructured.NestedString(object.Object, "status", "refreshTime")
		conditions, _, _ := unstructured.NestedSlice(object.Object, "status", "conditions")
		for _, item := range conditions {
			condition, _ := item.(map[string]any)
			if condition["type"] != "Ready" {
				continue
			}
			if condition["status"] == "True" && condition["reason"] == "SecretSynced" && at != "" && at != before {
				return nil
			}
			if message, _ := condition["message"].(string); message != "" && condition["status"] != "True" {
				reason = message
			}
		}
	}
}

func generators() schema.GroupVersionResource {
	return schema.GroupVersionResource{Group: "generators.external-secrets.io", Version: "v1alpha1", Resource: "vaultdynamicsecrets"}
}

func copies() schema.GroupVersionResource {
	return schema.GroupVersionResource{Group: "external-secrets.io", Version: "v1", Resource: "externalsecrets"}
}
