// Package space looks after the limits of a rented space: the part of a shared server that one renter has.
package space

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"strconv"
	"strings"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes"
)

// The LaraKube CLI makes the space and writes these down.
const (
	prefix     = "larakube-guest-"
	quotaName  = "guest-quota"
	planMemory = "larakube.app/plan-memory"
	planCPU    = "larakube.app/plan-cpu"

	toolLabel     = "luchtech.dev/tool"
	instanceLabel = "luchtech.dev/instance"
)

// TooBigError says what an app needs and what its space has left.
type TooBigError struct{ Short []string }

func (e *TooBigError) Error() string {
	return "this version does not fit in the space: it " + strings.Join(e.Short, "; it also ") +
		". Nothing was changed. Ask the server's owner for a bigger space, or make the app's parts smaller"
}

// amount is memory in bytes and processor time in thousandths of a core.
type amount struct{ memory, cpu int64 }

// workload is the part of a Deployment or StatefulSet that says how much it reserves.
type workload struct {
	Kind     string
	Metadata struct{ Labels map[string]string }
	Spec     struct {
		Replicas *int32
		Template struct{ Spec corev1.PodSpec }
	}
}

// Fits checks that what an app will reserve, added to what the renter's other apps reserve, is within the plan.
// The room that a space has for replacing an app doesn't count: it is for the moment when two copies overlap.
// Anywhere but in a rented space everything fits.
func Fits(ctx context.Context, client kubernetes.Interface, namespace string, objects []map[string]any, app, instance string) error {
	if !strings.HasPrefix(namespace, prefix) {
		return nil
	}
	quota, err := client.CoreV1().ResourceQuotas(namespace).Get(ctx, quotaName, metav1.GetOptions{})
	if apierrors.IsNotFound(err) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("read the space's limits: %w", err)
	}
	plan := amount{
		memory: planned(quota, planMemory, corev1.ResourceRequestsMemory).Value(),
		cpu:    planned(quota, planCPU, corev1.ResourceRequestsCPU).MilliValue(),
	}
	if plan.memory == 0 || plan.cpu == 0 {
		return nil
	}

	others, err := reservedByOthers(ctx, client, namespace, app, instance)
	if err != nil {
		return err
	}
	var wanted amount
	for _, object := range objects {
		part, err := asWorkload(object)
		if err != nil {
			return err
		}
		if part.Kind == "Deployment" || part.Kind == "StatefulSet" {
			wanted = wanted.plus(part.reserves())
		}
	}

	var short []string
	if others.memory+wanted.memory > plan.memory {
		short = append(short, fmt.Sprintf("needs %s of memory, and the space has %s for it out of %s", megabytes(wanted.memory), megabytes(max(0, plan.memory-others.memory)), megabytes(plan.memory)))
	}
	if others.cpu+wanted.cpu > plan.cpu {
		short = append(short, fmt.Sprintf("needs %s of processor, and the space has %s for it out of %s", cores(wanted.cpu), cores(max(0, plan.cpu-others.cpu)), cores(plan.cpu)))
	}
	if len(short) > 0 {
		return &TooBigError{short}
	}

	return nil
}

// planned is what the renter pays for. A space from before plans were written down has limits that are the plan.
func planned(quota *corev1.ResourceQuota, annotation string, name corev1.ResourceName) *resource.Quantity {
	if plan, err := resource.ParseQuantity(quota.Annotations[annotation]); err == nil {
		return &plan
	}
	limit := quota.Spec.Hard[name]

	return &limit
}

func reservedByOthers(ctx context.Context, client kubernetes.Interface, namespace, app, instance string) (amount, error) {
	deployments, err := client.AppsV1().Deployments(namespace).List(ctx, metav1.ListOptions{})
	if err != nil {
		return amount{}, fmt.Errorf("read what runs in the space: %w", err)
	}
	sets, err := client.AppsV1().StatefulSets(namespace).List(ctx, metav1.ListOptions{})
	if err != nil {
		return amount{}, fmt.Errorf("read what runs in the space: %w", err)
	}

	var sum amount
	add := func(labels map[string]string, replicas *int32, pod corev1.PodSpec) {
		if labels[toolLabel] == app && labels[instanceLabel] == instance {
			return
		}
		var part workload
		part.Spec.Replicas, part.Spec.Template.Spec = replicas, pod
		sum = sum.plus(part.reserves())
	}
	for i := range deployments.Items {
		add(deployments.Items[i].Labels, deployments.Items[i].Spec.Replicas, deployments.Items[i].Spec.Template.Spec)
	}
	for i := range sets.Items {
		add(sets.Items[i].Labels, sets.Items[i].Spec.Replicas, sets.Items[i].Spec.Template.Spec)
	}

	return sum, nil
}

func asWorkload(object map[string]any) (workload, error) {
	var part workload
	if object["kind"] != "Deployment" && object["kind"] != "StatefulSet" {
		return part, nil
	}
	raw, err := json.Marshal(object)
	if err != nil {
		return part, err
	}
	if err := json.Unmarshal(raw, &part); err != nil {
		return part, fmt.Errorf("read how much the app needs: %w", err)
	}

	return part, nil
}

// reserves adds up every copy. One copy counts for its containers together, or for its largest first step when
// that is more.
func (w workload) reserves() amount {
	var one amount
	for i := range w.Spec.Template.Spec.Containers {
		one = one.plus(size(&w.Spec.Template.Spec.Containers[i]))
	}
	for i := range w.Spec.Template.Spec.InitContainers {
		first := size(&w.Spec.Template.Spec.InitContainers[i])
		one = amount{max(one.memory, first.memory), max(one.cpu, first.cpu)}
	}
	copies := int64(1)
	if w.Spec.Replicas != nil {
		copies = int64(*w.Spec.Replicas)
	}

	return amount{one.memory * copies, one.cpu * copies}
}

// size is what a container reserves. Without a figure Kubernetes takes its limit, or else the space's own default.
func size(container *corev1.Container) amount {
	figure := func(name corev1.ResourceName, usual string) *resource.Quantity {
		if request, ok := container.Resources.Requests[name]; ok {
			return &request
		}
		if limit, ok := container.Resources.Limits[name]; ok {
			return &limit
		}
		quantity := resource.MustParse(usual)

		return &quantity
	}

	return amount{figure(corev1.ResourceMemory, "64Mi").Value(), figure(corev1.ResourceCPU, "50m").MilliValue()}
}

func (a amount) plus(b amount) amount { return amount{a.memory + b.memory, a.cpu + b.cpu} }

func megabytes(bytes int64) string {
	return strconv.Itoa(int(math.Ceil(float64(bytes)/(1<<20)))) + " MB"
}

func cores(thousandths int64) string {
	return strconv.FormatFloat(math.Round(float64(thousandths)/10)/100, 'f', -1, 64) + " of a core"
}
