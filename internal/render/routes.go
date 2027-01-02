package render

import (
	"maps"
	"slices"
	"strings"

	"github.com/luchavez-technologies/larakube-go-cli/internal/appspec"
)

const (
	traefik = "traefik.ingress.kubernetes.io/router."
	rules   = traefik + "middlewares"
)

// routeNotes is how the router treats the app's addresses.
func (r *renderer) routeNotes() map[string]string {
	notes := map[string]string{traefik + "entrypoints": "websecure", traefik + "tls": "true"}
	if !r.install.Local {
		notes[traefik+"tls.certresolver"] = r.install.CertResolver
		if r.install.Proxied {
			notes["external-dns.alpha.kubernetes.io/cloudflare-proxied"] = "true"
		}
	}
	var first []string
	if r.install.VPNOnly {
		first = append(first, r.vpnRule())
	}
	if r.install.SignInRule != "" {
		first = append(first, r.install.SignInRule)
	}
	if len(first) > 0 {
		notes[rules] = strings.Join(first, ",")
	}

	return notes
}

func (r *renderer) vpnRule() string {
	if r.install.VPNRule != "" {
		return r.install.VPNRule
	}

	return r.namespace + "-" + r.spec.VPNMiddleware(r.install.Instance) + "@kubernetescrd"
}

// withRoutes adds a route for each of the app's addresses that its package doesn't route itself.
func (r *renderer) withRoutes(objects []Object) ([]Object, error) {
	routed := map[string]bool{}
	for _, object := range objects {
		if object["kind"] == "Ingress" {
			for _, rule := range appspec.List(object, "spec", "rules") {
				routed[appspec.String(rule, "host")] = true
			}
		}
	}

	names := r.spec.HostNames(r.install.Host, r.install.Hosts)
	for i, host := range r.spec.Hosts {
		wanted, err := r.facts.Holds(appspec.String(host["when"]))
		if err != nil {
			return nil, err
		}
		prefix := r.spec.Prefix(host)
		address, ok := names[prefix]
		if !ok {
			address = r.install.Host
		}
		if !wanted || routed[address] {
			continue
		}

		name, addresses := r.stem, []string{address}
		if i == 0 {
			for _, alias := range r.install.Aliases {
				if !slices.Contains(addresses, alias) {
					addresses = append(addresses, alias)
				}
			}
		} else {
			name += "-" + prefix
		}
		notes, err := r.hostNotes(host)
		if err != nil {
			return nil, err
		}
		metadata := r.metadata(name)
		metadata["annotations"] = plain(notes)

		var perAddress, all []any
		for _, address := range addresses {
			all = append(all, address)
			perAddress = append(perAddress, map[string]any{"host": address, "http": map[string]any{"paths": r.paths(host)}})
		}
		objects = append(objects, Object{
			"apiVersion": "networking.k8s.io/v1", "kind": "Ingress", "metadata": metadata,
			"spec": map[string]any{"rules": perAddress, "tls": []any{map[string]any{"hosts": all}}},
		})
	}

	return objects, nil
}

// paths sends each path of an address to a port. A path is "/x", or {path: /x, port: 3001}.
func (r *renderer) paths(host map[string]any) []any {
	service := r.stem
	if component := appspec.String(host["service"]); component != "" {
		service = r.spec.PartName(r.install.Instance, component)
	}
	mainPort, ok := host["port"].(int64)
	if !ok {
		mainPort = 80
	}
	declared, ok := host["paths"].([]any)
	if !ok {
		declared = []any{textOr(host["paths"], "/")}
	}

	result := make([]any, 0, len(declared))
	for _, entry := range declared {
		path, port := appspec.Text(entry), mainPort
		if inside := appspec.Map(entry); inside != nil {
			path = textOr(inside["path"], "/")
			if own, ok := inside["port"].(int64); ok {
				port = own
			}
		}
		result = append(result, map[string]any{
			"path": path, "pathType": "Prefix",
			"backend": map[string]any{"service": map[string]any{"name": service, "port": map[string]any{"number": port}}},
		})
	}

	return result
}

// hostNotes adds an address's own rules after the VPN and sign-in ones, so none of them runs before a
// visitor is let in.
func (r *renderer) hostNotes(host map[string]any) (map[string]string, error) {
	notes := maps.Clone(r.routeNotes())
	var all []string
	if notes[rules] != "" {
		all = strings.Split(notes[rules], ",")
	}
	for _, entry := range appspec.List(host["middlewares"]) {
		name := appspec.String(entry)
		if name == "" {
			continue
		}
		name, err := r.fill(name)
		if err != nil {
			return nil, err
		}
		if rule := r.namespace + "-" + name + "@kubernetescrd"; !slices.Contains(all, rule) {
			all = append(all, rule)
		}
	}
	if len(all) > 0 {
		notes[rules] = strings.Join(all, ",")
	}

	return notes, nil
}

// withVPNRule ships the app's own VPN rule. The router refuses a route that names one that doesn't exist.
func (r *renderer) withVPNRule(objects []Object) []Object {
	name := r.spec.VPNMiddleware(r.install.Instance)
	if !r.install.VPNOnly || r.install.VPNRule != "" || find(objects, "Middleware", name) != nil {
		return objects
	}

	return append(objects, Object{
		"apiVersion": "traefik.io/v1alpha1", "kind": "Middleware", "metadata": r.metadata(name),
		// People on the VPN, and the cluster's own pods and services, which a VPN gateway is one of.
		"spec": map[string]any{"ipAllowList": map[string]any{"sourceRange": []any{
			"100.64.0.0/10", "10.42.0.0/16", "10.43.0.0/16", "10.0.0.0/8", "127.0.0.1/32",
		}}},
	})
}
