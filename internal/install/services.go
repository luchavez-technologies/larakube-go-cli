package install

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"net/netip"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"

	"github.com/luchavez-technologies/larakube-go-cli/internal/apply"
	"github.com/luchavez-technologies/larakube-go-cli/internal/appspec"
	"github.com/luchavez-technologies/larakube-go-cli/internal/render"
)

const browserKey = "headless_chrome"

// keepOutsideLogins moves the passwords of services on other servers into Secrets. What it returns says only where
// each one is, so none of them ends up in the app's record.
func (s Server) keepOutsideLogins(ctx context.Context, spec *appspec.Spec, wanted render.Install, namespace string) (map[string]any, error) {
	bindings := map[string]any{}
	for name, value := range wanted.Bindings {
		binding := maps.Clone(appspec.Map(value))
		bindings[name] = binding
		if binding["source"] != "external" {
			continue
		}
		say := func(key, otherwise string) string {
			if binding[key] == nil || binding[key] == "" {
				binding[key] = otherwise
			}

			return appspec.Text(binding[key])
		}
		usual := spec.TokenName("external-"+name, wanted.Instance, "")
		password, id, secret := appspec.Text(binding["password"]), appspec.Text(binding["access_key"]), appspec.Text(binding["secret_key"])

		if password != "" {
			data := map[string][]byte{say("password_secret_key", "password"): []byte(password)}
			if err := s.keep(ctx, namespace, say("password_secret_name", usual), render.Labels(spec, wanted.Instance), data); err != nil {
				return nil, fmt.Errorf("keep the login of its %s: %w", name, err)
			}
		}
		if id != "" && secret != "" {
			data := map[string][]byte{
				textOr(binding["access_key_key"], "AWS_ACCESS_KEY_ID"): []byte(id), textOr(binding["secret_key_key"], "AWS_SECRET_ACCESS_KEY"): []byte(secret),
			}
			if err := s.keep(ctx, namespace, say("credentials_secret", usual), render.Labels(spec, wanted.Instance), data); err != nil {
				return nil, fmt.Errorf("keep the key of its %s: %w", name, err)
			}
		}
		if appspec.Text(binding["bucket"]) != "" {
			say("credentials_secret", usual)
		}
		for _, hidden := range []string{"password", "access_key", "secret_key"} {
			delete(binding, hidden)
		}
	}

	return bindings, nil
}

// keep sets some keys of a Secret and leaves its others alone.
func (s Server) keep(ctx context.Context, namespace, name string, labels map[string]string, data map[string][]byte) error {
	secrets := s.Client.CoreV1().Secrets(namespace)
	_, err := secrets.Create(ctx, &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: namespace, Labels: labels}, Data: data}, metav1.CreateOptions{})
	if !apierrors.IsAlreadyExists(err) {
		return err
	}
	patch, err := json.Marshal(map[string]any{"data": data})
	if err != nil {
		return err
	}
	_, err = secrets.Patch(ctx, name, types.MergePatchType, patch, metav1.PatchOptions{})

	return err
}

// ownBrowser gives an app in a rented space a browser that no other renter can reach. Its Service comes first,
// because the browser only answers to its number on the network, which the app has to be told.
func (s Server) ownBrowser(ctx context.Context, spec *appspec.Spec, wanted render.Install, namespace string) (map[string]any, error) {
	needed, err := appspec.Facts{Inputs: answers(spec, wanted)}.Holds(appspec.String(spec.Requires[browserKey], "when"))
	if err != nil || !needed {
		return wanted.Bindings, err
	}
	service := render.BrowserService(spec, wanted.Instance, namespace)
	if err := (apply.Server{Client: s.Client, Objects: s.Objects, Kinds: s.Kinds}).Apply(ctx, []render.Object{service}, namespace); err != nil {
		return nil, fmt.Errorf("make a browser of its own: %w", err)
	}
	made, err := s.Client.CoreV1().Services(namespace).Get(ctx, appspec.String(service, "metadata", "name"), metav1.GetOptions{})
	if err != nil {
		return nil, fmt.Errorf("find its browser: %w", err)
	}
	if _, err := netip.ParseAddr(made.Spec.ClusterIP); err != nil {
		return nil, fmt.Errorf("find its browser: %w", err)
	}
	port := fmt.Sprint(made.Spec.Ports[0].Port)

	return over(wanted.Bindings, map[string]any{browserKey: map[string]any{
		"source": "own", "host": made.Spec.ClusterIP, "port": port, "url": "http://" + made.Spec.ClusterIP + ":" + port,
	}}), nil
}

func textOr(value any, otherwise string) string {
	if text := appspec.Text(value); text != "" {
		return text
	}

	return otherwise
}
