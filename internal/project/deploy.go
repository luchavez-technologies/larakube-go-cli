package project

import (
	"context"
	"errors"
	"fmt"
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
	"github.com/luchavez-technologies/larakube-go-cli/internal/certificates"
	"github.com/luchavez-technologies/larakube-go-cli/internal/image"
	"github.com/luchavez-technologies/larakube-go-cli/internal/record"
	"github.com/luchavez-technologies/larakube-go-cli/internal/rollout"
)

const (
	startsWithin = 5 * time.Minute
	resolver     = "traefik.ingress.kubernetes.io/router.tls.certresolver"
)

// Server is where projects go. HTTP reaches the DNS provider.
type Server struct {
	Client  kubernetes.Interface
	Objects dynamic.Interface
	Kinds   meta.RESTMapper
	HTTP    *http.Client
}

// Deliver builds an image and puts it on the server.
type Deliver func(ctx context.Context, build image.Build) error

// Deploy has a project's image delivered, and returns once the new version runs. The old one keeps
// running until then. What can go wrong before the build is checked first, because a build takes minutes.
func Deploy(ctx context.Context, p Project, environment string, to Server, now time.Time, deliver Deliver) error {
	files, err := p.Files(environment)
	if err != nil {
		return err
	}
	name := p.Name + ":" + now.UTC().Format("20060102-150405")
	if err := files.use(p.Name, name); err != nil {
		return err
	}
	if err := to.hasSettings(ctx, files, environment); err != nil {
		return err
	}
	platform, err := image.PlatformOf(ctx, to.Client)
	if err != nil {
		return err
	}
	if err := to.certificates(ctx, files); err != nil {
		return err
	}

	build := image.Build{Name: name, Folder: p.Folder, File: p.Dockerfile(), Target: "deploy", Platform: platform}
	if err := deliver(ctx, build); err != nil {
		return err
	}

	if err := to.makeNamespace(ctx, files.Namespace); err != nil {
		return err
	}
	if err := (apply.Server{Client: to.Client, Objects: to.Objects, Kinds: to.Kinds}).Apply(ctx, files.Objects, files.Namespace); err != nil {
		return err
	}

	return rollout.Wait(ctx, to.Client, record.Created(files.Objects, files.Namespace), startsWithin)
}

// hasSettings checks that the Secrets and ConfigMaps the project can't start without are there. They hold its
// passwords, so they are not among its files.
func (s Server) hasSettings(ctx context.Context, files Files, environment string) error {
	wanted := map[string]bool{}
	walk(files.Objects, func(object map[string]any) {
		for field, kind := range map[string]string{"secretRef": "Secret", "secretKeyRef": "Secret", "configMapRef": "ConfigMap", "configMapKeyRef": "ConfigMap"} {
			ref, _ := object[field].(map[string]any)
			name, _ := ref["name"].(string)
			if optional, _ := ref["optional"].(bool); name != "" && !optional {
				wanted[kind+" "+name] = true
			}
		}
	})
	for _, ref := range record.Created(files.Objects, files.Namespace) {
		delete(wanted, ref.Kind+" "+ref.Name)
	}

	var missing []string
	for one := range wanted {
		kind, name, _ := strings.Cut(one, " ")
		var err error
		if kind == "Secret" {
			_, err = s.Client.CoreV1().Secrets(files.Namespace).Get(ctx, name, metav1.GetOptions{})
		} else {
			_, err = s.Client.CoreV1().ConfigMaps(files.Namespace).Get(ctx, name, metav1.GetOptions{})
		}
		if apierrors.IsNotFound(err) {
			missing = append(missing, one)
		} else if err != nil {
			return fmt.Errorf("check the project's settings: %w", err)
		}
	}
	if len(missing) > 0 {
		slices.Sort(missing)

		return fmt.Errorf("the server does not have the project's settings yet (%s): send them with `larakube dotenv:push %s`", strings.Join(missing, ", "), environment)
	}

	return nil
}

// certificates lets the project's addresses prove themselves in the way this server can.
func (s Server) certificates(ctx context.Context, files Files) error {
	var addresses []string
	var routes []map[string]any
	for _, object := range files.Objects {
		if object["kind"] != "Ingress" {
			continue
		}
		about, _ := object["metadata"].(map[string]any)
		notes, _ := about["annotations"].(map[string]any)
		if notes[resolver] != certificates.Usual {
			continue
		}
		routes = append(routes, notes)
		walk(object["spec"], func(inner map[string]any) {
			if host, _ := inner["host"].(string); host != "" && !slices.Contains(addresses, host) {
				addresses = append(addresses, host)
			}
		})
	}
	if len(routes) == 0 {
		return nil
	}
	method, err := certificates.Server{Client: s.Client, HTTP: s.HTTP}.Method(ctx, addresses, true)
	if err != nil {
		return err
	}
	for _, notes := range routes {
		notes[resolver] = method
	}

	return nil
}

func (s Server) makeNamespace(ctx context.Context, name string) error {
	_, err := s.Client.CoreV1().Namespaces().Create(ctx, &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: name}}, metav1.CreateOptions{})
	if err != nil && !apierrors.IsAlreadyExists(err) {
		return errors.Join(fmt.Errorf("make the project's namespace %s", name), err)
	}

	return nil
}
