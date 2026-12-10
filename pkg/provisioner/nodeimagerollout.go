package provisioner

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"time"

	"k8s.io/apimachinery/pkg/types"
	"k8s.io/apimachinery/pkg/util/validation/field"
	clusterv1 "sigs.k8s.io/cluster-api/api/core/v1beta2"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/kubehenge/kubehenge/pkg/templates"
)

// NodeImageRolloutAnnotation on a Cluster asks the upgrader to move its nodes to a template build
// now: the build's tag, such as build-202611290141. It is the scheduled refresh's own move, made
// without waiting for the window or the soak time, once the cluster is settled. The upgrader
// removes it when the nodes have moved, or when they run that build or a newer one already.
const NodeImageRolloutAnnotation = "kubehenge.dev/node-image-rollout"

var buildTagPattern = regexp.MustCompile(`^build-\d{12}$`)

// Build is the time of the line's build with the tag, when it is offered to clusters.
func (b NodeImageBuilds) Build(line []string, tag string) (time.Time, bool) {
	for _, at := range b[templates.LineKey(line)] {
		if templates.BuildTag(at) == tag {
			return at, true
		}
	}
	return time.Time{}, false
}

// rolloutMove is the move a cluster's rollout request makes: the first of its lines that runs an
// older build than the requested one, which it moves to. Zero times when no line does.
func rolloutMove(builds NodeImageBuilds, c *clusterv1.Cluster, tag string, now time.Time, soak time.Duration) (waiting, error) {
	t, err := NodeImageTime(c)
	if err != nil {
		return waiting{}, err
	}
	lines, err := ClusterLines(c)
	if err != nil {
		return waiting{}, err
	}
	for _, line := range lines {
		to, ok := builds.Build(line, tag)
		if !ok {
			continue
		}
		if from, _ := builds.Pick(line, t, soak); to.After(from) {
			return waiting{from: from, to: to, at: refreshTime(builds, line, to, now, soak)}, nil
		}
	}
	return waiting{}, nil
}

// RolloutPlan is what rolling a template build out now does to the clusters on its line.
type RolloutPlan struct {
	// Using are the clusters whose machines are cloned from the line.
	Using []client.ObjectKey
	// Move are those of them that run an older build, which the rollout moves.
	Move []client.ObjectKey
	// Busy are those of them that are not settled: paused, restoring or still rolling out.
	Busy []client.ObjectKey
}

// PlanRollout reads which clusters of Kubehenge's classes clone from the line of the template tags
// and what a rollout of the build with the tag does to them. A cluster with node image refreshes
// off stays where it is, as it does on schedule.
func PlanRollout(ctx context.Context, r client.Reader, classNamespace string, tags []string, tag string, soak time.Duration, now time.Time) (RolloutPlan, error) {
	var clusters clusterv1.ClusterList
	if err := r.List(ctx, &clusters); err != nil {
		return RolloutPlan{}, fmt.Errorf("listing the clusters: %w", err)
	}
	key := templates.LineKey(tags)
	var plan RolloutPlan
	for i := range clusters.Items {
		c := &clusters.Items[i]
		if !ownedAndLive(c, classNamespace) || !RefreshesNodes(c) {
			continue
		}
		uses, err := usesLine(c, key)
		if err != nil {
			return RolloutPlan{}, err
		}
		if !uses {
			continue
		}
		at := client.ObjectKeyFromObject(c)
		plan.Using = append(plan.Using, at)
		if !settled(c) {
			plan.Busy = append(plan.Busy, at)
		}
		builds, err := ClassBuilds(ctx, r, c)
		if errors.Is(err, errNoBuildsRecorded) {
			continue
		}
		if err != nil {
			return RolloutPlan{}, err
		}
		if move, err := rolloutMove(builds, c, tag, now, soak); err != nil {
			return RolloutPlan{}, err
		} else if !move.to.IsZero() {
			plan.Move = append(plan.Move, at)
		}
	}
	return plan, nil
}

// usesLine tells whether the cluster refreshes node images and clones from the line.
func usesLine(c *clusterv1.Cluster, key string) (bool, error) {
	policy, _, err := optionalVariable[UpgradePolicy](c, "upgrades")
	if err != nil || !policy.RefreshesNodeImages() {
		return false, err
	}
	lines, err := ClusterLines(c)
	if err != nil {
		return false, err
	}
	return slices.ContainsFunc(lines, func(line []string) bool { return templates.LineKey(line) == key }), nil
}

// RequestRollout asks the upgrader to move the clusters to the build with the tag, as kubectl
// annotate does.
func RequestRollout(ctx context.Context, kube client.Client, clusters []client.ObjectKey, tag string) error {
	patch, err := json.Marshal(map[string]any{"metadata": map[string]any{annotationsKey: map[string]any{NodeImageRolloutAnnotation: tag}}})
	if err != nil {
		return fmt.Errorf("writing the rollout request: %w", err)
	}
	for _, key := range clusters {
		target := &clusterv1.Cluster{}
		target.Namespace, target.Name = key.Namespace, key.Name
		if err := kube.Patch(ctx, target, client.RawPatch(types.MergePatchType, patch)); err != nil {
			return fmt.Errorf("asking cluster %s to roll out %s: %w", key, tag, err)
		}
	}
	return nil
}

// validateRolloutRequest checks a rollout request when it is made or changed. A cluster that holds
// one already is not held to it for unrelated edits.
func validateRolloutRequest(ctx context.Context, old, c *clusterv1.Cluster, classOf classReader) error {
	tag, asked := c.Annotations[NodeImageRolloutAnnotation]
	if !asked || (old != nil && old.Annotations[NodeImageRolloutAnnotation] == tag) {
		return nil
	}
	if why := Busy(c); why != "" {
		return invalid(c, field.ErrorList{field.Forbidden(field.NewPath("metadata", "annotations").Key(NodeImageRolloutAnnotation), BusyRefusal(why))})
	}
	class, err := classOf(ctx)
	if err != nil || class == nil {
		return err
	}
	builds, err := recordedBuilds(class)
	if err != nil && !errors.Is(err, errNoBuildsRecorded) {
		return err
	}
	return invalid(c, validateNodeImageRollout(c, builds))
}

// validateNodeImageRollout holds a rollout request to a build the cluster's lines have, on a cluster
// whose nodes are cloned from template builds.
func validateNodeImageRollout(c *clusterv1.Cluster, builds NodeImageBuilds) field.ErrorList {
	tag, ok := c.Annotations[NodeImageRolloutAnnotation]
	if !ok {
		return nil
	}
	path := field.NewPath("metadata", "annotations").Key(NodeImageRolloutAnnotation)
	if !buildTagPattern.MatchString(tag) {
		return field.ErrorList{field.Invalid(path, tag, "name a template build as kubehenge template list shows it, such as build-202611290141")}
	}
	if !RefreshesNodes(c) {
		return field.ErrorList{field.Forbidden(path, "Talos nodes are not cloned from template builds")}
	}
	lines, err := ClusterLines(c)
	if err != nil {
		return field.ErrorList{field.Invalid(path, tag, err.Error())}
	}
	for _, line := range lines {
		if _, ok := builds.Build(line, tag); ok {
			return nil
		}
	}
	return field.ErrorList{field.NotFound(path, tag+" is not a build offered to this cluster's template lines")}
}
