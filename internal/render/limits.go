package render

import (
	"strings"

	"k8s.io/apimachinery/pkg/api/resource"

	"github.com/luchavez-technologies/larakube-go-cli/internal/appspec"
)

// Limit is the most memory and processor time a part may use. An empty one is the package's own.
type Limit struct{ Memory, CPU string }

// PackageLimits is what the package itself allows each part, for the parts an owner gave a limit. It needs
// objects that were rendered without the owner's.
func PackageLimits(objects []Object, instance string, chosen map[string]Limit) map[string]Limit {
	own := map[string]Limit{}
	eachPart(objects, instance, func(part string, container map[string]any) {
		limits := appspec.Map(container, "resources", "limits")
		limit := Limit{Memory: appspec.Text(limits["memory"]), CPU: appspec.Text(limits["cpu"])}
		if _, ok := chosen[part]; ok && limit != (Limit{}) {
			own[part] = limit
		}
	})

	return own
}

// applyLimits lays the owner's limits over the package's. One for a part this version doesn't have is left out.
func applyLimits(objects []Object, instance string, limits map[string]Limit) {
	eachPart(objects, instance, func(part string, container map[string]any) {
		limit := limits[part]
		// A part that reserves nothing gets a small reservation: without one, Kubernetes reserves the whole limit.
		setLimit(container, "memory", limit.Memory, "64Mi")
		setLimit(container, "cpu", limit.CPU, "50m")
	})
}

// eachPart goes through the containers that keep running, by the names an owner knows them by: web/app.
func eachPart(objects []Object, instance string, do func(part string, container map[string]any)) {
	for _, object := range objects {
		if object["kind"] != "Deployment" && object["kind"] != "StatefulSet" {
			continue
		}
		workload := appspec.String(object, "metadata", "name")
		if instance != "" {
			workload = strings.TrimSuffix(workload, "-"+instance)
		}
		for _, item := range appspec.List(object, "spec", "template", "spec", "containers") {
			container := appspec.Map(item)
			do(workload+"/"+appspec.String(container["name"]), container)
		}
	}
}

func setLimit(container map[string]any, what, limit, small string) {
	if limit == "" {
		return
	}
	resources := inside(container, "resources")
	requests := inside(resources, "requests")
	request := textOr(requests[what], small)
	if more(request, limit) {
		request = limit
	}
	requests[what] = request
	inside(resources, "limits")[what] = limit
}

func more(a, b string) bool {
	left, leftErr := resource.ParseQuantity(a)
	right, rightErr := resource.ParseQuantity(b)

	return leftErr == nil && rightErr == nil && left.Cmp(right) > 0
}
