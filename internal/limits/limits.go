// Package limits reads how much memory and processor time the parts of an app may use.
package limits

import (
	"context"
	"errors"
	"fmt"
	"strings"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/luchavez-technologies/larakube-go-cli/internal/kube"
	"github.com/luchavez-technologies/larakube-go-cli/internal/parts"
	"github.com/luchavez-technologies/larakube-go-cli/internal/registry"
)

// commons holds the services every app shares. Each has its own size, set another way.
const commons = "plex"

// ErrShared means the app is the shared services, whose sizes are not limits of an app.
var ErrShared = errors.New("the shared services have their own sizes, one for each service")

// Amount is memory in megabytes and processor time in thousandths of a core. A missing one is not set, or not known.
type Amount struct {
	MemoryMB *int64 `json:"memory_mb"`
	CPU      *int64 `json:"cpu_m"`
}

// Part is one container of an app.
type Part struct {
	// ID is the part's short name and its container's: web/app.
	ID        string `json:"id"`
	Kind      string `json:"kind"`
	Workload  string `json:"workload"`
	Container string `json:"container"`
	Limit     Amount `json:"limit"`
	// Default is the app's own limit and Chosen the owner's. Default is missing when nobody wrote it down.
	Default Amount `json:"default"`
	Chosen  Amount `json:"chosen"`
	Used    Amount `json:"used"`
}

// Limits is every part of an app, and the most that one of them can have.
type Limits struct {
	Parts []Part `json:"parts"`
	Most  Amount `json:"most"`
}

// Read reads the limits of an app's parts and what they use now. It changes nothing.
func Read(ctx context.Context, client *kube.Client, app registry.App) (Limits, error) {
	if app.Name == commons {
		return Limits{}, ErrShared
	}

	found, err := parts.All(ctx, client, app)
	if err != nil {
		return Limits{}, err
	}
	record, err := parts.ReadRecord(ctx, client, app)
	if err != nil {
		return Limits{}, err
	}

	result := Limits{Parts: []Part{}}
	for _, part := range found {
		template, selector, err := workload(ctx, client, part)
		if apierrors.IsNotFound(err) {
			continue
		}
		if err != nil {
			return Limits{}, fmt.Errorf("read %s: %w", part.Name, err)
		}

		used := inUse(ctx, client, part.Namespace, selector)
		for i := range template.Spec.Containers {
			container := &template.Spec.Containers[i]
			id := part.ShortName(app) + "/" + container.Name
			limit := Amount{megabytes(container.Resources.Limits.Memory()), millicores(container.Resources.Limits.Cpu())}
			chosen := written(record.Chosen[id])

			result.Parts = append(result.Parts, Part{
				ID: id, Kind: part.Kind, Workload: part.Name, Container: container.Name,
				Limit: limit, Default: original(limit, chosen, written(record.Package[id])), Chosen: chosen,
				Used: used[container.Name],
			})
		}
	}

	result.Most, err = most(ctx, client, app.Namespace)

	return result, err
}

// original is the app's own limit: the one in force while the owner chose none, else the one written down.
func original(limit, chosen, known Amount) Amount {
	if chosen.MemoryMB == nil {
		known.MemoryMB = limit.MemoryMB
	}
	if chosen.CPU == nil {
		known.CPU = limit.CPU
	}

	return known
}

func workload(ctx context.Context, client *kube.Client, part parts.Part) (corev1.PodTemplateSpec, *metav1.LabelSelector, error) {
	if part.Kind == parts.StatefulSet {
		set, err := client.AppsV1().StatefulSets(part.Namespace).Get(ctx, part.Name, metav1.GetOptions{})
		if err != nil {
			return corev1.PodTemplateSpec{}, nil, err
		}

		return set.Spec.Template, set.Spec.Selector, nil
	}

	deployment, err := client.AppsV1().Deployments(part.Namespace).Get(ctx, part.Name, metav1.GetOptions{})
	if err != nil {
		return corev1.PodTemplateSpec{}, nil, err
	}

	return deployment.Spec.Template, deployment.Spec.Selector, nil
}

// inUse gives what each container uses now, the largest of its copies. It is empty when the server has no figures.
func inUse(ctx context.Context, client *kube.Client, namespace string, selector *metav1.LabelSelector) map[string]Amount {
	if selector == nil {
		return nil
	}
	pods, err := client.Metrics.MetricsV1beta1().PodMetricses(namespace).List(ctx, metav1.ListOptions{
		LabelSelector: metav1.FormatLabelSelector(selector),
	})
	if err != nil {
		return nil
	}

	used := map[string]Amount{}
	for _, pod := range pods.Items {
		for _, container := range pod.Containers {
			memory, cpu := container.Usage.Memory().Value()/(1<<20), container.Usage.Cpu().MilliValue()
			before := used[container.Name]
			used[container.Name] = Amount{larger(before.MemoryMB, memory), larger(before.CPU, cpu)}
		}
	}

	return used
}

// most is the plan of a rented space, or else the largest server of the cluster.
func most(ctx context.Context, client *kube.Client, namespace string) (Amount, error) {
	if strings.HasPrefix(namespace, parts.RentedSpace) {
		quota, err := client.CoreV1().ResourceQuotas(namespace).Get(ctx, "guest-quota", metav1.GetOptions{})
		if apierrors.IsNotFound(err) {
			return Amount{}, nil
		}
		if err != nil {
			return Amount{}, fmt.Errorf("read the space's plan: %w", err)
		}

		return written(parts.Amounts{
			Memory: quota.Annotations["larakube.app/plan-memory"],
			CPU:    quota.Annotations["larakube.app/plan-cpu"],
		}), nil
	}

	nodes, err := client.CoreV1().Nodes().List(ctx, metav1.ListOptions{})
	if err != nil {
		return Amount{}, fmt.Errorf("read the server's size: %w", err)
	}

	var largest Amount
	for i := range nodes.Items {
		capacity := nodes.Items[i].Status.Capacity
		largest.MemoryMB = larger(largest.MemoryMB, capacity.Memory().Value()/(1<<20))
		largest.CPU = larger(largest.CPU, capacity.Cpu().MilliValue())
	}

	return largest, nil
}

func written(amounts parts.Amounts) Amount {
	var result Amount
	if memory, err := resource.ParseQuantity(amounts.Memory); err == nil {
		result.MemoryMB = megabytes(&memory)
	}
	if cpu, err := resource.ParseQuantity(amounts.CPU); err == nil {
		result.CPU = millicores(&cpu)
	}

	return result
}

func megabytes(quantity *resource.Quantity) *int64 {
	if quantity.IsZero() {
		return nil
	}
	mb := quantity.Value() / (1 << 20)

	return &mb
}

func millicores(quantity *resource.Quantity) *int64 {
	if quantity.IsZero() {
		return nil
	}
	m := quantity.MilliValue()

	return &m
}

func larger(known *int64, value int64) *int64 {
	if known != nil && *known > value {
		return known
	}

	return &value
}
