package registry

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"time"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/util/retry"
)

// The LaraKube CLI writes its times this way too.
const timeFormat = "2006-01-02T15:04:05-07:00"

// Entry is what an install writes about itself.
type Entry struct {
	App

	// Package is the version of the app's package, and App.Version the version of the app inside it.
	Package string
	// Guest is the renter whose space the app is in, or empty.
	Guest string
}

// row is one app as it is kept. Other programs keep more about it than this one knows, and that has to stay.
type row = map[string]any

// Add puts an app on the list, or updates it when it is there already.
func Add(ctx context.Context, client kubernetes.Interface, entry Entry) error {
	if entry.Name == "" {
		return errors.New("an app without a name can't be on the list")
	}
	aliases := entry.Aliases
	if aliases == nil {
		aliases = []string{}
	}
	facts := row{"tool": entry.Name, "instance": entry.Instance, "aliases": aliases, "source": "data"}
	for key, value := range map[string]string{
		"host": entry.Host, "namespace": entry.Namespace, "version": entry.Package, "app_version": entry.Version, "spec_configmap": entry.Record, "guest": entry.Guest,
	} {
		if value != "" {
			facts[key] = value
		}
	}

	return change(ctx, client, func(rows []row) []row {
		now := time.Now().UTC().Format(timeFormat)
		facts["updatedAt"] = now
		at := slices.IndexFunc(rows, func(r row) bool { return is(r, entry.Name, entry.Instance) })
		if at < 0 {
			at = nameless(rows, entry.Name)
		}
		if at < 0 {
			rows = append(rows, row{"installedAt": now})
			at = len(rows) - 1
		}
		for key, value := range facts {
			rows[at][key] = value
		}

		return rows
	})
}

// Remove takes an app off the list. One that isn't on it is fine.
func Remove(ctx context.Context, client kubernetes.Interface, name, instance string) error {
	return change(ctx, client, func(rows []row) []row {
		return slices.DeleteFunc(rows, func(r row) bool { return is(r, name, instance) })
	})
}

func is(r row, name, instance string) bool {
	kept, _ := r["instance"].(string)

	return r["tool"] == name && kept == instance
}

// nameless finds the only install of an app, when it dates from before installs had names of their own.
func nameless(rows []row, name string) int {
	found := -1
	for i, r := range rows {
		if r["tool"] != name {
			continue
		}
		if found >= 0 {
			return -1
		}
		found = i
	}
	if found >= 0 && !is(rows[found], name, "") && !is(rows[found], name, "main") {
		return -1
	}

	return found
}

// change reads the list, lets edit change it and saves it. When someone else saved theirs in between, it starts
// over. A list that can't be read is never saved over.
func change(ctx context.Context, client kubernetes.Interface, edit func([]row) []row) error {
	secrets := client.CoreV1().Secrets(Namespace)
	err := retry.RetryOnConflict(retry.DefaultBackoff, func() error {
		kept, err := secrets.Get(ctx, ObjectName, metav1.GetOptions{})
		missing := apierrors.IsNotFound(err)
		if missing {
			kept = &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Name: ObjectName, Namespace: Namespace}}
		} else if err != nil {
			return err
		}

		var rows []row
		if raw := kept.Data[secretKey]; len(raw) > 0 {
			decoder := json.NewDecoder(bytes.NewReader(raw))
			decoder.UseNumber()
			if err := decoder.Decode(&rows); err != nil {
				return fmt.Errorf("it can't be read: %w", err)
			}
		}
		if rows = edit(rows); rows == nil {
			rows = []row{}
		}
		raw, err := json.Marshal(rows)
		if err != nil || bytes.Equal(raw, kept.Data[secretKey]) {
			return err
		}
		if kept.Data == nil {
			kept.Data = map[string][]byte{}
		}
		kept.Data[secretKey] = raw
		if !missing {
			_, err = secrets.Update(ctx, kept, metav1.UpdateOptions{})

			return err
		}

		return create(ctx, client, kept)
	})
	switch {
	case apierrors.IsUnauthorized(err), apierrors.IsForbidden(err):
		return fmt.Errorf("%w: %w", ErrAccessRefused, err)
	case err != nil:
		return fmt.Errorf("change the list of apps: %w", err)
	}

	return nil
}

// create makes the first list. Someone else who made it at the same moment counts as a conflict.
func create(ctx context.Context, client kubernetes.Interface, list *corev1.Secret) error {
	_, err := client.CoreV1().Namespaces().Create(ctx, &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: Namespace}}, metav1.CreateOptions{})
	if err != nil && !apierrors.IsAlreadyExists(err) {
		return err
	}
	_, err = client.CoreV1().Secrets(Namespace).Create(ctx, list, metav1.CreateOptions{})
	if apierrors.IsAlreadyExists(err) {
		return apierrors.NewConflict(corev1.Resource("secrets"), ObjectName, err)
	}

	return err
}
