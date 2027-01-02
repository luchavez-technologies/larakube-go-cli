// Package render turns an app's package into the Kubernetes objects that run it on one server. It
// works on files only and changes nothing.
package render

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"

	"go.yaml.in/yaml/v3"

	"github.com/luchavez-technologies/larakube-go-cli/internal/appspec"
)

const (
	labelPrefix    = "luchtech.dev/"
	componentLabel = labelPrefix + "component"
	guestPrefix    = "larakube-guest-"
	longestLabel   = 63
)

var (
	betweenDocuments = regexp.MustCompile(`(?m)^---\s*$`)
	guestName        = regexp.MustCompile(`^[a-z0-9]{4,32}$`)
)

// ErrNeedsVPS means the app opens a range of ports, which a managed cluster can't do.
var ErrNeedsVPS = errors.New("the app needs a server of its own, because a managed cluster can't open a range of ports")

// Object is one Kubernetes object, as plain data.
type Object = map[string]any

// Install is where and how an app is installed.
type Install struct {
	// Host is the app's main address and Aliases its extra ones. Hosts names others by their prefix.
	Host    string
	Aliases []string
	Hosts   map[string]string
	// Instance tells two installs of one app apart. It may be empty.
	Instance string
	// Local means a cluster on someone's own computer, which makes its own certificates.
	Local bool
	// Managed means a cluster a provider runs, and Provider is which.
	Managed  bool
	Provider string
	// Guest is the renter whose space the app is in, or empty.
	Guest string
	// Inputs is the owner's answers.
	Inputs map[string]any
	// Bindings is what the server gave the app, by what it asked for.
	Bindings map[string]any
	// Volumes is how big each volume is.
	Volumes map[string]string
	// SharedNamespace is where the services that every app shares live.
	SharedNamespace string
	// CertResolver is how the router gets certificates.
	CertResolver string
	// VPNOnly lets in only people on the VPN. VPNRule is the router's rule for that, when it isn't the app's own.
	VPNOnly bool
	VPNRule string
	// SignInRule is the router's rule that asks people to sign in first, or empty.
	SignInRule string
	// Proxied means Cloudflare stands in front of the address.
	Proxied bool
	// WithoutDigests leaves out the digests that pin each image.
	WithoutDigests bool
	// LoginSums is a hash of each Secret with a login, by name. A changed one restarts the parts that read it.
	LoginSums map[string]string
	// Limits is the most the owner lets each part use, by part: web/app.
	Limits map[string]Limit
}

// renderer holds what every step needs to know about one install.
type renderer struct {
	spec      *appspec.Spec
	install   Install
	namespace string
	stem      string
	inputs    map[string]any
	facts     appspec.Facts
	labels    map[string]string
	values    map[string]string
}

// Render prepares every object of an app for one install, in the order they are applied.
func Render(spec *appspec.Spec, install Install) ([]Object, error) {
	if install.Managed && spec.NeedsVPS() {
		return nil, ErrNeedsVPS
	}
	r := &renderer{spec: spec, install: install, namespace: Namespace(spec, install.Guest), stem: spec.PartName(install.Instance, ""), inputs: spec.DefaultInputs()}
	if install.Guest != "" && !guestName.MatchString(install.Guest) {
		return nil, fmt.Errorf("%q is not the name of a rented space", install.Guest)
	}
	for key, value := range install.Inputs {
		r.inputs[key] = value
	}
	r.labels = Labels(spec, install.Instance)
	r.values = r.placeholders()
	r.facts = r.whatIsTrue()

	objects, err := r.packaged()
	if err != nil {
		return nil, err
	}
	objects = r.withDefaults(objects)
	r.stampLogins(objects)
	if objects, err = r.withRoutes(objects); err != nil {
		return nil, err
	}
	objects = r.withVPNRule(objects)
	objects = r.withPorts(objects)
	if objects, err = r.withSetup(objects); err != nil {
		return nil, err
	}
	if appspec.String(install.Bindings["headless_chrome"], "source") == "own" {
		objects = append(objects, r.browser()...)
	}
	applyLimits(objects, install.Instance, install.Limits)
	for _, object := range objects {
		fitLabels(object, false)
	}

	return objects, nil
}

// Labels is what every object of an install carries, so it can be found again.
func Labels(spec *appspec.Spec, instance string) map[string]string {
	labels := map[string]string{labelPrefix + "managed-by": "larakube", labelPrefix + "tool": spec.Slug, componentLabel: spec.MainComponent()}
	if instance != "" {
		labels[labelPrefix+"instance"] = instance
	}

	return labels
}

// Namespace is where an app lives: its own, or the space of the renter it is for.
func Namespace(spec *appspec.Spec, guest string) string {
	if guest != "" {
		return guestPrefix + guest
	}

	return spec.Namespace
}

// packaged is the objects in the package's own files.
func (r *renderer) packaged() ([]Object, error) {
	var objects []Object
	for _, file := range r.spec.Manifests {
		wanted, err := r.facts.Holds(file.When)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", file.File, err)
		}
		if !wanted {
			continue
		}
		raw, err := r.spec.ReadFile(file.File)
		if err != nil {
			return nil, err
		}
		filled, err := r.fillManifest(string(raw))
		if err != nil {
			return nil, fmt.Errorf("%s: %w", file.File, err)
		}
		found, err := readObjects(filled)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", file.File, err)
		}
		if !file.Patch {
			objects = append(objects, found...)

			continue
		}
		for _, patch := range found {
			if err := applyPatch(objects, patch); err != nil {
				return nil, fmt.Errorf("%s: %w", file.File, err)
			}
		}
	}

	return objects, nil
}

func readObjects(text string) ([]Object, error) {
	var objects []Object
	for _, document := range betweenDocuments.Split(text, -1) {
		if strings.TrimSpace(document) == "" {
			continue
		}
		var node yaml.Node
		if err := yaml.Unmarshal([]byte(document), &node); err != nil {
			return nil, err
		}
		if node.Kind != yaml.DocumentNode {
			return nil, errors.New("a part of the file has nothing in it but comments")
		}
		value, err := appspec.Value(&node)
		if err != nil {
			return nil, err
		}
		object, ok := value.(map[string]any)
		if !ok {
			return nil, errors.New("a part of the file is not a mapping")
		}
		objects = append(objects, object)
	}

	return objects, nil
}

// whatIsTrue is what the package's conditions can ask about.
func (r *renderer) whatIsTrue() appspec.Facts {
	kind := "vps"
	if r.install.Managed {
		kind = "managed"
	}
	facts := appspec.Facts{Inputs: r.inputs, Cluster: map[string]any{"type": kind, "provider": r.install.Provider}, Requires: map[string]any{}}
	for name := range r.spec.Requires {
		binding := appspec.Map(r.install.Bindings[name])
		given := map[string]any{"enabled": binding != nil, "engine": "", "source": ""}
		if binding != nil {
			given["engine"] = r.values["requires."+name+".engine"]
			given["source"] = textOr(binding["source"], "commons")
		}
		facts.Requires[name] = given
		facts.Cluster["has_"+name] = binding != nil
	}

	return facts
}

func (r *renderer) metadata(name string) map[string]any {
	return map[string]any{"name": name, "namespace": r.namespace, "labels": plain(r.labels)}
}

// fitLabels shortens label values over Kubernetes' 63 characters. Labels and the selectors that look for
// them get the same short form, so they still match.
func fitLabels(value any, labels bool) {
	switch value := value.(type) {
	case []any:
		for _, item := range value {
			fitLabels(item, false)
		}
	case map[string]any:
		for key, inside := range value {
			if text, ok := inside.(string); ok && labels {
				value[key] = fitLabel(text)

				continue
			}
			fitLabels(inside, key == "labels" || key == "matchLabels" || (key == "selector" && onlyText(inside)))
		}
	}
}

func fitLabel(value string) string {
	if len(value) <= longestLabel {
		return value
	}

	return strings.TrimRight(value[:56], "-_.") + "-" + sum(value)[:6]
}

func onlyText(value any) bool {
	inside, ok := value.(map[string]any)
	for _, item := range inside {
		if _, text := item.(string); !text {
			return false
		}
	}

	return ok && len(inside) > 0
}

// containers is every container of a workload, those that run first included.
func containers(object Object) []map[string]any {
	var result []map[string]any
	for _, list := range []string{"containers", "initContainers"} {
		for _, item := range appspec.List(object, "spec", "template", "spec", list) {
			if container := appspec.Map(item); container != nil {
				result = append(result, container)
			}
		}
	}

	return result
}

func isWorkload(object Object) bool {
	return slices.Contains([]string{"Deployment", "StatefulSet", "DaemonSet"}, appspec.String(object["kind"]))
}

func find(objects []Object, kind, name string) Object {
	for _, object := range objects {
		if object["kind"] == kind && appspec.String(object, "metadata", "name") == name {
			return object
		}
	}

	return nil
}

// annotatePods adds a note to a workload's pods. A changed note makes Kubernetes start new ones.
func annotatePods(object Object, key, value string) {
	inside(inside(inside(inside(object, "spec"), "template"), "metadata"), "annotations")[key] = value
}

// inside is the mapping under a key, made when it isn't there.
func inside(value map[string]any, key string) map[string]any {
	found := appspec.Map(value[key])
	if found == nil {
		found = map[string]any{}
		value[key] = found
	}

	return found
}

// plain is a fresh copy of some text by name, so two objects never share one.
func plain(from map[string]string) map[string]any {
	result := make(map[string]any, len(from))
	for key, value := range from {
		result[key] = value
	}

	return result
}

func textOr(value any, otherwise string) string {
	if value == nil {
		return otherwise
	}

	return appspec.Text(value)
}

func sum(text string) string {
	hash := sha256.Sum256([]byte(text))

	return hex.EncodeToString(hash[:])
}
