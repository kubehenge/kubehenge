package provisioner

import (
	"context"
	"errors"
	"fmt"
	"strings"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/client-go/util/retry"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/kubehenge/kubehenge/pkg/plugin"
	"github.com/kubehenge/kubehenge/pkg/release"
)

// PluginEdit changes a plugin as an admin asked and says what it did.
type PluginEdit func(*Plugin) (string, error)

// OfficialPlugin is the object's name: a name without a publisher is an official plugin's.
func OfficialPlugin(name string) string {
	if strings.Contains(name, ".") {
		return name
	}
	return plugin.ReservedPrefix + name
}

// ChangePlugin edits a plugin, again when the controller wrote it in between.
func ChangePlugin(ctx context.Context, kube client.Client, namespace, name string, edit PluginEdit) (string, error) {
	said := ""
	err := retry.RetryOnConflict(retry.DefaultRetry, func() error {
		p, err := ReadPlugin(ctx, kube, namespace, OfficialPlugin(name))
		if err != nil {
			return err
		}
		if said, err = edit(p); err != nil {
			return err
		}
		return SavePlugin(ctx, kube, p)
	})
	if err != nil {
		return "", fmt.Errorf("changing the plugin: %w", err)
	}
	return said, nil
}

// PluginRefusal is why an edit did not apply, apart from a fault of the management cluster.
func PluginRefusal(err error) (string, bool) {
	var status apierrors.APIStatus
	cause := errors.Unwrap(err)
	if cause == nil || errors.As(err, &status) {
		return "", false
	}
	return cause.Error(), true
}

func tryVersion(p *Plugin, version string) {
	if p.Metadata.Annotations == nil {
		p.Metadata.Annotations = map[string]string{}
	}
	p.Metadata.Annotations[PluginTryAnnotation] = version
}

// HoldPlugin keeps a plugin at version, or at the one it runs when that is empty.
func HoldPlugin(version string) PluginEdit {
	return func(p *Plugin) (string, error) {
		held := version
		if held == "" {
			held = p.Status.Version
		}
		if held == "" {
			return "", fmt.Errorf("%s runs no version yet: name one", p.Metadata.Name)
		}
		p.Spec.Version = held
		return p.Metadata.Name + " held at " + held, nil
	}
}

func UnholdPlugin(p *Plugin) (string, error) {
	p.Spec.Version = ""
	return p.Metadata.Name + " takes new versions again", nil
}

func RetryPlugin(p *Plugin) (string, error) {
	held := p.Status.Held
	if len(held) == 0 {
		return "", fmt.Errorf("no version of %s is stopped", p.Metadata.Name)
	}
	version := held[len(held)-1].Version
	tryVersion(p, version)
	for _, newer := range []string{p.Status.Candidate, p.Status.Version} {
		if NewerVersion(newer, version) {
			return p.Metadata.Name + " " + version + " is no longer stopped, but " + newer + " replaced it, so it is not tried again", nil
		}
	}
	return "trying " + p.Metadata.Name + " " + version + " again", nil
}

// NewerVersion says whether a is a higher version than b.
func NewerVersion(a, b string) bool {
	av, aerr := release.ParseVersion(a)
	bv, berr := release.ParseVersion(b)
	return aerr == nil && berr == nil && bv.Less(av)
}

func UpdatePlugin(p *Plugin) (string, error) {
	if p.Status.Available == "" {
		return "", fmt.Errorf("no version of %s waits for you", p.Metadata.Name)
	}
	tryVersion(p, p.Status.Available)
	return "updating " + p.Metadata.Name + " to " + p.Status.Available + ", one cluster first", nil
}

// RollBackVersion is the proven version while another is on trial or stopped, else the one before.
func RollBackVersion(p *Plugin) string {
	if p.Status.Candidate != "" {
		return p.Status.Version
	}
	return p.Status.Previous
}

// RollBackPlugin pins the version before.
func RollBackPlugin(p *Plugin) (string, error) {
	version := RollBackVersion(p)
	if version == "" {
		return "", fmt.Errorf("%s has no earlier version to go back to", p.Metadata.Name)
	}
	p.Spec.Version = version
	return p.Metadata.Name + " rolled back and held at " + version, nil
}
