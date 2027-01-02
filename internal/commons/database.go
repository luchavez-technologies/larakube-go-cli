package commons

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/url"
	"regexp"
	"slices"
	"strings"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/kubernetes"

	"github.com/luchavez-technologies/larakube-go-cli/internal/vault"
)

// The list of who sets each database login's password, and its values. The LaraKube CLI uses the same names.
const (
	recordName = "larakube-database-logins"
	byCluster  = "cluster"
	byVault    = "openbao"
	ownerKey   = "password"
	urlKey     = "DATABASE_URL"
)

// errLockedOut means the database was asked, and the password the app has is not the right one.
var errLockedOut = errors.New("the app's password doesn't open its database")

var validName = regexp.MustCompile(`^[a-z0-9_]{1,63}$`)

// DatabaseLogin is a database and the login that owns it, which have the same name.
type DatabaseLogin struct {
	Engine, Name string
	// Namespace and Secret are where the app reads its password, under PasswordKey. With WithURL the whole
	// address is there too.
	Namespace, Secret, PasswordKey string
	WithURL                        bool
	// Extra is more databases the login owns, Roles the groups it joins, and CreatesDatabases lets it make its
	// own. Only Postgres has these.
	Extra, Roles     []string
	CreatesDatabases bool
}

// Host is where the app finds the database server.
func (l DatabaseLogin) Host() string { return l.Engine + "." + Namespace + ".svc.cluster.local" }

// EnsureDatabase makes the database and the login, or repairs them, hands the app its password, and then logs in with
// exactly what the app was given. It can run any number of times and never empties a database. No error holds
// a password.
//
// One side alone sets a login's password, and it stays that side: the server's vault when it has one, which
// also changes it on a schedule, or else this program.
func (s Server) EnsureDatabase(ctx context.Context, login DatabaseLogin) error {
	kind, err := login.check()
	if err != nil {
		return err
	}
	owner, err := ownerOf(ctx, s.Client, login)
	if err != nil {
		return err
	}
	pod, err := runningPod(ctx, s.Client, login.Engine)
	if err != nil {
		return err
	}

	if owner == byVault {
		err = s.withVault(ctx, pod, login, kind)
	} else {
		err = s.withCluster(ctx, pod, login, kind)
	}
	if err != nil {
		return err
	}

	if err := remember(ctx, s.Client, login, owner); err != nil {
		return err
	}

	return changeTenants(ctx, s.Client, func(all tenants) error {
		tenant := all.of(login.Name)
		tenant["db"], tenant["db_service"] = login.Name, login.Engine
		for _, name := range login.Extra {
			extra := all.of(name)
			extra["db"], extra["db_service"] = name, login.Engine
		}

		return nil
	})
}

func (s Server) withCluster(ctx context.Context, pod *corev1.Pod, login DatabaseLogin, kind engine) error {
	password, err := ownPassword(ctx, s.Client, login)
	if err != nil {
		return err
	}
	if err := s.create(ctx, pod, login, kind, password, false); err != nil {
		return err
	}
	if err := deliver(ctx, s.Client, login, password); err != nil {
		return err
	}

	return s.opens(ctx, pod, login, kind)
}

// create makes the login with its databases, and gives it what else its app asks for.
func (s Server) create(ctx context.Context, pod *corev1.Pod, login DatabaseLogin, kind engine, password string, keep bool) error {
	statements := []string{login.createSQL(login.Name, password, keep)}
	for _, extra := range login.Extra {
		statements = append(statements, login.createSQL(extra, password, true))
	}
	if grants := login.grantSQL(); grants != "" {
		statements = append(statements, grants)
	}
	for _, sql := range statements {
		if err := run(ctx, s.Exec, pod, []string{"sh", "-c", kind.admin}, sql, password, io.Discard); err != nil {
			return fmt.Errorf("make the database %s: %w", login.Name, err)
		}
	}

	return nil
}

func (l DatabaseLogin) check() (engine, error) {
	kind, known := engineOf(l.Engine)
	if !known {
		return engine{}, fmt.Errorf("%q is not a database a server can share", l.Engine)
	}
	// The names go into SQL, where a placeholder can't stand for one.
	for _, name := range slices.Concat([]string{l.Name}, l.Extra, l.Roles) {
		if !validName.MatchString(name) {
			return engine{}, fmt.Errorf("%q can't be the name of a database: use small letters, digits and underscores, up to 63", name)
		}
	}
	if l.Engine != Postgres && (len(l.Extra) > 0 || len(l.Roles) > 0 || l.CreatesDatabases) {
		return engine{}, errors.New("the app needs more than one database or role, which only Postgres can give it")
	}

	return kind, nil
}

// ownerOf says who sets the login's password: whoever did so before, or the server's vault when it has one.
func ownerOf(ctx context.Context, client kubernetes.Interface, login DatabaseLogin) (string, error) {
	list, err := client.CoreV1().ConfigMaps(Namespace).Get(ctx, recordName, metav1.GetOptions{})
	if err != nil && !apierrors.IsNotFound(err) {
		return "", fmt.Errorf("see who sets the password: %w", err)
	}
	var known struct{ Owner string }
	if err == nil && list.Data[login.key()] != "" {
		if err := json.Unmarshal([]byte(list.Data[login.key()]), &known); err != nil {
			return "", fmt.Errorf("see who sets the password: %w", err)
		}
	}
	switch known.Owner {
	case byCluster, byVault:
		return known.Owner, nil
	case "":
		installed, err := vault.Installed(ctx, client)
		if installed {
			return byVault, err
		}

		return byCluster, err
	default:
		return "", fmt.Errorf("%q sets the password of %s, which this program doesn't know", known.Owner, login.Name)
	}
}

// ownPassword is the login's password as it is kept beside the database, made the first time.
func ownPassword(ctx context.Context, client kubernetes.Interface, login DatabaseLogin) (string, error) {
	name := "login-" + strings.ReplaceAll(login.Engine+"-"+login.Name, "_", "-")
	secrets := client.CoreV1().Secrets(Namespace)
	kept, err := secrets.Get(ctx, name, metav1.GetOptions{})
	if err == nil && len(kept.Data[ownerKey]) > 0 {
		return string(kept.Data[ownerKey]), nil
	}
	if err != nil && !apierrors.IsNotFound(err) {
		return "", fmt.Errorf("read the database password: %w", err)
	}

	password := newPassword()
	if err := put(ctx, client, Namespace, name, map[string][]byte{ownerKey: []byte(password)}); err != nil {
		return "", fmt.Errorf("keep the database password: %w", err)
	}

	return password, nil
}

func newPassword() string {
	raw := make([]byte, 16)
	// It never fails: the program stops when the computer has no randomness to give.
	_, _ = rand.Read(raw)

	return hex.EncodeToString(raw)
}

func deliver(ctx context.Context, client kubernetes.Interface, login DatabaseLogin, password string) error {
	values := map[string][]byte{login.PasswordKey: []byte(password)}
	if login.WithURL {
		values[urlKey] = []byte(login.address(login.User(), password))
	}
	if err := put(ctx, client, login.Namespace, login.Secret, values); err != nil {
		return fmt.Errorf("give the app its database password: %w", err)
	}

	return nil
}

// opens logs in with what the app was given, not with what this program believes it gave.
func (s Server) opens(ctx context.Context, pod *corev1.Pod, login DatabaseLogin, kind engine) error {
	given, err := s.Client.CoreV1().Secrets(login.Namespace).Get(ctx, login.Secret, metav1.GetOptions{})
	if err != nil {
		return fmt.Errorf("read the password the app has: %w", err)
	}
	password := string(given.Data[login.PasswordKey])
	if password == "" {
		return fmt.Errorf("%w: it has none", errLockedOut)
	}
	if login.WithURL {
		address, err := url.Parse(string(given.Data[urlKey]))
		if err != nil {
			return errors.New("the database address the app has can't be read")
		}
		if inside, _ := address.User.Password(); inside != password {
			return fmt.Errorf("%w: its database address holds another one", errLockedOut)
		}
	}

	command := []string{"sh", "-c", kind.check, "sh", login.User(), login.Name}
	err = run(ctx, s.Exec, pod, command, password+"\n", password, io.Discard)
	var refused *refusedError
	if errors.As(err, &refused) {
		return fmt.Errorf("%w: %w", errLockedOut, err)
	}
	if err != nil {
		return fmt.Errorf("try the app's password: %w", err)
	}

	return nil
}

// remember notes who sets this login's password, in the form the LaraKube CLI reads.
func remember(ctx context.Context, client kubernetes.Interface, login DatabaseLogin, owner string) error {
	var role any
	if owner == byVault {
		role = login.vaultRole()
	}
	raw, err := json.Marshal(map[string]any{
		"owner": owner, "engine": login.Engine, "database": login.Name, "role": login.User(), "static_role": role,
		"deliveries": []any{map[string]any{
			"namespace": login.Namespace, "secret": login.Secret, "password_key": login.PasswordKey, "database_url": login.WithURL,
		}},
	})
	if err != nil {
		return err
	}
	data := map[string]string{login.key(): string(raw)}
	patch, err := json.Marshal(map[string]any{"data": data})
	if err != nil {
		return err
	}
	lists := client.CoreV1().ConfigMaps(Namespace)
	_, err = lists.Patch(ctx, recordName, types.MergePatchType, patch, metav1.PatchOptions{})
	if apierrors.IsNotFound(err) {
		_, err = lists.Create(ctx, &corev1.ConfigMap{ObjectMeta: metav1.ObjectMeta{Name: recordName, Namespace: Namespace}, Data: data}, metav1.CreateOptions{})
	}
	if err != nil {
		return fmt.Errorf("note who sets the database password: %w", err)
	}

	return nil
}

func (l DatabaseLogin) key() string { return l.Engine + "." + l.Name }
