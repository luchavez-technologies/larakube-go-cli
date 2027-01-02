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
	"k8s.io/client-go/kubernetes"

	"github.com/luchavez-technologies/larakube-go-cli/internal/parts"
	"github.com/luchavez-technologies/larakube-go-cli/internal/vault"
)

// Where the shared databases are, and the list of who sets each login's password. The LaraKube CLI uses the
// same names.
const (
	Namespace  = "larakube-plex"
	recordName = "larakube-database-logins"
	byCluster  = "cluster"
	ownerKey   = "password"
	urlKey     = "DATABASE_URL"

	answerWithin = time.Minute
)

// ErrVaultSetsPasswords means the server's OpenBao sets this login's password and changes it on a schedule.
// Setting it here too would lock the app out at the next change.
var ErrVaultSetsPasswords = errors.New("the server's OpenBao sets its database passwords, which this program can't work with yet")

var validName = regexp.MustCompile(`^[a-z0-9_]{1,63}$`)

// Exec runs a program in a container. What it complains about is kept apart from what it prints.
type Exec func(ctx context.Context, pod *corev1.Pod, container string, command []string, in io.Reader, out, complaints io.Writer) error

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
func Ensure(ctx context.Context, client kubernetes.Interface, exec Exec, login Login) error {
	kind, err := login.check()
	if err != nil {
		return err
	}
	if err := ownedHere(ctx, client, login); err != nil {
		return err
	}
	pod, err := runningPod(ctx, client, login.Engine)
	if err != nil {
		return err
	}
	password, err := ownPassword(ctx, client, login)
	if err != nil {
		return err
	}

	statements := []string{login.createSQL(login.Name, password)}
	for _, extra := range login.Extra {
		statements = append(statements, login.createSQL(extra, ""))
	}
	if grants := login.grantSQL(); grants != "" {
		statements = append(statements, grants)
	}
	for _, sql := range statements {
		if err := run(ctx, exec, pod, []string{"sh", "-c", kind.admin}, sql, password); err != nil {
			return fmt.Errorf("make the database %s: %w", login.Name, err)
		}
	}

	if err := deliver(ctx, client, login, password); err != nil {
		return err
	}
	if err := opens(ctx, client, exec, pod, login, kind); err != nil {
		return err
	}

	return remember(ctx, client, login)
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

// ownedHere refuses a login that the server's vault looks after.
func ownedHere(ctx context.Context, client kubernetes.Interface, login Login) error {
	list, err := client.CoreV1().ConfigMaps(Namespace).Get(ctx, recordName, metav1.GetOptions{})
	if err != nil && !apierrors.IsNotFound(err) {
		return fmt.Errorf("see who sets the password: %w", err)
	}
	var known struct{ Owner string }
	if err == nil && list.Data[login.key()] != "" {
		if err := json.Unmarshal([]byte(list.Data[login.key()]), &known); err != nil {
			return fmt.Errorf("see who sets the password: %w", err)
		}
	}
	switch known.Owner {
	case byCluster:
		return nil
	case "":
		installed, err := vault.Installed(ctx, client)
		if err != nil || !installed {
			return err
		}
	}

	return ErrVaultSetsPasswords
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

	raw := make([]byte, 16)
	if _, err := rand.Read(raw); err != nil {
		return "", err
	}
	password := hex.EncodeToString(raw)
	if err := put(ctx, client, Namespace, name, map[string][]byte{ownerKey: []byte(password)}); err != nil {
		return "", fmt.Errorf("keep the database password: %w", err)
	}

	return password, nil
}

func deliver(ctx context.Context, client kubernetes.Interface, login Login, password string) error {
	values := map[string][]byte{login.PasswordKey: []byte(password)}
	if login.WithURL {
		values[urlKey] = []byte(login.address(password))
	}
	if err := put(ctx, client, login.Namespace, login.Secret, values); err != nil {
		return fmt.Errorf("give the app its database password: %w", err)
	}

	return nil
}

// opens logs in with what the app was given, not with what this program believes it gave.
func opens(ctx context.Context, client kubernetes.Interface, exec Exec, pod *corev1.Pod, login Login, kind engine) error {
	given, err := client.CoreV1().Secrets(login.Namespace).Get(ctx, login.Secret, metav1.GetOptions{})
	if err != nil {
		return fmt.Errorf("read the password the app has: %w", err)
	}
	password := string(given.Data[login.PasswordKey])
	if login.WithURL {
		address, err := url.Parse(string(given.Data[urlKey]))
		if err != nil {
			return errors.New("the database address the app has can't be read")
		}
		if inside, _ := address.User.Password(); inside != password {
			return errors.New("the database address the app has holds another password")
		}
	}
	command := []string{"sh", "-c", kind.check, "sh", login.User(), login.Name}
	if err := run(ctx, exec, pod, command, password+"\n", password); err != nil {
		return fmt.Errorf("the app's password doesn't open %s: %w", login.Name, err)
	}

	return nil
}

// remember notes that this login's password is kept in the cluster, in the form the LaraKube CLI reads.
func remember(ctx context.Context, client kubernetes.Interface, login Login) error {
	raw, err := json.Marshal(map[string]any{
		"owner": byCluster, "engine": login.Engine, "database": login.Name, "role": login.User(), "static_role": nil,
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

// run gives a program something to read, and turns its last complaint into the error, without the password.
func run(ctx context.Context, exec Exec, pod *corev1.Pod, command []string, in, password string) error {
	ctx, cancel := context.WithTimeout(ctx, answerWithin)
	defer cancel()

	var complaints bytes.Buffer
	err := exec(ctx, pod, pod.Spec.Containers[0].Name, command, strings.NewReader(in), io.Discard, &complaints)
	if err == nil {
		return nil
	}
	lines := strings.Split(strings.TrimSpace(complaints.String()), "\n")
	if last := lines[len(lines)-1]; last != "" {
		return errors.New(strings.ReplaceAll(strings.TrimSpace(last), password, "[hidden]"))
	}

	return err
}
