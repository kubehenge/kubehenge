package provisioner

import (
	"context"
	"maps"
	"strings"

	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	clusterv1 "sigs.k8s.io/cluster-api/api/core/v1beta2"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/webhook/admission"
)

const (
	UpgradeFindingsMinorCondition = "UpgradeFindingsNextMinor"
	UpgradeFindingsPatchCondition = "UpgradeFindingsNextPatch"
)

const UpgradeFound = "Found"

func findingsMessage(target string, lines []string) string {
	return target + "\n" + strings.Join(lines, "\n")
}

func (u *Upgrader) recordChecks(ctx context.Context, c *clusterv1.Cluster, channels map[string]Channels) {
	if u.Checker == nil || !ownedAndLive(c, u.ClassNamespace) {
		return
	}
	running, ok := parseKubeVersion(c.Spec.Topology.Version)
	if !ok {
		return
	}
	ch, err := u.channelsOf(ctx, c, channels)
	if err != nil {
		return
	}
	log := ctrl.LoggerFrom(ctx).WithName("upgrader")
	history, read := APIHistory{}, false
	defer func() {
		if read {
			u.keepHistory(ctx, c, history)
		}
	}()
	for _, tc := range []struct {
		condition string
		target    kubeVersion
		offered   bool
	}{
		{UpgradeFindingsMinorCondition, ch.Latest[running.Minor+1], ch.Latest[running.Minor+1].Raw != ""},
		{UpgradeFindingsPatchCondition, ch.Latest[running.Minor], running.less(ch.Latest[running.Minor])},
	} {
		var cond *metav1.Condition
		if tc.offered {
			found := u.Checker.Check(ctx, c, tc.target.Raw)
			if found.History != nil {
				maps.Copy(history, found.History)
				read = true
			}
			found.Unchecked = nil
			if lines := found.Lines(); len(lines) > 0 {
				cond = &metav1.Condition{Status: metav1.ConditionTrue, Reason: UpgradeFound, Message: findingsMessage(tc.target.Raw, lines)}
			}
		}
		if _, err := markCluster(ctx, u.Client, nil, client.ObjectKeyFromObject(c), tc.condition, cond); err != nil {
			log.Error(err, "recording what an upgrade would run into", "cluster", client.ObjectKeyFromObject(c))
		}
	}
}

func (u *Upgrader) keepHistory(ctx context.Context, c *clusterv1.Cluster, history APIHistory) {
	have := c.Annotations[DeprecatedUseAnnotation]
	want := ""
	if len(history) > 0 {
		want = history.Encode()
	}
	if have == want {
		return
	}
	changed := c.DeepCopy()
	if want == "" {
		delete(changed.Annotations, DeprecatedUseAnnotation)
	} else {
		if changed.Annotations == nil {
			changed.Annotations = map[string]string{}
		}
		changed.Annotations[DeprecatedUseAnnotation] = want
	}
	if err := u.Client.Patch(ctx, changed, client.MergeFrom(c)); err != nil {
		ctrl.LoggerFrom(ctx).WithName("upgrader").Error(err, "keeping the deprecated APIs' request counts", "cluster", client.ObjectKeyFromObject(c))
	}
}

const UpgradeWarningPrefix = "Upgrading to "

func upgradeWarnings(old, c *clusterv1.Cluster) admission.Warnings {
	if old == nil || old.Spec.Topology.Version == c.Spec.Topology.Version {
		return nil
	}
	from, okFrom := parseKubeVersion(old.Spec.Topology.Version)
	to, okTo := parseKubeVersion(c.Spec.Topology.Version)
	if !okFrom || !okTo {
		return nil
	}
	kind := UpgradeFindingsPatchCondition
	switch {
	case to.Minor == from.Minor+1:
		kind = UpgradeFindingsMinorCondition
	case to.Minor != from.Minor:
		return nil
	}
	cond := meta.FindStatusCondition(old.Status.Conditions, kind)
	if cond == nil || cond.Status != metav1.ConditionTrue {
		return nil
	}
	target, rest, _ := strings.Cut(cond.Message, "\n")
	if stored, ok := parseKubeVersion(target); !ok || stored.Minor != to.Minor {
		return nil
	}
	var out admission.Warnings
	for line := range strings.SplitSeq(rest, "\n") {
		if line != "" {
			out = append(out, UpgradeWarningPrefix+c.Spec.Topology.Version+": "+line)
		}
	}
	return out
}
