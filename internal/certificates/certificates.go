// Package certificates chooses how a server's router gets the HTTPS certificate for an app. A server connected to
// a DNS provider proves that it controls that account's domains through DNS. Any other domain is proved over
// HTTP, which only needs the address to point at the server.
package certificates

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"

	networkingv1 "k8s.io/api/networking/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes"
)

// The router's two methods. The LaraKube CLI sets the router up with these names.
const (
	// Usual is through the DNS provider when the server has one, and over HTTP when it has none.
	Usual = "letsencrypt"
	// OverHTTP is always over HTTP.
	OverHTTP = "letsencrypt-http"

	router     = "traefik"
	annotation = "traefik.ingress.kubernetes.io/router.tls.certresolver"

	answersWithin = 15 * time.Second
)

// ErrRouterTooOld means the router can only prove domains of the server's own DNS account.
var ErrRouterTooOld = errors.New("update the server's router, then try again: it can then get a certificate for any domain that points to this server")

// Server is the one the app is on. HTTP reaches the DNS provider.
type Server struct {
	Client kubernetes.Interface
	HTTP   *http.Client
}

// Method chooses for an app that answers on some addresses. One address outside the provider's domains moves all
// of them to HTTP, because they share one setting. Installed means the app is there already: it then keeps what
// it has where a new app would be refused.
func (s Server) Method(ctx context.Context, addresses []string, installed bool) (string, error) {
	if len(addresses) == 0 {
		return Usual, nil
	}
	provider, domains, err := s.provider(ctx)
	if err != nil || provider == nil {
		return Usual, err
	}
	owned, err := domains(ctx)
	if err != nil || len(owned) == 0 {
		// Without the list there is nothing to compare with, so the app keeps what it has.
		return s.current(ctx, addresses)
	}

	outside := ""
	for _, address := range addresses {
		if !within(address, owned) {
			outside = address

			break
		}
	}
	if outside == "" {
		return Usual, nil
	}
	both, err := s.hasBoth(ctx)
	switch {
	case err != nil:
		return "", err
	case both:
		return OverHTTP, nil
	case installed:
		return Usual, nil
	default:
		return "", fmt.Errorf("%s is not in the %s account this server uses for HTTPS certificates: %w", outside, provider.label, ErrRouterTooOld)
	}
}

// provider finds which DNS account the router uses, if any, and how to ask for its domains.
func (s Server) provider(ctx context.Context) (*provider, func(context.Context) ([]string, error), error) {
	for _, one := range providers() {
		login, err := s.Client.CoreV1().Secrets(router).Get(ctx, one.secret, metav1.GetOptions{})
		if apierrors.IsNotFound(err) {
			continue
		}
		if err != nil {
			return nil, nil, fmt.Errorf("read how the router gets certificates: %w", err)
		}

		return &one, func(ctx context.Context) ([]string, error) {
			ctx, cancel := context.WithTimeout(ctx, answersWithin)
			defer cancel()

			return one.domains(ctx, s.HTTP, login.Data)
		}, nil
	}

	return nil, nil, nil
}

func (s Server) current(ctx context.Context, addresses []string) (string, error) {
	all, err := s.Client.NetworkingV1().Ingresses(metav1.NamespaceAll).List(ctx, metav1.ListOptions{})
	if err != nil {
		return "", fmt.Errorf("read the server's addresses: %w", err)
	}
	for i := range all.Items {
		method := all.Items[i].Annotations[annotation]
		if (method == Usual || method == OverHTTP) && answersOn(&all.Items[i], addresses) {
			return method, nil
		}
	}

	return Usual, nil
}

func answersOn(ingress *networkingv1.Ingress, addresses []string) bool {
	for _, rule := range ingress.Spec.Rules {
		for _, address := range addresses {
			if strings.EqualFold(rule.Host, address) {
				return true
			}
		}
	}

	return false
}

func (s Server) hasBoth(ctx context.Context) (bool, error) {
	deployment, err := s.Client.AppsV1().Deployments(router).Get(ctx, router, metav1.GetOptions{})
	if apierrors.IsNotFound(err) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("read the router's settings: %w", err)
	}
	for _, container := range deployment.Spec.Template.Spec.Containers {
		if strings.Contains(strings.Join(container.Args, " "), "certificatesresolvers."+OverHTTP+".") {
			return true, nil
		}
	}

	return false, nil
}

func within(address string, domains []string) bool {
	address = strings.ToLower(address)
	for _, domain := range domains {
		domain = strings.ToLower(strings.TrimSuffix(domain, "."))
		if address == domain || strings.HasSuffix(address, "."+domain) {
			return true
		}
	}

	return false
}
