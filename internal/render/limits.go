package render

import (
	"strings"

	"k8s.io/apimachinery/pkg/api/resource"

	"github.com/luchavez-technologies/larakube-go-cli/internal/appspec"
)

// Limit is the most memory and processor time a part may use. An empty one is the package's own.
type Limit struct{ Memory, CPU string }

// applyLimits lays the owner's limits over the package's. One for a part this version doesn't have is left out.
func applyLimits(objects []Object, instance string, limits map[string]Limit) {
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
			limit := limits[workload+"/"+appspec.String(container["name"])]
			// A part that reserves nothing gets a small reservation: without one, Kubernetes reserves the whole limit.
			setLimit(container, "memory", limit.Memory, "64Mi")
			setLimit(container, "cpu", limit.CPU, "50m")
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
