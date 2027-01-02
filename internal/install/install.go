// Package install puts an app on a server, or updates one that is there. It looks for every reason to stop before
// it makes anything, and a second run finishes what a first one couldn't.
package install

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"slices"
	"strings"
	"time"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/dynamic"
	"k8s.io/client-go/kubernetes"

	"github.com/luchavez-technologies/larakube-go-cli/internal/apply"
	"github.com/luchavez-technologies/larakube-go-cli/internal/appspec"
	"github.com/luchavez-technologies/larakube-go-cli/internal/certificates"
	"github.com/luchavez-technologies/larakube-go-cli/internal/commons"
	"github.com/luchavez-technologies/larakube-go-cli/internal/lifecycle"
	"github.com/luchavez-technologies/larakube-go-cli/internal/logins"
	"github.com/luchavez-technologies/larakube-go-cli/internal/parts"
	"github.com/luchavez-technologies/larakube-go-cli/internal/record"
	"github.com/luchavez-technologies/larakube-go-cli/internal/registry"
	"github.com/luchavez-technologies/larakube-go-cli/internal/render"
	"github.com/luchavez-technologies/larakube-go-cli/internal/rollout"
	"github.com/luchavez-technologies/larakube-go-cli/internal/space"
)

const (
	setupWithin   = 3 * time.Minute
	restartWithin = 5 * time.Minute
	mostAliases   = 5
)

// ErrNotYet means the app needs something that only the LaraKube CLI can do so far.
var ErrNotYet = errors.New("this program can't install the app yet")

// Server is where the app goes.
type Server struct {
	Client  kubernetes.Interface
	Objects dynamic.Interface
	Kinds   meta.RESTMapper
	Exec    commons.Exec
	// HTTP reaches the DNS provider.
	HTTP *http.Client
}

// Run installs or updates an app. An update keeps the answers, the services, the extra addresses and the limits
// that the app has, where wanted doesn't name others.
func (s Server) Run(ctx context.Context, spec *appspec.Spec, wanted render.Install, report lifecycle.Report) (registry.App, error) {
	namespace := render.Namespace(spec, wanted.Guest)
	app := registry.App{Name: spec.Slug, Instance: wanted.Instance, Host: wanted.Host, Namespace: namespace, Version: spec.AppVersion, Record: record.Name(spec, wanted.Instance)}
	if err := possible(spec, wanted); err != nil {
		return app, err
	}
	_, before, err := record.Load(ctx, s.Client, namespace, app.Record)
	if err != nil {
		return app, err
	}
	if wanted, err = withKept(wanted, before); err != nil {
		return app, err
	}
	app.Aliases = wanted.Aliases
	if wanted.CertResolver, err = s.checkAddresses(ctx, spec, wanted, before != nil); err != nil {
		return app, err
	}
	if before != nil && critical(spec) {
		if err := s.healthy(ctx, before.Applied); err != nil {
			return app, err
		}
	}

	report("Preparing its settings and logins")
	if err := s.prepare(ctx, spec, wanted, namespace); err != nil {
		return app, err
	}
	if wanted.Bindings, err = s.keepOutsideLogins(ctx, spec, wanted, namespace); err != nil {
		return app, err
	}
	if wanted.Guest != "" && spec.Requires[browserKey] != nil {
		if wanted.Bindings, err = s.ownBrowser(ctx, spec, wanted, namespace); err != nil {
			return app, err
		}
	}
	shared := commons.Server{Client: s.Client, Objects: s.Objects, Exec: s.Exec, Local: wanted.Local}
	wanted.Bindings, err = shared.Allocate(ctx, commons.Request{
		Spec: spec, Namespace: namespace, Instance: wanted.Instance, Inputs: answers(spec, wanted), Bindings: wanted.Bindings, New: before == nil && !wanted.Local,
	})
	if err != nil {
		return app, err
	}
	if wanted.LoginSums, err = s.loginSums(ctx, namespace, wanted.Bindings); err != nil {
		return app, err
	}

	objects, err := render.Render(spec, wanted)
	if err != nil {
		return app, err
	}
	if err := space.Fits(ctx, s.Client, namespace, objects, spec.Slug, wanted.Instance); err != nil {
		return app, err
	}
	if err := s.start(ctx, spec, wanted.Instance, namespace, objects, report); err != nil {
		return app, err
	}
	if critical(spec) {
		report("Waiting until it runs")
		if err := rollout.Wait(ctx, s.Client, record.Created(objects, namespace), restartWithin); err != nil {
			return app, err
		}
	}

	return app, s.remember(ctx, spec, wanted, app, before, objects)
}

// possible stops at what this program doesn't do yet, so no app is ever half installed by it.
func possible(spec *appspec.Spec, wanted render.Install) error {
	reason := ""
	switch {
	case startsSpecially(spec):
		reason = "other apps use it, and it needs first steps of its own"
	case spec.NeedsSignIn():
		reason = "it needs sign-in before it starts"
	case len(spec.NeedsApps()) > 0:
		reason = "it needs another app"
	}
	if reason != "" {
		return fmt.Errorf("%w: %s", ErrNotYet, reason)
	}
	if wanted.Host == "" {
		return errors.New("an app needs an address")
	}

	return nil
}

func withKept(wanted render.Install, before *record.Details) (render.Install, error) {
	if before != nil {
		wanted.Inputs = over(before.Inputs, wanted.Inputs)
		wanted.Bindings = over(before.Bindings, wanted.Bindings)
		if wanted.Aliases == nil {
			wanted.Aliases = before.Aliases
		}
		if wanted.Limits == nil {
			wanted.Limits = map[string]render.Limit{}
			for part, limit := range before.Limits {
				wanted.Limits[part] = render.Limit(limit)
			}
		}
	}

	aliases := []string{}
	for _, alias := range wanted.Aliases {
		alias = strings.ToLower(strings.TrimSpace(alias))
		if alias != "" && !strings.EqualFold(alias, wanted.Host) && !slices.Contains(aliases, alias) {
			aliases = append(aliases, alias)
		}
	}
	if len(aliases) > mostAliases {
		return wanted, fmt.Errorf("an app can have %d extra addresses at most", mostAliases)
	}
	wanted.Aliases = aliases

	return wanted, nil
}

// over lays some values over others and changes neither.
func over(under, top map[string]any) map[string]any {
	all := map[string]any{}
	maps.Copy(all, under)
	maps.Copy(all, top)

	return all
}

func answers(spec *appspec.Spec, wanted render.Install) map[string]any {
	return over(spec.DefaultInputs(), wanted.Inputs)
}

// checkAddresses stops when something else answers on one of the addresses, or when the server can't get a
// certificate for one. It returns how it will get them.
func (s Server) checkAddresses(ctx context.Context, spec *appspec.Spec, wanted render.Install, installed bool) (string, error) {
	addresses := append([]string{wanted.Host}, wanted.Aliases...)
	for _, name := range spec.HostNames(wanted.Host, wanted.Hosts) {
		if !slices.Contains(addresses, name) {
			addresses = append(addresses, name)
		}
	}
	if err := record.AddressesFree(ctx, s.Client, spec.Slug, wanted.Instance, addresses); err != nil {
		return "", err
	}
	if wanted.Local {
		return wanted.CertResolver, nil
	}

	return certificates.Server{Client: s.Client, HTTP: s.HTTP}.Method(ctx, addresses, installed)
}

// prepare makes what the app reads when it starts: a place for the owner's settings, and its own logins.
func (s Server) prepare(ctx context.Context, spec *appspec.Spec, wanted render.Install, namespace string) error {
	if wanted.Guest == "" {
		_, err := s.Client.CoreV1().Namespaces().Create(ctx, &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: namespace}}, metav1.CreateOptions{})
		if err != nil && !apierrors.IsAlreadyExists(err) {
			return fmt.Errorf("make the app's namespace: %w", err)
		}
	}

	about := metav1.ObjectMeta{Name: spec.TokenName("custom", wanted.Instance, ""), Namespace: namespace, Labels: render.Labels(spec, wanted.Instance)}
	_, err := s.Client.CoreV1().ConfigMaps(namespace).Create(ctx, &corev1.ConfigMap{ObjectMeta: about}, metav1.CreateOptions{})
	if err != nil && !apierrors.IsAlreadyExists(err) {
		return fmt.Errorf("make a place for its settings: %w", err)
	}
	_, err = s.Client.CoreV1().Secrets(namespace).Create(ctx, &corev1.Secret{ObjectMeta: about}, metav1.CreateOptions{})
	if err != nil && !apierrors.IsAlreadyExists(err) {
		return fmt.Errorf("make a place for its settings: %w", err)
	}

	return s.keepLogins(ctx, spec, wanted, namespace)
}

func (s Server) keepLogins(ctx context.Context, spec *appspec.Spec, wanted render.Install, namespace string) error {
	if len(spec.Secrets) == 0 {
		return nil
	}
	secrets := s.Client.CoreV1().Secrets(namespace)
	name := spec.CredentialsSecret(wanted.Instance)
	kept, err := secrets.Get(ctx, name, metav1.GetOptions{})
	missing := apierrors.IsNotFound(err)
	if err != nil && !missing {
		return fmt.Errorf("read the app's logins: %w", err)
	}
	has := map[string]string{}
	if !missing {
		for key, value := range kept.Data {
			has[key] = string(value)
		}
	}
	kind := "vps"
	if wanted.Managed {
		kind = "managed"
	}
	facts := appspec.Facts{Inputs: answers(spec, wanted), Cluster: map[string]any{"type": kind, "provider": wanted.Provider}}
	all, changed, err := logins.Make(spec, facts, has, time.Now())
	if err != nil {
		return fmt.Errorf("make the app's logins: %w", err)
	}
	if len(all) == 0 || !changed && !missing {
		return nil
	}

	data := map[string][]byte{}
	for key, value := range all {
		data[key] = []byte(value)
	}
	if missing {
		_, err = secrets.Create(ctx, &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: namespace, Labels: render.Labels(spec, wanted.Instance)}, Data: data}, metav1.CreateOptions{})
	} else {
		// The version it was read at goes along, so a login saved in between is never lost.
		kept.Data = data
		_, err = secrets.Update(ctx, kept, metav1.UpdateOptions{})
	}
	if err != nil {
		return fmt.Errorf("keep the app's logins: %w", err)
	}

	return nil
}

// loginSums is a hash of each login that the shared services gave. The LaraKube CLI works it out the same way, so
// an app doesn't restart only because the other program updated it.
func (s Server) loginSums(ctx context.Context, namespace string, bindings map[string]any) (map[string]string, error) {
	sums := map[string]string{}
	for _, binding := range bindings {
		name := appspec.String(binding, "credentials_secret")
		source := appspec.String(binding, "source")
		if name == "" || source != "" && source != "commons" {
			continue
		}
		secret, err := s.Client.CoreV1().Secrets(namespace).Get(ctx, name, metav1.GetOptions{})
		if err != nil {
			return nil, fmt.Errorf("read a login of the app: %w", err)
		}
		raw, err := json.Marshal(secret.Data)
		if err != nil {
			return nil, err
		}
		if len(secret.Data) == 0 {
			raw = []byte("[]")
		}
		sum := sha256.Sum256([]byte(strings.ReplaceAll(string(raw), "/", `\/`)))
		sums[name] = hex.EncodeToString(sum[:])
	}

	return sums, nil
}

func (s Server) start(ctx context.Context, spec *appspec.Spec, instance, namespace string, objects []render.Object, report lifecycle.Report) error {
	report("Starting it")
	setup := spec.TokenName("setup", instance, "")
	onServer := apply.Server{Client: s.Client, Objects: s.Objects, Kinds: s.Kinds}
	if err := onServer.Apply(ctx, objects, namespace, setup); err != nil {
		return err
	}
	if len(spec.Steps) == 0 {
		return nil
	}

	report("Setting it up")
	if err := onServer.WaitForJob(ctx, namespace, setup, setupWithin); err != nil {
		return fmt.Errorf("set up the app: %w", err)
	}
	if !spec.RestartsAfterSetup {
		return nil
	}
	for _, object := range objects {
		if object["kind"] != "Deployment" {
			continue
		}
		part := parts.Part{Kind: "Deployment", Namespace: namespace, Name: appspec.String(object, "metadata", "name")}
		if _, err := lifecycle.RestartPart(ctx, s.Client, part, restartWithin, report); err != nil {
			return fmt.Errorf("restart %s after its setup: %w", part.Name, err)
		}
	}

	return nil
}

// remember removes what the version before left behind, then writes down what is there now. In that order, a run
// that stops halfway still knows what to remove the next time.
func (s Server) remember(ctx context.Context, spec *appspec.Spec, wanted render.Install, app registry.App, before *record.Details, objects []render.Object) error {
	details := record.Details{
		Version: spec.Version, Inputs: wanted.Inputs, Bindings: wanted.Bindings, ClusterType: "vps",
		Aliases: wanted.Aliases, Applied: record.Created(objects, app.Namespace),
	}
	if wanted.Managed {
		details.ClusterType = "managed"
	}
	if wanted.Provider != "" {
		details.Provider = &wanted.Provider
	}
	if before != nil {
		details.DeploysFrom = before.DeploysFrom
		if err := (apply.Server{Client: s.Client, Objects: s.Objects, Kinds: s.Kinds}).Remove(ctx, record.Leftovers(before.Applied, details.Applied)); err != nil {
			return fmt.Errorf("remove what the last version left: %w", err)
		}
	}
	if len(wanted.Limits) > 0 {
		own := wanted
		own.Limits = nil
		plain, err := render.Render(spec, own)
		if err != nil {
			return err
		}
		details.Limits = asRecord(wanted.Limits)
		details.PackageLimits = asRecord(render.PackageLimits(plain, wanted.Instance, wanted.Limits))
	}
	if err := record.Save(ctx, s.Client, app.Namespace, wanted.Instance, render.Labels(spec, wanted.Instance), spec, details); err != nil {
		return err
	}

	return registry.Add(ctx, s.Client, registry.Entry{App: app, Package: spec.Version, Guest: wanted.Guest})
}

func asRecord(limits map[string]render.Limit) map[string]record.Limit {
	all := map[string]record.Limit{}
	for part, limit := range limits {
		all[part] = record.Limit(limit)
	}

	return all
}
