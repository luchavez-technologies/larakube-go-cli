// Package kube connects to a server the way kubectl does.
package kube

import (
	"context"
	"fmt"
	"io"
	"maps"
	"slices"
	"time"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/meta"
	"k8s.io/client-go/discovery/cached/memory"
	"k8s.io/client-go/dynamic"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/kubernetes/scheme"
	_ "k8s.io/client-go/plugin/pkg/client/auth" // sign-in helpers that managed clusters name in a kubeconfig
	"k8s.io/client-go/rest"
	"k8s.io/client-go/restmapper"
	"k8s.io/client-go/tools/clientcmd"
	"k8s.io/client-go/tools/remotecommand"
	metrics "k8s.io/metrics/pkg/client/clientset/versioned"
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

// Client is a connection to one server.
type Client struct {
	kubernetes.Interface
	Metrics metrics.Interface
	// Objects reaches the kinds that Kubernetes doesn't have of its own.
	Objects dynamic.Interface
	// Kinds knows every kind this server has. It asks the server when it is first used.
	Kinds meta.RESTMapper
	// Server is its name in the kubeconfig. It is empty when the program runs inside the cluster.
	Server string
	config *rest.Config
}

// NewClient connects to the chosen server.
func NewClient(opts Options) (*Client, error) {
	config, err := loader(opts).ClientConfig()
	if err != nil {
		return nil, fmt.Errorf("load the kubeconfig: %w", err)
	}
	config.Timeout = requestTimeout
	// As many as kubectl sends. The library's own limit makes installing an app wait for itself.
	config.QPS, config.Burst = 50, 300

	client, err := kubernetes.NewForConfig(config)
	if err != nil {
		return nil, fmt.Errorf("connect to the server: %w", err)
	}
	objects, err := dynamic.NewForConfig(config)
	if err != nil {
		return nil, fmt.Errorf("connect to the server: %w", err)
	}
	usage, err := metrics.NewForConfig(config)
	if err != nil {
		return nil, fmt.Errorf("connect to the server's metrics: %w", err)
	}

	server := opts.Context
	if server == "" {
		_, server, err = Contexts(opts)
		if err != nil {
			return nil, err
		}
	}

	return &Client{Interface: client, Metrics: usage, Objects: objects, Kinds: restmapper.NewDeferredDiscoveryRESTMapper(memory.NewMemCacheClient(client.Discovery())), Server: server, config: config}, nil
}

// Exec runs a program in a container, as kubectl exec does, and writes what it prints to out.
func (c *Client) Exec(ctx context.Context, pod *corev1.Pod, container string, command []string, out io.Writer) error {
	return c.ExecWith(ctx, pod, container, command, nil, out, io.Discard)
}

// ExecWith does the same with something for the program to read, and keeps what it complains about apart.
func (c *Client) ExecWith(ctx context.Context, pod *corev1.Pod, container string, command []string, in io.Reader, out, complaints io.Writer) error {
	address := c.CoreV1().RESTClient().Post().Resource("pods").Namespace(pod.Namespace).Name(pod.Name).SubResource("exec").
		VersionedParams(&corev1.PodExecOptions{Container: container, Command: command, Stdin: in != nil, Stdout: true, Stderr: true}, scheme.ParameterCodec).URL()

	executor, err := remotecommand.NewWebSocketExecutor(c.config, "GET", address.String())
	if err != nil {
		return err
	}

	return executor.StreamWithContext(ctx, remotecommand.StreamOptions{Stdin: in, Stdout: out, Stderr: complaints})
}

func loader(opts Options) clientcmd.ClientConfig {
	rules := clientcmd.NewDefaultClientConfigLoadingRules()
	rules.ExplicitPath = opts.Kubeconfig

	return clientcmd.NewNonInteractiveDeferredLoadingClientConfig(
		rules, &clientcmd.ConfigOverrides{CurrentContext: opts.Context},
	)
}
