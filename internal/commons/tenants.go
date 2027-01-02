package commons

import (
	"context"
	"encoding/json"
	"fmt"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/util/retry"
)

// The list of apps that have a part of the shared services, and what each has. The LaraKube CLI reads it too.
const (
	tenantsName = "plex-registry"
	tenantsKey  = "registry.json"
)

type tenants map[string]map[string]any

// tenantList is the whole list, with what this program doesn't know about kept as it was.
type tenantList struct {
	all     map[string]json.RawMessage
	tenants tenants
}

func readTenants(raw string) (tenantList, error) {
	list := tenantList{map[string]json.RawMessage{}, tenants{}}
	// PHP writes an empty list where there is nothing.
	if raw == "" || raw == "[]" {
		return list, nil
	}
	if err := json.Unmarshal([]byte(raw), &list.all); err != nil {
		return list, err
	}
	found := list.all["tenants"]
	if len(found) == 0 || string(found) == "[]" || string(found) == "null" {
		return list, nil
	}

	return list, json.Unmarshal(found, &list.tenants)
}

// changeTenants reads the list, changes it and writes it back. When another install wrote in between, it starts
// over with what that one wrote, so two apps never get the same place.
func changeTenants(ctx context.Context, client kubernetes.Interface, change func(tenants) error) error {
	lists := client.CoreV1().ConfigMaps(Namespace)
	err := retry.RetryOnConflict(retry.DefaultRetry, func() error {
		kept, err := lists.Get(ctx, tenantsName, metav1.GetOptions{})
		missing := apierrors.IsNotFound(err)
		if missing {
			kept = &corev1.ConfigMap{ObjectMeta: metav1.ObjectMeta{Name: tenantsName, Namespace: Namespace}}
		} else if err != nil {
			return err
		}
		list, err := readTenants(kept.Data[tenantsKey])
		if err != nil {
			return err
		}
		if err := change(list.tenants); err != nil {
			return err
		}
		if list.all["tenants"], err = json.Marshal(list.tenants); err != nil {
			return err
		}
		raw, err := json.MarshalIndent(list.all, "", "    ")
		if err != nil || string(raw) == kept.Data[tenantsKey] {
			return err
		}
		if kept.Data == nil {
			kept.Data = map[string]string{}
		}
		kept.Data[tenantsKey] = string(raw)
		if missing {
			_, err = lists.Create(ctx, kept, metav1.CreateOptions{})
		} else {
			_, err = lists.Update(ctx, kept, metav1.UpdateOptions{})
		}

		return err
	})
	if err != nil {
		return fmt.Errorf("note what the app has of the shared services: %w", err)
	}

	return nil
}

// of is an app's entry, made when it has none.
func (t tenants) of(name string) map[string]any {
	if t[name] == nil {
		t[name] = map[string]any{}
	}

	return t[name]
}
