package commons

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"

	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

// Names and keys the LaraKube CLI and the shared Valkey itself use too. Valkey makes its logins from
// valkeyLogins when it starts; until then a new one is only known because it was also told about it.
const (
	valkeyPart     = "redis"
	valkeyLogins   = "plex-redis-users"
	valkeyAdmin    = "larakube"
	adminSecret    = "plex-admin"
	adminValkeyKey = "REDIS_ADMIN_PASSWORD"
	openLoginKey   = "_default"
	indexKey       = "redis_index"

	// valkeySpaces is how many numbered spaces Valkey has.
	valkeySpaces = 16

	// A project's pods load these two: the first with its settings, the second with its Valkey login.
	projectSettings = "laravel-secrets"
	projectLogin    = "redis-login"
)

// ErrValkeyTooOld means the shared Valkey doesn't keep apps apart yet.
var ErrValkeyTooOld = errors.New("the server's shared Valkey is from before apps had their own logins: update it on the Plex Commons page first. That restarts it, which empties the caches, sessions and waiting jobs of the apps that use it")

// ValkeyLogin is an app's own login on the shared Valkey, which opens one numbered space.
type ValkeyLogin struct {
	Name string
	// Namespace and Secret are where the app reads it, and Pods the labels its pods have.
	Namespace, Secret, Pods string
}

// EnsureValkey gives an app its own space and login, or repairs them, and then uses them as the app would. It
// answers with the number of the space. It can run any number of times and never empties a space.
func (s Server) EnsureValkey(ctx context.Context, login ValkeyLogin) (int, error) {
	// The name goes into Valkey's commands, where a space would start another word.
	if !validName.MatchString(login.Name) {
		return 0, fmt.Errorf("%q can't be the name of a login: use small letters, digits and underscores, up to 63", login.Name)
	}
	if err := s.valkeyKeepsApart(ctx); err != nil {
		return 0, err
	}
	pod, err := runningPod(ctx, s.Client, valkeyPart)
	if err != nil {
		return 0, err
	}
	admin, err := s.valkeyAdmin(ctx, pod)
	if err != nil {
		return 0, err
	}
	space, err := s.valkeySpace(ctx, login.Name)
	if err != nil {
		return 0, err
	}
	password, err := s.keepValkeyLogin(ctx, login, space)
	if err != nil {
		return 0, err
	}

	// It starts from nothing each time, so an older permission never stays.
	if err := admin.tell(ctx, password, fmt.Sprintf("ACL SETUSER %s reset on >%s ~* &* +@all -@admin db=%d", login.Name, password, space)); err != nil {
		return 0, fmt.Errorf("make the Valkey login %s: %w", login.Name, err)
	}
	if err := put(ctx, s.Client, login.Namespace, login.Secret, map[string][]byte{
		"REDIS_USERNAME": []byte(login.Name), "REDIS_PASSWORD": []byte(password),
		"REDIS_URL": fmt.Appendf(nil, "redis://%s:%s@%s.%s.svc.cluster.local:6379/%d", login.Name, password, valkeyPart, Namespace, space),
	}); err != nil {
		return 0, fmt.Errorf("give the app its Valkey login: %w", err)
	}
	if err := admin.tell(ctx, password,
		"AUTH "+login.Name+" "+password, "SELECT "+strconv.Itoa(space), "SET larakube:login-check 1 EX 30"); err != nil {
		return 0, fmt.Errorf("the app's login can't use its Valkey space: %w", err)
	}

	return space, s.settleOpenLogin(ctx, admin)
}

// valkeyKeepsApart checks that the shared Valkey makes its logins from the list this program writes to.
func (s Server) valkeyKeepsApart(ctx context.Context) error {
	deployment, err := s.Client.AppsV1().Deployments(Namespace).Get(ctx, valkeyPart, metav1.GetOptions{})
	if apierrors.IsNotFound(err) {
		return errors.New("the server has no shared Valkey: add it on its Plex Commons page first")
	}
	if err != nil {
		return fmt.Errorf("read the shared Valkey: %w", err)
	}
	if !slices.ContainsFunc(deployment.Spec.Template.Spec.Volumes, func(volume corev1.Volume) bool {
		return volume.Secret != nil && volume.Secret.SecretName == valkeyLogins
	}) {
		return ErrValkeyTooOld
	}

	return nil
}

// valkeySpace is the number of the app's space: the one it has, or the lowest that is free.
func (s Server) valkeySpace(ctx context.Context, name string) (int, error) {
	space := 0
	err := changeTenants(ctx, s.Client, func(all tenants) error {
		if has, ok := all[name][indexKey].(float64); ok {
			space = int(has)

			return nil
		}
		taken := map[int]bool{}
		for _, tenant := range all {
			if has, ok := tenant[indexKey].(float64); ok {
				taken[int(has)] = true
			}
		}
		space = 0
		for taken[space] {
			space++
		}
		if space >= valkeySpaces {
			return fmt.Errorf("all %d spaces of the shared Valkey are taken", valkeySpaces)
		}
		all.of(name)[indexKey] = space

		return nil
	})

	return space, err
}

// keepValkeyLogin writes the login where Valkey finds it when it starts, with the password it had.
func (s Server) keepValkeyLogin(ctx context.Context, login ValkeyLogin, space int) (string, error) {
	kept, err := s.valkeyList(ctx)
	if err != nil {
		return "", err
	}
	password := string(kept[login.Name+".password"])
	if password == "" {
		password = newPassword()
	}
	if err := put(ctx, s.Client, Namespace, valkeyLogins, map[string][]byte{
		login.Name + ".password": []byte(password), login.Name + ".db": []byte(strconv.Itoa(space)),
		login.Name + ".namespace": []byte(login.Namespace), login.Name + ".secret": []byte(login.Secret), login.Name + ".selector": []byte(login.Pods),
	}); err != nil {
		return "", fmt.Errorf("keep the Valkey login: %w", err)
	}

	return password, nil
}

func (s Server) valkeyList(ctx context.Context) (map[string][]byte, error) {
	kept, err := s.Client.CoreV1().Secrets(Namespace).Get(ctx, valkeyLogins, metav1.GetOptions{})
	if apierrors.IsNotFound(err) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("read the Valkey logins: %w", err)
	}

	return kept.Data, nil
}

// settleOpenLogin closes the login without a password that Valkey starts with, once every app has one of its
// own and runs with it. While one doesn't, it stays open, or that app would be locked out. Where that can't be
// seen, nothing changes.
func (s Server) settleOpenLogin(ctx context.Context, admin valkey) error {
	needed, err := s.openLoginNeeded(ctx)
	if err != nil {
		return err
	}
	if !needed && admin.password != "" {
		// Valkey goes on after a command it refuses. So the administrator's login is made and tried first, by
		// itself: closing the other one without it would leave nobody who can get in.
		err := admin.tell(ctx, admin.password, "ACL SETUSER "+valkeyAdmin+" reset on >"+admin.password+" ~* &* +@all", "AUTH "+valkeyAdmin+" "+admin.password)
		if err == nil {
			err = admin.tell(ctx, admin.password, "ACL SETUSER default off")
		}
		if err == nil {
			return put(ctx, s.Client, Namespace, valkeyLogins, map[string][]byte{openLoginKey: []byte("off")})
		}
	}
	if err := admin.tell(ctx, admin.password, "ACL SETUSER default on nopass ~* &* +@all"); err != nil {
		return fmt.Errorf("keep Valkey open for the apps without a login of their own: %w", err)
	}

	return put(ctx, s.Client, Namespace, valkeyLogins, map[string][]byte{openLoginKey: nil})
}

func (s Server) openLoginNeeded(ctx context.Context) (bool, error) {
	kept, err := s.Client.CoreV1().ConfigMaps(Namespace).Get(ctx, tenantsName, metav1.GetOptions{})
	if err != nil {
		return true, fmt.Errorf("see which apps use Valkey: %w", err)
	}
	list, err := readTenants(kept.Data[tenantsKey])
	if err != nil {
		return true, fmt.Errorf("see which apps use Valkey: %w", err)
	}
	logins, err := s.valkeyList(ctx)
	if err != nil {
		return true, err
	}

	for name, tenant := range list.tenants {
		if _, uses := tenant[indexKey].(float64); !uses {
			continue
		}
		namespace := string(logins[name+".namespace"])
		if len(logins[name+".password"]) == 0 || namespace == "" {
			return true, nil
		}
		secret := string(logins[name+".secret"])
		if secret == "" {
			secret = projectLogin
		}
		uses, err := s.runsWithLogin(ctx, namespace, secret, string(logins[name+".selector"]))
		if err != nil || !uses {
			return true, err
		}
	}

	return false, nil
}

// runsWithLogin says whether every pod of an app loads its login, and started after that was there: a pod that
// started before runs without a password until it restarts. A project is alone in its namespace, and its pods are
// the ones with its settings.
func (s Server) runsWithLogin(ctx context.Context, namespace, secret, labels string) (bool, error) {
	given, err := s.Client.CoreV1().Secrets(namespace).Get(ctx, secret, metav1.GetOptions{})
	if apierrors.IsNotFound(err) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("see whether %s uses its Valkey login: %w", namespace, err)
	}
	pods, err := s.Client.CoreV1().Pods(namespace).List(ctx, metav1.ListOptions{LabelSelector: labels})
	if err != nil {
		return false, fmt.Errorf("see whether %s uses its Valkey login: %w", namespace, err)
	}
	jobs, err := s.Client.BatchV1().CronJobs(namespace).List(ctx, metav1.ListOptions{LabelSelector: labels})
	if err != nil {
		return false, fmt.Errorf("see whether %s uses its Valkey login: %w", namespace, err)
	}

	without := func(spec corev1.PodSpec) bool {
		loads := loadedSecrets(spec)

		return (labels != "" || loads[projectSettings]) && !loads[secret]
	}
	if slices.ContainsFunc(jobs.Items, func(job batchv1.CronJob) bool { return without(job.Spec.JobTemplate.Spec.Template.Spec) }) {
		return false, nil
	}

	return !slices.ContainsFunc(pods.Items, func(pod corev1.Pod) bool {
		runs := pod.Status.Phase == corev1.PodRunning || pod.Status.Phase == corev1.PodPending
		old := pod.CreationTimestamp.Before(&given.CreationTimestamp) && (labels != "" || loadedSecrets(pod.Spec)[projectSettings])

		return runs && (old || without(pod.Spec))
	}), nil
}

func loadedSecrets(spec corev1.PodSpec) map[string]bool {
	loads := map[string]bool{}
	for _, container := range spec.Containers {
		for _, source := range container.EnvFrom {
			if source.SecretRef != nil {
				loads[source.SecretRef.Name] = true
			}
		}
		for _, setting := range container.Env {
			if setting.ValueFrom != nil && setting.ValueFrom.SecretKeyRef != nil {
				loads[setting.ValueFrom.SecretKeyRef.Name] = true
			}
		}
	}

	return loads
}

// valkey is the shared Valkey, asked as its administrator.
type valkey struct {
	exec     Exec
	pod      *corev1.Pod
	password string
}

func (s Server) valkeyAdmin(ctx context.Context, pod *corev1.Pod) (valkey, error) {
	kept, err := s.Client.CoreV1().Secrets(Namespace).Get(ctx, adminSecret, metav1.GetOptions{})
	if err != nil && !apierrors.IsNotFound(err) {
		return valkey{}, fmt.Errorf("read the administrator's Valkey password: %w", err)
	}
	// Without one the open login is still there, and can do the same.
	if err != nil {
		return valkey{s.Exec, pod, ""}, nil
	}

	return valkey{s.Exec, pod, string(kept.Data[adminValkeyKey])}, nil
}

// tell sends commands, which must all be answered with OK. They go in as something to read, because anyone on
// the server can see what a program was started with.
func (v valkey) tell(ctx context.Context, password string, commands ...string) error {
	lines := commands
	if v.password != "" {
		lines = append([]string{"AUTH " + valkeyAdmin + " " + v.password}, commands...)
	}
	var out bytes.Buffer
	if err := run(ctx, v.exec, v.pod, []string{"valkey-cli"}, strings.Join(lines, "\n")+"\n", password, &out); err != nil {
		return err
	}

	replies := strings.FieldsFunc(out.String(), func(r rune) bool { return r == '\n' || r == '\r' })
	// The administrator may be refused: a Valkey that doesn't know the login yet still has the open one.
	if v.password != "" && len(replies) > 0 {
		replies = replies[1:]
	}
	if len(replies) != len(commands) || slices.ContainsFunc(replies, func(reply string) bool { return reply != "OK" }) {
		answer := "no answer"
		for _, reply := range replies {
			if reply != "OK" {
				answer = reply

				break
			}
		}
		for _, hidden := range []string{password, v.password} {
			if hidden != "" {
				answer = strings.ReplaceAll(answer, hidden, "[hidden]")
			}
		}

		return errors.New("Valkey answered: " + answer)
	}

	return nil
}
