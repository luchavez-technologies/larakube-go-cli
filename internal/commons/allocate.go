package commons

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/luchavez-technologies/larakube-go-cli/internal/appspec"
)

const (
	sqlite  = "sqlite"
	browser = "headless-shell"
)

// Request is an app that is being installed, and what it already has.
type Request struct {
	Spec                *appspec.Spec
	Namespace, Instance string
	// Inputs is the owner's answers, with the package's own where they gave none.
	Inputs map[string]any
	// Bindings is what the app has already, by what it asks for. None of it changes.
	Bindings map[string]any
	// New means a first install, which is stopped when people couldn't open the app's files.
	New bool
}

// offer is a service the server shares.
type offer struct {
	Enabled bool
	Host    string
}

// choice is the shared service that one thing an app asks for will come from.
type choice struct{ name, kind, service string }

// Allocate gives an app everything it asks of the shared services, and answers with what the renderer needs to
// know about each. It chooses all of them before it makes any, so an app that can't have one leaves nothing.
func (s Server) Allocate(ctx context.Context, request Request) (map[string]any, error) {
	has := maps.Clone(request.Bindings)
	if has == nil {
		has = map[string]any{}
	}
	offers, installed, err := s.offers(ctx)
	if err != nil {
		return nil, err
	}
	var choices []choice
	for _, name := range slices.Sorted(maps.Keys(request.Spec.Requires)) {
		chosen, err := request.choose(name, offers, installed)
		if err != nil {
			return nil, err
		}
		if chosen != nil {
			choices = append(choices, *chosen)
		}
	}

	for _, chosen := range choices {
		given, err := s.give(ctx, request, chosen, offers)
		if err != nil {
			return nil, fmt.Errorf("give %s its %s: %w", request.Spec.Name, chosen.kind, err)
		}
		binding := maps.Clone(appspec.Map(has[chosen.name]))
		if binding == nil {
			binding = map[string]any{}
		}
		maps.Copy(binding, given)
		has[chosen.name] = binding
	}

	return has, nil
}

func (s Server) offers(ctx context.Context) (map[string]offer, bool, error) {
	kept, err := s.Client.CoreV1().ConfigMaps(Namespace).Get(ctx, "plex-commons", metav1.GetOptions{})
	if apierrors.IsNotFound(err) {
		return nil, false, nil
	}
	if err != nil {
		return nil, false, fmt.Errorf("see what the server shares: %w", err)
	}
	var list struct{ Services map[string]offer }
	if err := json.Unmarshal([]byte(kept.Data["commons.json"]), &list); err != nil {
		return nil, false, fmt.Errorf("see what the server shares: %w", err)
	}

	return list.Services, true, nil
}

// choose picks the service for one thing the app asks for, or nothing when it needs none.
func (r Request) choose(name string, offers map[string]offer, installed bool) (*choice, error) {
	wish, binding := r.Spec.Requires[name], appspec.Map(r.Bindings[name])
	wanted, err := appspec.Facts{Inputs: r.Inputs}.Holds(appspec.String(wish, "when"))
	if err != nil || !wanted {
		return nil, err
	}
	kind := appspec.ServiceKind(name)
	source := appspec.String(binding, "source")
	if source == "" {
		source = appspec.String(wish, "source")
	}
	if source != "" && source != "commons" || !slices.Contains([]string{"database", "redis", "s3", "search", "browser"}, kind) || r.hasAlready(name, binding) {
		return nil, nil
	}
	if bound := appspec.String(binding, "database"); bound != "" && bound != r.Spec.Tenant(r.Instance) {
		return nil, fmt.Errorf("%s needs another database, and can't get one beside %s, which has a name of its own. Nothing was changed", r.Spec.Name, bound)
	}

	candidates := candidatesFor(name, kind, wish, binding)
	optional, _ := appspec.At(wish, "optional").(bool)
	for _, service := range candidates {
		if service != sqlite && !offers[service].Enabled {
			continue
		}
		if kind == "search" {
			break
		}
		if r.New && kind == "s3" && appspec.String(wish, "public_url") == "required" && offers[service].Host == "" {
			return nil, fmt.Errorf("%s gives people links to its files, and the server's shared storage has no public address yet: set one on its Plex Commons page first. Nothing was changed", r.Spec.Name)
		}

		return &choice{name, kind, service}, nil
	}

	what := strings.Join(candidates, " or ")
	switch {
	case optional:
		return nil, nil
	case kind == "search" && offers[candidates[0]].Enabled:
		return nil, fmt.Errorf("%s needs a place in the shared %s, which apps can't get yet", r.Spec.Name, what)
	case !installed:
		return nil, fmt.Errorf("%s needs %s, which Plex Commons shares: install that on the server first", r.Spec.Name, what)
	default:
		return nil, fmt.Errorf("%s needs %s, which the server doesn't share yet: add it on its Plex Commons page first", r.Spec.Name, what)
	}
}

// hasAlready says whether the app has this from before. A newer package may ask for one more database beside it.
func (r Request) hasAlready(name string, binding map[string]any) bool {
	for _, key := range []string{"db_index", "bucket", "index_prefix"} {
		if binding[key] != nil {
			return true
		}
	}
	if binding["database"] == nil {
		return false
	}
	extra := appspec.Map(binding["extra"])

	return name != "database" || !slices.ContainsFunc(r.Spec.ExtraDatabases(), func(wanted string) bool { return extra[wanted] == nil })
}

// candidatesFor is the services that would do, best first.
func candidatesFor(name, kind string, wish any, binding map[string]any) []string {
	if engine := appspec.String(binding, "engine"); engine != "" {
		return []string{engine}
	}
	switch {
	case name == "database":
		var engines []string
		for _, engine := range appspec.List(wish, "engines") {
			engines = append(engines, appspec.Text(engine))
		}
		if len(engines) == 0 {
			return []string{Postgres}
		}

		return engines
	case kind == "s3":
		return []string{SeaweedFS, Garage}
	case kind == "search":
		return []string{"meilisearch"}
	case kind == "browser":
		return []string{browser}
	default:
		return []string{name}
	}
}

func (s Server) give(ctx context.Context, r Request, chosen choice, offers map[string]offer) (map[string]any, error) {
	if chosen.service == sqlite {
		return map[string]any{"source": sqlite, "engine": sqlite}, nil
	}
	switch chosen.kind {
	case "database":
		return s.giveDatabase(ctx, r, chosen)
	case "redis":
		return s.giveValkey(ctx, r)
	case "s3":
		return s.giveStorage(ctx, r, chosen.service, offers[chosen.service].Host)
	case "browser":
		return s.giveBrowser(ctx, chosen.service)
	default:
		return nil, errors.New("this program doesn't know how")
	}
}

func (s Server) giveDatabase(ctx context.Context, r Request, chosen choice) (map[string]any, error) {
	wish := r.Spec.Requires[chosen.name]
	login := DatabaseLogin{
		Engine: chosen.service, Name: r.Spec.Tenant(r.Instance), Namespace: r.Namespace,
		// Older packages read the password beside the app's other ones.
		Secret: r.Spec.CredentialsSecret(r.Instance), PasswordKey: "db-password",
	}
	extra := map[string]any{}
	if chosen.name == "database" {
		login.Secret, login.PasswordKey, login.WithURL = r.Spec.TokenName("database", r.Instance, ""), "DB_PASSWORD", true
		for _, name := range r.Spec.ExtraDatabases() {
			database := r.Spec.ExtraDatabase(r.Instance, name)
			extra[name] = database
			login.Extra = append(login.Extra, database)
		}
	}
	for _, role := range appspec.List(wish, "roles") {
		login.Roles = append(login.Roles, appspec.Text(role))
	}
	login.CreatesDatabases, _ = appspec.At(wish, "createdb").(bool)
	if err := s.EnsureDatabase(ctx, login); err != nil {
		return nil, err
	}

	kind, _ := engineOf(login.Engine)
	given := map[string]any{
		"source": "commons", "engine": login.Engine, "database": login.Name, "user": login.User(), "host": login.Host(), "port": kind.port,
		"credentials_secret": login.Secret, "password_secret_name": login.Secret, "password_secret_key": login.PasswordKey,
	}
	if len(extra) > 0 {
		given["extra"] = extra
	}

	return given, nil
}

func (s Server) giveValkey(ctx context.Context, r Request) (map[string]any, error) {
	login := ValkeyLogin{
		Name: r.Spec.Tenant(r.Instance), Namespace: r.Namespace, Secret: r.Spec.TokenName("redis", r.Instance, ""), Pods: "luchtech.dev/tool=" + r.Spec.Slug,
	}
	if r.Instance != "" {
		login.Pods += ",luchtech.dev/instance=" + r.Instance
	}
	space, err := s.EnsureValkey(ctx, login)
	if err != nil {
		return nil, err
	}

	return map[string]any{"source": "commons", "db_index": space, "user": login.Name, "credentials_secret": login.Secret}, nil
}

func (s Server) giveStorage(ctx context.Context, r Request, engine, host string) (map[string]any, error) {
	login := StorageLogin{Engine: engine, Namespace: r.Namespace, Secret: r.Spec.TokenName("storage", r.Instance, "")}
	buckets := map[string]any{}
	for _, name := range r.Spec.Buckets() {
		bucket := Bucket{r.Spec.Bucket(r.Instance, name), r.Spec.PublicBucket(name)}
		buckets[name] = bucket.Name
		login.Buckets = append(login.Buckets, bucket)
	}
	if err := s.EnsureStorage(ctx, login); err != nil {
		return nil, err
	}

	port := map[string]string{SeaweedFS: "8333", Garage: "3900"}[engine]
	inside := engine + "." + Namespace + ".svc.cluster.local"
	address := "http://" + inside + ":" + port
	public := address
	if host != "" {
		public = "https://" + host
	}

	return map[string]any{
		"source": "commons", "engine": engine, "bucket": login.Buckets[0].Name, "buckets": buckets, "host": inside, "port": port,
		"internal_url": address, "public_url": public, "credentials_secret": login.Secret,
	}, nil
}

// giveBrowser answers with the browser's number on the network: it refuses to be called by a name.
func (s Server) giveBrowser(ctx context.Context, service string) (map[string]any, error) {
	found, err := s.Client.CoreV1().Services(Namespace).Get(ctx, service, metav1.GetOptions{})
	if err != nil {
		return nil, fmt.Errorf("find the shared browser: %w", err)
	}
	host := found.Spec.ClusterIP

	return map[string]any{"source": "commons", "host": host, "port": "9222", "url": "http://" + host + ":9222"}, nil
}
