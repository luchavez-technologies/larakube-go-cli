// Package parts finds what an installed app is made of, such as its web server and its queue worker.
package parts

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes"

	"github.com/luchavez-technologies/larakube-go-cli/internal/registry"
)

// RentedSpace starts the namespace of everyone who rents a part of a server.
const RentedSpace = "larakube-guest-"

// The kinds of workload a part can be.
const (
	Deployment  = "Deployment"
	StatefulSet = "StatefulSet"
	CronJob     = "CronJob"
)

// Part is one workload of an app.
type Part struct{ Kind, Namespace, Name string }

// Role says what a part is for, when its name tells: worker or scheduler. The first part is the web one.
func Role(index int, name string) string {
	if index == 0 {
		return "web"
	}
	for _, role := range []string{"worker", "scheduler"} {
		if strings.Contains("-"+name+"-", "-"+role+"-") {
			return role
		}
	}

	return ""
}

// ShortName leaves out the app's own instance, which every part of it repeats.
func (p Part) ShortName(app registry.App) string {
	return strings.TrimSuffix(p.Name, "-"+app.Instance)
}

// Find returns the part a person means: by its short name, its full name, or its role in the name, as in
// app-worker. Without a name it is the first, which serves the website.
func Find(found []Part, app registry.App, wanted string) (Part, error) {
	if wanted == "" {
		return found[0], nil
	}

	names := make([]string, len(found))
	for i, part := range found {
		names[i] = part.ShortName(app)
		if wanted == names[i] || wanted == part.Name {
			return part, nil
		}
	}
	for i, name := range names {
		if strings.Contains("-"+name+"-", "-"+wanted+"-") {
			return found[i], nil
		}
	}

	return Part{}, fmt.Errorf("%s has no part %q. Its parts: %s", app.Label(), wanted, strings.Join(names, ", "))
}

// Of names an app's Deployments: those its install recorded, else those that follow the naming rule.
func Of(ctx context.Context, client kubernetes.Interface, app registry.App) ([]Part, error) {
	all, err := All(ctx, client, app)
	if err != nil {
		return nil, err
	}
	deployments := slices.DeleteFunc(all, func(part Part) bool { return part.Kind != Deployment })
	if len(deployments) == 0 {
		return nil, notFound(app)
	}

	return deployments, nil
}

// All names an app's Deployments and its StatefulSets, which keep their own disk, as a database does.
func All(ctx context.Context, client kubernetes.Interface, app registry.App) ([]Part, error) {
	if app.Namespace == "" {
		return nil, fmt.Errorf("%s has no namespace recorded, so its parts can't be found", app.Label())
	}

	record, err := ReadRecord(ctx, client, app)
	if err != nil {
		return nil, err
	}
	if known := record.parts(app, Deployment, StatefulSet); len(known) > 0 {
		return known, nil
	}

	deployments, err := client.AppsV1().Deployments(app.Namespace).List(ctx, metav1.ListOptions{})
	if err != nil {
		return nil, fmt.Errorf("list the app's parts: %w", err)
	}
	sets, err := client.AppsV1().StatefulSets(app.Namespace).List(ctx, metav1.ListOptions{})
	if err != nil {
		return nil, fmt.Errorf("list the app's parts: %w", err)
	}

	var named []Part
	add := func(kind, name string) {
		if name == app.Name || app.Instance != "" && strings.HasSuffix(name, "-"+app.Instance) {
			named = append(named, Part{kind, app.Namespace, name})
		}
	}
	for i := range deployments.Items {
		add(Deployment, deployments.Items[i].Name)
	}
	for i := range sets.Items {
		add(StatefulSet, sets.Items[i].Name)
	}
	if len(named) == 0 {
		return nil, notFound(app)
	}

	return named, nil
}

// Copies lists the pods of a Deployment, newest first, those on their way out included.
func Copies(ctx context.Context, client kubernetes.Interface, part Part) ([]corev1.Pod, error) {
	deployment, err := client.AppsV1().Deployments(part.Namespace).Get(ctx, part.Name, metav1.GetOptions{})
	if err != nil {
		return nil, fmt.Errorf("read %s: %w", part.Name, err)
	}
	if deployment.Spec.Selector == nil {
		return nil, errors.New(part.Name + " doesn't say which pods are its own")
	}

	pods, err := client.CoreV1().Pods(part.Namespace).List(ctx, metav1.ListOptions{
		LabelSelector: metav1.FormatLabelSelector(deployment.Spec.Selector),
	})
	if err != nil {
		return nil, fmt.Errorf("list the copies of %s: %w", part.Name, err)
	}
	slices.SortStableFunc(pods.Items, func(a, b corev1.Pod) int {
		return b.CreationTimestamp.Compare(a.CreationTimestamp.Time)
	})

	return pods.Items, nil
}

// Amounts is a limit on memory and on processor time, as Kubernetes writes them. An empty one is not set.
type Amounts struct {
	Memory string `json:"memory"`
	CPU    string `json:"cpu"`
}

// Record is what an app's install wrote down about itself. An app that isn't made from a package has none.
type Record struct {
	Applied []struct {
		Kind      string `json:"kind"`
		Name      string `json:"name"`
		Namespace string `json:"namespace"`
	} `json:"appliedResources"`
	// Chosen has the limits the owner set, and Package the app's own, by part and container.
	Chosen  map[string]Amounts `json:"limits"`
	Package map[string]Amounts `json:"package_limits"`
}

// ReadRecord reads an app's record. It is empty when there is none.
func ReadRecord(ctx context.Context, client kubernetes.Interface, app registry.App) (Record, error) {
	var record Record
	if app.Record == "" {
		return record, nil
	}

	object, err := client.CoreV1().ConfigMaps(app.Namespace).Get(ctx, app.Record, metav1.GetOptions{})
	if apierrors.IsNotFound(err) {
		return record, nil
	}
	if err != nil {
		return record, fmt.Errorf("read what the app's install created: %w", err)
	}
	if raw := object.Data["meta.json"]; raw != "" {
		if err := json.Unmarshal([]byte(raw), &record); err != nil {
			return record, fmt.Errorf("decode what the app's install created: %w", err)
		}
	}

	return record, nil
}

// Schedules names the jobs an app's install set to run at certain times. Only recorded ones count: another
// app in the same namespace can have its own.
func Schedules(ctx context.Context, client kubernetes.Interface, app registry.App) ([]Part, error) {
	record, err := ReadRecord(ctx, client, app)
	if err != nil {
		return nil, err
	}

	return record.parts(app, CronJob), nil
}

func (r Record) parts(app registry.App, kinds ...string) []Part {
	var found []Part
	for _, resource := range r.Applied {
		if !slices.Contains(kinds, resource.Kind) || resource.Name == "" {
			continue
		}
		one := Part{resource.Kind, resource.Namespace, resource.Name}
		if one.Namespace == "" {
			one.Namespace = app.Namespace
		}
		// Renters can change what is in their space, this record included. It must not lead out of it.
		if strings.HasPrefix(app.Namespace, RentedSpace) && one.Namespace != app.Namespace {
			continue
		}
		if !slices.Contains(found, one) {
			found = append(found, one)
		}
	}

	return found
}

func notFound(app registry.App) error {
	return fmt.Errorf("the parts of %s could not be found", app.Label())
}
