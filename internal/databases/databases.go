// Package databases gives an app a database of its own on a server's shared Postgres, MySQL or MariaDB, with a
// login that opens nothing else.
package databases

import (
	"bytes"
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
	"time"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/dynamic"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/util/exec"

	"github.com/luchavez-technologies/larakube-go-cli/internal/parts"
	"github.com/luchavez-technologies/larakube-go-cli/internal/vault"
)

// Where the shared databases are, and the list of who sets each login's password. The LaraKube CLI uses the
// same names.
const (
	Namespace  = "larakube-plex"
	recordName = "larakube-database-logins"
	byCluster  = "cluster"
	byVault    = "openbao"
	ownerKey   = "password"
	urlKey     = "DATABASE_URL"

	answerWithin = time.Minute
)

// errLockedOut means the database was asked, and the password the app has is not the right one.
var errLockedOut = errors.New("the app's password doesn't open its database")

var validName = regexp.MustCompile(`^[a-z0-9_]{1,63}$`)

// Exec runs a program in a container. What it complains about is kept apart from what it prints.
type Exec func(ctx context.Context, pod *corev1.Pod, container string, command []string, in io.Reader, out, complaints io.Writer) error

// Server is where the databases are made. Objects reaches the kinds Kubernetes doesn't have of its own. On
// someone's own computer, Local keeps a password until it is asked to change.
type Server struct {
	Client  kubernetes.Interface
	Objects dynamic.Interface
	Exec    Exec
	Local   bool
}

// Login is a database and the login that owns it, which have the same name.
type Login struct {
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
func (l Login) Host() string { return l.Engine + "." + Namespace + ".svc.cluster.local" }

// Ensure makes the database and the login, or repairs them, hands the app its password, and then logs in with
// exactly what the app was given. It can run any number of times and never empties a database. No error holds
// a password.
//
// One side alone sets a login's password, and it stays that side: the server's vault when it has one, which
// also changes it on a schedule, or else this program.
func (s Server) Ensure(ctx context.Context, login Login) error {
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

	return remember(ctx, s.Client, login, owner)
}

func (s Server) withCluster(ctx context.Context, pod *corev1.Pod, login Login, kind engine) error {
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
func (s Server) create(ctx context.Context, pod *corev1.Pod, login Login, kind engine, password string, keep bool) error {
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

func (l Login) check() (engine, error) {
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
func ownerOf(ctx context.Context, client kubernetes.Interface, login Login) (string, error) {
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
func ownPassword(ctx context.Context, client kubernetes.Interface, login Login) (string, error) {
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

func deliver(ctx context.Context, client kubernetes.Interface, login Login, password string) error {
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
func (s Server) opens(ctx context.Context, pod *corev1.Pod, login Login, kind engine) error {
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
func remember(ctx context.Context, client kubernetes.Interface, login Login, owner string) error {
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

func (l Login) key() string { return l.Engine + "." + l.Name }

// put sets some keys of a Secret and leaves its others alone.
func put(ctx context.Context, client kubernetes.Interface, namespace, name string, values map[string][]byte) error {
	patch, err := json.Marshal(map[string]any{"data": values})
	if err != nil {
		return err
	}
	secrets := client.CoreV1().Secrets(namespace)
	_, err = secrets.Patch(ctx, name, types.MergePatchType, patch, metav1.PatchOptions{})
	if apierrors.IsNotFound(err) {
		_, err = secrets.Create(ctx, &corev1.Secret{
			ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: namespace, Labels: map[string]string{"app.kubernetes.io/managed-by": "larakube"}},
			Data:       values,
		}, metav1.CreateOptions{})
	}

	return err
}

func runningPod(ctx context.Context, client kubernetes.Interface, name string) (*corev1.Pod, error) {
	copies, err := parts.Copies(ctx, client, parts.Part{Namespace: Namespace, Name: name})
	if apierrors.IsNotFound(err) {
		return nil, fmt.Errorf("the server has no shared %s: add it on its Plex Commons page first", name)
	}
	if err != nil {
		return nil, err
	}
	for i := range copies {
		ready := slices.ContainsFunc(copies[i].Status.Conditions, func(condition corev1.PodCondition) bool {
			return condition.Type == corev1.PodReady && condition.Status == corev1.ConditionTrue
		})
		if ready && copies[i].DeletionTimestamp == nil {
			return &copies[i], nil
		}
	}

	return nil, fmt.Errorf("the server's shared %s isn't running", name)
}

// refusedError is a program that ran and said no, which is not the same as one that could not be reached.
type refusedError struct{ reason string }

func (e *refusedError) Error() string { return e.reason }

// run gives a program something to read, and turns its last complaint into the error, without the password.
func run(ctx context.Context, do Exec, pod *corev1.Pod, command []string, in, password string, out io.Writer) error {
	ctx, cancel := context.WithTimeout(ctx, answerWithin)
	defer cancel()

	var complaints bytes.Buffer
	err := do(ctx, pod, pod.Spec.Containers[0].Name, command, strings.NewReader(in), out, &complaints)
	var exit exec.ExitError
	if err == nil || !errors.As(err, &exit) {
		return err
	}
	lines := strings.Split(strings.TrimSpace(complaints.String()), "\n")
	reason := strings.TrimSpace(lines[len(lines)-1])
	if password != "" {
		reason = strings.ReplaceAll(reason, password, "[hidden]")
	}
	if reason == "" {
		reason = err.Error()
	}

	return &refusedError{reason}
}
