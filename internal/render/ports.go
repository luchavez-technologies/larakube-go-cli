package render

import (
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"

	"github.com/luchavez-technologies/larakube-go-cli/internal/appspec"
)

const longestPortName = 15

// openPort is one port of a part, after its ranges are written out.
type openPort struct {
	name, protocol string
	port, target   int64
	keepAddress    bool
}

// withPorts opens the ports the app needs beside its web address: on the server itself, or through the
// provider's load balancer on a managed cluster.
func (r *renderer) withPorts(objects []Object) []Object {
	var components []string
	for _, port := range r.spec.Ports {
		if !slices.Contains(components, port.Component) {
			components = append(components, port.Component)
		}
	}
	for _, component := range components {
		open := openPorts(r.spec.Ports, component)
		if len(open) == 0 {
			continue
		}
		selector := r.openOnPart(objects, component, open)
		name := r.spec.TokenName("ports", r.install.Instance, component)
		if find(objects, "Service", name) == nil {
			objects = append(objects, r.portService(name, component, selector, open))
		}
	}

	return objects
}

func openPorts(declared []appspec.Port, component string) []openPort {
	var open []openPort
	for _, port := range declared {
		if port.Component != component {
			continue
		}
		protocol := "TCP"
		if port.Protocol == "udp" {
			protocol = "UDP"
		}
		if port.Range == "" {
			open = append(open, openPort{port.Name, protocol, port.Port, port.Target, port.PreserveClientIP})

			continue
		}
		from, to, _ := strings.Cut(port.Range, "-")
		first, err := strconv.ParseUint(from, 10, 16)
		last, lastErr := strconv.ParseUint(to, 10, 16)
		if err != nil || lastErr != nil {
			continue
		}
		for number := int64(first); number <= int64(last); number++ { //nolint:gosec // A port has 16 bits.
			suffix := fmt.Sprintf("-%d", number)
			base := port.Name[:min(len(port.Name), longestPortName-len(suffix))]
			open = append(open, openPort{strings.TrimRight(base, "-") + suffix, protocol, number, number, port.PreserveClientIP})
		}
	}

	return open
}

// openOnPart writes the ports on the container that listens to them, and returns what picks out its pods.
func (r *renderer) openOnPart(objects []Object, component string, open []openPort) map[string]any {
	stem := r.spec.PartName(r.install.Instance, component)
	selector := map[string]any{"app": stem}
	for _, object := range objects {
		name := appspec.String(object, "metadata", "name")
		onlyPart := len(r.spec.Components) == 1 && name == r.stem
		if (object["kind"] != "Deployment" && object["kind"] != "StatefulSet") || (name != stem && !onlyPart) {
			continue
		}
		if labels := appspec.Map(object, "spec", "selector", "matchLabels"); len(labels) > 0 {
			selector = maps.Clone(labels)
		}
		list := appspec.List(object, "spec", "template", "spec", "containers")
		if len(list) == 0 {
			break
		}
		at := max(0, slices.IndexFunc(list, func(item any) bool { return appspec.String(item, "name") == component }))
		if container := appspec.Map(list[at]); container != nil {
			container["ports"] = mergePorts(appspec.List(container["ports"]), open, !r.install.Managed)
		}

		break
	}

	return selector
}

func mergePorts(existing []any, open []openPort, onServer bool) []any {
	result := slices.Clone(existing)
	for _, port := range open {
		entry := map[string]any{"name": port.name, "containerPort": port.target, "protocol": port.protocol}
		if onServer {
			entry["hostPort"] = port.port
		}
		at := slices.IndexFunc(result, func(item any) bool {
			return appspec.At(item, "containerPort") == port.target && strings.EqualFold(textOr(appspec.At(item, "protocol"), "TCP"), port.protocol)
		})
		if at >= 0 {
			result[at] = entry
		} else {
			result = append(result, entry)
		}
	}

	return result
}

func (r *renderer) portService(name, component string, selector map[string]any, open []openPort) Object {
	metadata := r.metadata(name)
	appspec.Map(metadata["labels"])[componentLabel] = component
	list := make([]any, 0, len(open))
	for _, port := range open {
		list = append(list, map[string]any{"name": port.name, "protocol": port.protocol, "port": port.port, "targetPort": port.target})
	}
	spec := map[string]any{"type": "ClusterIP", "selector": selector, "ports": list}
	if r.install.Managed {
		spec["type"] = "LoadBalancer"
		if slices.ContainsFunc(open, func(port openPort) bool { return port.keepAddress }) {
			spec["externalTrafficPolicy"] = "Local"
		}
		r.tuneLoadBalancer(metadata, spec, open)
	}

	return Object{"apiVersion": "v1", "kind": "Service", "metadata": metadata, "spec": spec}
}

// tuneLoadBalancer sets what each provider needs before its load balancer passes UDP on.
func (r *renderer) tuneLoadBalancer(metadata, spec map[string]any, open []openPort) {
	tcp, udp := map[int64]bool{}, map[int64]bool{}
	for _, port := range open {
		if port.protocol == "UDP" {
			udp[port.port] = true
		} else {
			tcp[port.port] = true
		}
	}
	if len(udp) == 0 {
		return
	}

	const beta = "service.beta.kubernetes.io/"
	switch strings.ToLower(r.install.Provider) {
	case "eks", "aws":
		notes := map[string]any{beta + "aws-load-balancer-type": "nlb"}
		for port := range udp {
			if tcp[port] {
				notes[beta+"aws-load-balancer-enable-tcp-udp-listener"] = "true"
			}
		}
		metadata["annotations"] = notes
	case "gke", "gcp":
		if len(tcp) > 0 {
			spec["loadBalancerClass"] = "networking.gke.io/l4-regional-external"
		}
	case "doks", "do":
		metadata["annotations"] = map[string]any{beta + "do-loadbalancer-healthcheck-protocol": "tcp"}
	}
}
