package install

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"time"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/luchavez-technologies/larakube-go-cli/internal/appspec"
	"github.com/luchavez-technologies/larakube-go-cli/internal/record"
)

const lookEvery = 2 * time.Second

// critical says whether a whole server leans on the app, such as its VPN. An update of one is checked before and
// after, because a broken one takes other apps with it.
func critical(spec *appspec.Spec) bool {
	return providesAny(spec, "kubernetes_login", "dns", "monitoring", "vpn")
}

// startsSpecially says whether the app needs first steps of its own that only the LaraKube CLI knows.
func startsSpecially(spec *appspec.Spec) bool {
	return providesAny(spec, "oidc_provider", "secrets_backend", "database", "redis", "s3")
}

func providesAny(spec *appspec.Spec, names ...string) bool {
	return slices.ContainsFunc(names, func(name string) bool {
		_, ok := spec.Provides[name]

		return ok
	})
}

// running is how many copies of a part there should be and how many work. Settled means that what was asked last
// is what runs.
type running struct {
	wanted, ready int32
	settled       bool
}

func (s Server) look(ctx context.Context, ref record.Ref) (running, error) {
	wanted := func(copies *int32) int32 {
		if copies == nil {
			return 1
		}

		return *copies
	}
	if ref.Kind == "StatefulSet" {
		set, err := s.Client.AppsV1().StatefulSets(ref.Namespace).Get(ctx, ref.Name, metav1.GetOptions{})
		if err != nil {
			return running{}, err
		}
		now := running{wanted: wanted(set.Spec.Replicas), ready: set.Status.ReadyReplicas}
		now.settled = set.Status.ObservedGeneration >= set.Generation && set.Status.UpdatedReplicas == now.wanted && now.ready == now.wanted

		return now, nil
	}
	deployment, err := s.Client.AppsV1().Deployments(ref.Namespace).Get(ctx, ref.Name, metav1.GetOptions{})
	if err != nil {
		return running{}, err
	}
	now, status := running{wanted: wanted(deployment.Spec.Replicas), ready: deployment.Status.ReadyReplicas}, deployment.Status
	now.settled = status.ObservedGeneration >= deployment.Generation &&
		status.Replicas == now.wanted && status.UpdatedReplicas == now.wanted && status.AvailableReplicas == now.wanted

	return now, nil
}

func parted(refs []record.Ref) []record.Ref {
	return slices.DeleteFunc(slices.Clone(refs), func(ref record.Ref) bool { return ref.Kind != "Deployment" && ref.Kind != "StatefulSet" })
}

// healthy stops an update of an app that is in trouble already: it would hide what is wrong.
func (s Server) healthy(ctx context.Context, before []record.Ref) error {
	for _, ref := range parted(before) {
		now, err := s.look(ctx, ref)
		if apierrors.IsNotFound(err) {
			continue
		}
		if err != nil {
			return fmt.Errorf("check %s before the update: %w", ref.Name, err)
		}
		if now.ready < now.wanted {
			return fmt.Errorf("%s has %d of %d copies running: fix that before you update it. Nothing was changed", ref.Name, now.ready, now.wanted)
		}
	}

	return nil
}

// settle waits until every part runs as it was asked to.
func (s Server) settle(ctx context.Context, refs []record.Ref) error {
	deadline := time.Now().Add(restartWithin)
	for _, ref := range parted(refs) {
		for {
			now, err := s.look(ctx, ref)
			// A small server can be too busy to answer while an app starts. The deadline still holds.
			if err == nil && now.settled {
				break
			}
			if apierrors.IsNotFound(err) {
				return err
			}
			if time.Now().After(deadline) {
				return errors.Join(fmt.Errorf("%s was not ready after %s", ref.Name, restartWithin), err)
			}
			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-time.After(lookEvery):
			}
		}
	}

	return nil
}
