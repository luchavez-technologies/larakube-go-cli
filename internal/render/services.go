package render

import (
	"fmt"

	"github.com/luchavez-technologies/larakube-go-cli/internal/appspec"
)

const (
	postgres  = "postgres"
	storage   = "s3"
	redis     = "redis"
	search    = "search"
	databases = "database"
)

// serviceKind groups what a package can ask for. Older packages name the engine instead of the kind.
func serviceKind(name string) string {
	switch name {
	case databases, postgres, "mysql", "mariadb":
		return databases
	case search, "meilisearch":
		return search
	case "headless_chrome":
		return "browser"
	default:
		return name
	}
}

// service is how the app reaches something it asked for: the server's shared one, or one from outside.
func (r *renderer) service(name string) map[string]string {
	binding := appspec.Map(r.install.Bindings[name])
	if textOr(binding["source"], textOr(appspec.At(r.spec.Requires[name], "source"), "commons")) == "external" {
		return r.outsideService(name, binding)
	}

	return r.sharedService(name, binding)
}

func (r *renderer) outsideService(name string, binding map[string]any) map[string]string {
	port := map[string]string{postgres: "5432", "mysql": "3306", redis: "6379", storage: "443"}[name]
	tenant := r.spec.Tenant(r.install.Instance)
	secret := r.token("external-" + name)
	host := textOr(binding["host"], "")
	address := ""
	if host != "" {
		address = "https://" + host
	}
	given := map[string]string{
		"host":                 host,
		"port":                 textOr(binding["port"], port),
		"database":             textOr(binding["database"], tenant),
		"user":                 textOr(binding["user"], r.spec.Slug),
		"ssl_mode":             textOr(binding["ssl_mode"], "require"),
		"password_secret_name": textOr(binding["password_secret_name"], secret),
		"password_secret_key":  textOr(binding["password_secret_key"], "password"),
		"internal_url":         textOr(binding["internal_url"], address),
		"public_url":           textOr(binding["public_url"], address),
		"bucket":               textOr(binding["bucket"], r.spec.Bucket(r.install.Instance, r.spec.Buckets()[0])),
		"db_index":             textOr(binding["db_index"], "0"),
		"region":               textOr(binding["region"], "us-east-1"),
		"engine":               textOr(binding["engine"], name),
		"index_prefix":         textOr(binding["index_prefix"], tenant+"_"),
		"credentials_secret":   textOr(binding["credentials_secret"], secret),
		"access_key_key":       textOr(binding["access_key_key"], "AWS_ACCESS_KEY_ID"),
		"secret_key_key":       textOr(binding["secret_key_key"], "AWS_SECRET_ACCESS_KEY"),
	}
	given["ssl_enabled"] = encrypted(binding, given["ssl_mode"] != "disable")
	given["url"] = textOr(binding["url"], outsideURL(name, given, binding))

	return given
}

func outsideURL(name string, given map[string]string, binding map[string]any) string {
	login := fmt.Sprintf("%s@%s:%s/%s", given["user"], given["host"], given["port"], given["database"])
	switch name {
	case postgres:
		return "postgresql://" + login + "?sslmode=" + given["ssl_mode"]
	case "mysql":
		return "mysql://" + login
	case redis:
		scheme := "redis"
		if given["ssl_enabled"] == "true" {
			scheme = "rediss"
		}

		return fmt.Sprintf("%s://%s:%s/0", scheme, given["host"], given["port"])
	case storage:
		return textOr(binding["internal_url"], textOr(binding["public_url"], "https://"+given["host"]))
	default:
		return ""
	}
}

func (r *renderer) sharedService(name string, binding map[string]any) map[string]string {
	kind := serviceKind(name)
	engine := textOr(binding["engine"], r.defaultEngine(name, kind))
	host, port := r.sharedAddress(name, kind, engine)
	host, port = textOr(binding["host"], host), textOr(binding["port"], port)

	credentials := r.spec.CredentialsSecret(r.install.Instance)
	login := credentials
	switch {
	case name == databases, kind == redis, kind == search:
		login = r.token(kind)
	case kind == storage:
		login = r.token("storage")
	}
	login = textOr(binding["credentials_secret"], login)
	password, passwordKey := credentials, "db-password"
	if name == databases {
		password, passwordKey = login, "DB_PASSWORD"
	}

	tenant := r.spec.Tenant(r.install.Instance)
	address := ""
	if kind == storage {
		address = fmt.Sprintf("http://%s:%s", host, port)
	}
	address = textOr(binding["internal_url"], address)
	given := map[string]string{ //nolint:gosec // Names of Secrets and their keys, never what is in them.
		"host":                 host,
		"port":                 port,
		"engine":               engine,
		"database":             textOr(binding["database"], tenant),
		"password_secret_name": textOr(binding["password_secret_name"], password),
		"password_secret_key":  textOr(binding["password_secret_key"], passwordKey),
		"ssl_mode":             textOr(binding["ssl_mode"], "disable"),
		"ssl_enabled":          encrypted(binding, false),
		"internal_url":         address,
		"public_url":           textOr(binding["public_url"], address),
		"bucket":               textOr(binding["bucket"], r.spec.Bucket(r.install.Instance, r.spec.Buckets()[0])),
		"db_index":             textOr(binding["db_index"], "0"),
		"region":               textOr(binding["region"], "us-east-1"),
		"index_prefix":         textOr(binding["index_prefix"], tenant+"_"),
		"credentials_secret":   login,
		"access_key_key":       "AWS_ACCESS_KEY_ID",
		"secret_key_key":       "AWS_SECRET_ACCESS_KEY",
	}
	given["user"] = textOr(binding["user"], given["database"])
	given["url"] = textOr(binding["url"], sharedURL(kind, given))

	return given
}

func (r *renderer) defaultEngine(name, kind string) string {
	switch {
	case name == databases:
		if engines := appspec.List(r.spec.Requires[name], "engines"); len(engines) > 0 {
			return appspec.Text(engines[0])
		}

		return postgres
	case kind == storage:
		return "seaweedfs"
	case kind == search:
		return "meilisearch"
	default:
		return name
	}
}

// sharedAddress is where one of the services that every app shares answers.
func (r *renderer) sharedAddress(name, kind, engine string) (host, port string) {
	at := func(service string) string { return service + "." + r.install.SharedNamespace + ".svc.cluster.local" }
	switch {
	case engine == "sqlite":
		return "", ""
	case kind == databases:
		port = map[string]string{"mysql": "3306", "mariadb": "3306", postgres: "5432", "mongodb": "27017"}[engine]
		// Packages that ask for "mysql" were written for the shared MariaDB.
		if name == "mysql" {
			return at("mariadb"), port
		}

		return at(engine), port
	case kind == storage:
		return at(engine), map[string]string{"seaweedfs": "8333", "garage": "3900"}[engine]
	case kind == redis:
		return at(redis), "6379"
	case kind == search:
		return at("meilisearch"), "7700"
	default:
		return "", ""
	}
}

// sharedURL never holds a password: the app's own login is in its Secret.
func sharedURL(kind string, given map[string]string) string {
	login := fmt.Sprintf("%s@%s:%s/%s", given["user"], given["host"], given["port"], given["database"])
	switch {
	case given["engine"] == "sqlite":
		return ""
	case kind == databases && given["engine"] == postgres:
		return "postgres://" + login + "?sslmode=" + given["ssl_mode"]
	case kind == databases:
		return "mysql://" + login
	case kind == redis:
		return fmt.Sprintf("redis://%s:%s/%s", given["host"], given["port"], given["db_index"])
	case kind == storage:
		return given["internal_url"]
	case kind == search, kind == "browser":
		return fmt.Sprintf("http://%s:%s", given["host"], given["port"])
	default:
		return ""
	}
}

func encrypted(binding map[string]any, otherwise bool) string {
	if on, ok := binding["ssl_enabled"].(bool); ok {
		otherwise = on
	}

	return appspec.Text(otherwise)
}
