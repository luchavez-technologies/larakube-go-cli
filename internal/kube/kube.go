// Package kube connects to a server the way kubectl does.
package kube

import (
	"fmt"
	"maps"
	"slices"
	"time"

	"k8s.io/client-go/kubernetes"
	_ "k8s.io/client-go/plugin/pkg/client/auth" // sign-in helpers that managed clusters name in a kubeconfig
	"k8s.io/client-go/tools/clientcmd"
)

const requestTimeout = 30 * time.Second

// Options says which server to use. Empty values follow kubectl's own defaults.
type Options struct {
	Kubeconfig string
	Context    string
}

// Contexts returns the servers named in the kubeconfig, in order, and the one in use now.
func Contexts(opts Options) (names []string, current string, err error) {
	config, err := loader(opts).RawConfig()
	if err != nil {
		return nil, "", fmt.Errorf("load the kubeconfig: %w", err)
	}

	return slices.Sorted(maps.Keys(config.Contexts)), config.CurrentContext, nil
}

// NewClient returns a client for the chosen server.
func NewClient(opts Options) (kubernetes.Interface, error) {
	config, err := loader(opts).ClientConfig()
	if err != nil {
		return nil, fmt.Errorf("load the kubeconfig: %w", err)
	}
	config.Timeout = requestTimeout

	client, err := kubernetes.NewForConfig(config)
	if err != nil {
		return nil, fmt.Errorf("connect to the server: %w", err)
	}

	return client, nil
}

func loader(opts Options) clientcmd.ClientConfig {
	rules := clientcmd.NewDefaultClientConfigLoadingRules()
	rules.ExplicitPath = opts.Kubeconfig

	return clientcmd.NewNonInteractiveDeferredLoadingClientConfig(
		rules, &clientcmd.ConfigOverrides{CurrentContext: opts.Context},
	)
}
