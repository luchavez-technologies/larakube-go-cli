package record

import (
	"context"
	"fmt"
	"slices"
	"strings"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes"
)

const (
	appLabel      = "luchtech.dev/tool"
	instanceLabel = "luchtech.dev/instance"
)

// AddressesFree returns an error when something else on the server already answers on one of the addresses.
// With two routes for one address, visitors would reach either app at random. An app's own routes don't count.
func AddressesFree(ctx context.Context, client kubernetes.Interface, app, instance string, addresses []string) error {
	wanted := make([]string, 0, len(addresses))
	for _, address := range addresses {
		if address = strings.ToLower(strings.TrimSpace(address)); address != "" {
			wanted = append(wanted, address)
		}
	}
	if len(wanted) == 0 {
		return nil
	}
	routes, err := client.NetworkingV1().Ingresses(metav1.NamespaceAll).List(ctx, metav1.ListOptions{})
	if apierrors.IsForbidden(err) {
		// An app's own pipeline may see only its own space. It can't add an address either.
		return nil
	}
	if err != nil {
		return fmt.Errorf("see which addresses are in use: %w", err)
	}

	var taken []string
	for _, route := range routes.Items {
		owner := route.Labels[appLabel]
		if owner == app && route.Labels[instanceLabel] == instance {
			continue
		}
		switch {
		case owner == "":
			owner = route.Namespace + "/" + route.Name
		case route.Labels[instanceLabel] != "":
			owner += " (" + route.Labels[instanceLabel] + ")"
		}
		for _, rule := range route.Spec.Rules {
			used := fmt.Sprintf("%s is already used by %s", strings.ToLower(rule.Host), owner)
			if slices.Contains(wanted, strings.ToLower(rule.Host)) && !slices.Contains(taken, used) {
				taken = append(taken, used)
			}
		}
	}
	if len(taken) > 0 {
		return fmt.Errorf("%s: pick another address, or remove that app first", strings.Join(taken, "; "))
	}

	return nil
}
