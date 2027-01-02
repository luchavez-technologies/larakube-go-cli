package commons

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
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
	"k8s.io/client-go/util/retry"

	"github.com/luchavez-technologies/larakube-go-cli/internal/lifecycle"
	"github.com/luchavez-technologies/larakube-go-cli/internal/parts"
)

// The storage a server can share.
const (
	SeaweedFS = "seaweedfs"
	Garage    = "garage"
)

// SeaweedFS makes its keys from the first when it starts, and lets anyone read the buckets in the second. The
// LaraKube CLI writes to both too.
const (
	storageKeys   = "plex-s3-keys"
	publicBuckets = "plex-public-buckets"

	restartWithin = 4 * time.Minute
	answersAfter  = 30 * time.Second
	askAgainEvery = 5 * time.Second
)

// ErrStorageTooOld means the shared storage can't do what the app asks for yet.
var ErrStorageTooOld = errors.New("the server's shared storage is too old for this app: update it on the Plex Commons page first. Its files stay where they are")

var validBucket = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{1,61}[a-z0-9]$`)

// Bucket is a place for files. What is in a public one can be read by anyone who has its address.
type Bucket struct {
	Name   string
	Public bool
}

// StorageLogin is an app's buckets on the shared storage, and a key that opens those and no others.
type StorageLogin struct {
	Engine            string
	Namespace, Secret string
	// Buckets has at least one, and the key is kept under the name of the first.
	Buckets []Bucket
}

type storageKey struct{ id, secret string }

// EnsureStorage makes an app's buckets and its key, or repairs them, and then uses the key as the app would. It
// can run any number of times and never empties a bucket. SeaweedFS has to restart to learn a new key, which
// takes the other apps' files away for a few seconds, so it does that only when it must.
func (s Server) EnsureStorage(ctx context.Context, login StorageLogin) error {
	if err := login.check(); err != nil {
		return err
	}
	pod, err := runningPod(ctx, s.Client, login.Engine)
	if err != nil {
		return err
	}
	if login.Engine == SeaweedFS {
		if err := s.storageKnows(ctx, login); err != nil {
			return err
		}
	}
	key, err := s.keepStorageKey(ctx, login)
	if err != nil {
		return err
	}
	for _, bucket := range login.Buckets {
		if err := s.makeBucket(ctx, pod, login.Engine, bucket.Name); err != nil {
			return fmt.Errorf("make the bucket %s: %w", bucket.Name, err)
		}
	}
	if err := changeTenants(ctx, s.Client, func(all tenants) error {
		for _, bucket := range login.Buckets {
			tenant := all.of(bucket.Name)
			tenant["s3_bucket"], tenant["s3_service"] = bucket.Name, login.Engine
		}

		return nil
	}); err != nil {
		return err
	}
	if err := put(ctx, s.Client, login.Namespace, login.Secret, map[string][]byte{
		"AWS_ACCESS_KEY_ID": []byte(key.id), "AWS_SECRET_ACCESS_KEY": []byte(key.secret),
	}); err != nil {
		return fmt.Errorf("give the app its storage key: %w", err)
	}

	if login.Engine == Garage {
		return s.allowOnGarage(ctx, pod, login, key)
	}
	opened, err := s.publish(ctx, login)
	if err != nil {
		return err
	}

	return s.loadKey(ctx, pod, login, key, opened)
}

func (l StorageLogin) check() error {
	if l.Engine != SeaweedFS && l.Engine != Garage {
		return fmt.Errorf("%q is not a storage a server can share", l.Engine)
	}
	if len(l.Buckets) == 0 {
		return errors.New("the app names no bucket")
	}
	for _, bucket := range l.Buckets {
		// The name goes into a command.
		if !validBucket.MatchString(bucket.Name) {
			return fmt.Errorf("%q can't be the name of a bucket", bucket.Name)
		}
		if bucket.Public && l.Engine == Garage {
			return fmt.Errorf("anyone should be able to read %s, which the shared Garage can't do yet: the app needs SeaweedFS", bucket.Name)
		}
	}

	return nil
}

// storageKnows checks that the running SeaweedFS reads what this program is about to write.
func (s Server) storageKnows(ctx context.Context, login StorageLogin) error {
	deployment, err := s.Client.AppsV1().Deployments(Namespace).Get(ctx, SeaweedFS, metav1.GetOptions{})
	if err != nil {
		return fmt.Errorf("read the shared storage: %w", err)
	}
	var keys, public, several bool
	for _, volume := range deployment.Spec.Template.Spec.Volumes {
		keys = keys || volume.Secret != nil && volume.Secret.SecretName == storageKeys
		public = public || volume.ConfigMap != nil && volume.ConfigMap.Name == publicBuckets
	}
	for _, container := range deployment.Spec.Template.Spec.InitContainers {
		several = several || strings.Contains(strings.Join(container.Args, " "), ".buckets")
	}
	wantsPublic := slices.ContainsFunc(login.Buckets, func(bucket Bucket) bool { return bucket.Public })
	if !keys || wantsPublic && !public || len(login.Buckets) > 1 && !several {
		return ErrStorageTooOld
	}

	return nil
}

// keepStorageKey writes the key where the storage finds it when it starts: the one it had, or a new one.
func (s Server) keepStorageKey(ctx context.Context, login StorageLogin) (storageKey, error) {
	kept, err := s.Client.CoreV1().Secrets(Namespace).Get(ctx, storageKeys, metav1.GetOptions{})
	if err != nil && !apierrors.IsNotFound(err) {
		return storageKey{}, fmt.Errorf("read the storage keys: %w", err)
	}
	first := login.Buckets[0].Name
	var key storageKey
	if err == nil {
		key = storageKey{string(kept.Data[first+".access"]), string(kept.Data[first+".secret"])}
	}
	if key.id == "" || key.secret == "" {
		raw := make([]byte, 44)
		// It never fails: the program stops when the computer has no randomness to give.
		_, _ = rand.Read(raw)
		// Garage takes only keys of this form, and SeaweedFS any.
		key = storageKey{"GK" + hex.EncodeToString(raw[:12]), hex.EncodeToString(raw[12:])}
	}

	var others []byte
	for _, bucket := range login.Buckets[1:] {
		others = append(others, bucket.Name+"\n"...)
	}
	if err := put(ctx, s.Client, Namespace, storageKeys, map[string][]byte{
		first + ".access": []byte(key.id), first + ".secret": []byte(key.secret), first + ".buckets": bytes.TrimSpace(others),
	}); err != nil {
		return storageKey{}, fmt.Errorf("keep the storage key: %w", err)
	}

	return key, nil
}

func (s Server) makeBucket(ctx context.Context, pod *corev1.Pod, engine, name string) error {
	if engine == SeaweedFS {
		var out bytes.Buffer
		err := run(ctx, s.Exec, pod, []string{"sh", "-c", "weed shell 2>&1"}, "s3.bucket.create -name "+name+"\n", "", &out)
		if err != nil && strings.Contains(out.String(), "already exists") {
			return nil
		}

		return err
	}

	if s.garage(ctx, pod, "", "bucket", "info", name) != nil {
		if err := s.garage(ctx, pod, "", "bucket", "create", name); err != nil {
			return err
		}
	}
	// The server's own tools look after every bucket.
	return s.garage(ctx, pod, "", "bucket", "allow", "--read", "--write", name, "--key", "commons-admin")
}

// allowOnGarage takes effect at once, and Garage answers for it, so there is nothing to restart or try.
func (s Server) allowOnGarage(ctx context.Context, pod *corev1.Pod, login StorageLogin, key storageKey) error {
	if s.garage(ctx, pod, "", "key", "info", key.id) != nil {
		// Garage has no other way in for a key than its command.
		if err := s.garage(ctx, pod, key.secret, "key", "import", "--yes", "-n", login.Buckets[0].Name, key.id, key.secret); err != nil {
			return fmt.Errorf("give Garage the app's key: %w", err)
		}
	}
	for _, bucket := range login.Buckets {
		if err := s.garage(ctx, pod, "", "bucket", "allow", "--read", "--write", bucket.Name, "--key", key.id); err != nil {
			return fmt.Errorf("open %s to the app: %w", bucket.Name, err)
		}
	}

	return nil
}

func (s Server) garage(ctx context.Context, pod *corev1.Pod, hidden string, words ...string) error {
	return run(ctx, s.Exec, pod, append([]string{"/garage"}, words...), "", hidden, io.Discard)
}

// publish adds the app's public buckets to the list of those anyone may read, and says whether it changed.
func (s Server) publish(ctx context.Context, login StorageLogin) (bool, error) {
	lists := s.Client.CoreV1().ConfigMaps(Namespace)
	changed := false
	err := retry.RetryOnConflict(retry.DefaultRetry, func() error {
		kept, err := lists.Get(ctx, publicBuckets, metav1.GetOptions{})
		missing := apierrors.IsNotFound(err)
		if missing {
			kept = &corev1.ConfigMap{ObjectMeta: metav1.ObjectMeta{Name: publicBuckets, Namespace: Namespace}}
		} else if err != nil {
			return err
		}
		names := strings.Fields(kept.Data["buckets"])
		before := len(names)
		for _, bucket := range login.Buckets {
			if bucket.Public && !slices.Contains(names, bucket.Name) {
				names = append(names, bucket.Name)
			}
		}
		changed = len(names) > before
		if !changed {
			return nil
		}
		slices.Sort(names)
		kept.Data = map[string]string{"buckets": strings.Join(names, "\n")}
		if missing {
			_, err = lists.Create(ctx, kept, metav1.CreateOptions{})
		} else {
			_, err = lists.Update(ctx, kept, metav1.UpdateOptions{})
		}

		return err
	})
	if err != nil {
		return false, fmt.Errorf("let people read the app's public files: %w", err)
	}

	return changed, nil
}

// loadKey restarts SeaweedFS when it doesn't know the app's key or a public bucket yet, and tries the key.
func (s Server) loadKey(ctx context.Context, pod *corev1.Pod, login StorageLogin, key storageKey, restart bool) error {
	if !restart {
		err := s.tryKey(ctx, pod, login, key)
		var refused *refusedError
		if !errors.As(err, &refused) {
			return err
		}
	}

	part := parts.Part{Namespace: Namespace, Name: SeaweedFS}
	if _, err := lifecycle.RestartPart(ctx, s.Client, part, restartWithin, func(string, ...any) {}); err != nil {
		return fmt.Errorf("restart the shared storage, so it learns the app's key: %w", err)
	}
	// Its container runs a little before it answers.
	deadline := time.Now().Add(answersAfter)
	for {
		pod, err := runningPod(ctx, s.Client, SeaweedFS)
		if err == nil {
			err = s.tryKey(ctx, pod, login, key)
		}
		if err == nil || time.Now().After(deadline) {
			return err
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(askAgainEvery):
		}
	}
}

// tryKey lists each bucket with the app's key. The storage asks itself, with an address that is signed here and
// works for a minute, so the key itself never leaves this program.
func (s Server) tryKey(ctx context.Context, pod *corev1.Pod, login StorageLogin, key storageKey) error {
	for _, bucket := range login.Buckets {
		address := key.sign("127.0.0.1:8333", bucket.Name, time.Now())
		if err := run(ctx, s.Exec, pod, []string{"sh", "-c", `IFS= read -r URL; wget -q -O /dev/null "$URL"`}, address+"\n", address, io.Discard); err != nil {
			return fmt.Errorf("the app's key doesn't open %s: %w", bucket.Name, err)
		}
	}

	return nil
}

// sign makes an address that lists one file of a bucket, as Amazon's version 4 signatures describe.
func (k storageKey) sign(host, bucket string, now time.Time) string {
	moment := now.UTC().Format("20060102T150405Z")
	day := moment[:8]
	scope := day + "/us-east-1/s3/aws4_request"
	query := url.Values{
		"X-Amz-Algorithm": {"AWS4-HMAC-SHA256"}, "X-Amz-Credential": {k.id + "/" + scope}, "X-Amz-Date": {moment}, "X-Amz-Expires": {"60"},
		"X-Amz-SignedHeaders": {"host"}, "list-type": {"2"}, "max-keys": {"1"},
	}.Encode()
	request := sha256.Sum256([]byte("GET\n/" + bucket + "\n" + query + "\nhost:" + host + "\n\nhost\nUNSIGNED-PAYLOAD"))

	signature := []byte("AWS4" + k.secret)
	for _, part := range []string{day, "us-east-1", "s3", "aws4_request", "AWS4-HMAC-SHA256\n" + moment + "\n" + scope + "\n" + hex.EncodeToString(request[:])} {
		sum := hmac.New(sha256.New, signature)
		sum.Write([]byte(part))
		signature = sum.Sum(nil)
	}

	return "http://" + host + "/" + bucket + "?" + query + "&X-Amz-Signature=" + hex.EncodeToString(signature)
}
