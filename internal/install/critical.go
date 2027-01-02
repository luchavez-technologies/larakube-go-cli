package install

import (
	"context"
	"fmt"
	"slices"

	apierrors "k8s.io/apimachinery/pkg/api/errors"

	"github.com/luchavez-technologies/larakube-go-cli/internal/appspec"
	"github.com/luchavez-technologies/larakube-go-cli/internal/record"
	"github.com/luchavez-technologies/larakube-go-cli/internal/rollout"
)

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

// healthy stops an update of an app that is in trouble already: it would hide what is wrong.
func (s Server) healthy(ctx context.Context, before []record.Ref) error {
	for _, ref := range rollout.Parts(before) {
		now, err := rollout.Look(ctx, s.Client, ref)
		if apierrors.IsNotFound(err) {
			continue
		}
		if err != nil {
			return fmt.Errorf("check %s before the update: %w", ref.Name, err)
		}
		if now.Ready < now.Wanted {
			return fmt.Errorf("%s has %d of %d copies running: fix that before you update it. Nothing was changed", ref.Name, now.Ready, now.Wanted)
		}
	}

	return nil
}
