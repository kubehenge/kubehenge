package provisioner

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"reflect"
	"runtime/debug"
	"slices"
	"strings"
	"time"

	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/types"
	clusterv1 "sigs.k8s.io/cluster-api/api/core/v1beta2"
	"sigs.k8s.io/controller-runtime/pkg/client"
)

const (
	ApplyAddonChangesAnnotation  = "kubehenge.dev/apply-addon-changes"
	AddonChangesAnnotation       = "kubehenge.dev/addon-changes"
	AddonChangesPendingCondition = "AddonChangesPending"
	AddonChangesWaiting          = "WaitingForWindow"

	releaseStampAnnotation  = "kubehenge.dev/release-stamp"
	settingsStampAnnotation = "kubehenge.dev/settings-stamp"

	upgradesVariable = "upgrades"

	stampLength = 16
)

type AddonChange struct {
	Addon string `json:"addon"`
	Chart string `json:"chart"`
	From  string `json:"from"`
	To    string `json:"to"`
}

type AddonChangesStatus struct {
	Opens   time.Time     `json:"opens"`
	Changes []AddonChange `json:"changes"`
}

type rolloutGate struct {
	hold    bool
	opens   time.Time
	release string
}

func (r *Reconciler) rolloutGate(cluster *clusterv1.Cluster) (rolloutGate, error) {
	g := rolloutGate{release: r.releaseStamp()}
	policy, set, err := optionalVariable[UpgradePolicy](cluster, upgradesVariable)
	if err != nil {
		return g, err
	}
	_, asked := cluster.Annotations[ApplyAddonChangesAnnotation]
	windowed := policy.Mode == upgradePatch || policy.Mode == upgradeMinor || policy.RefreshesNodeImages()
	if !set || !windowed || asked {
		return g, nil
	}
	now := r.now()
	open, err := policy.Window.Open(now)
	if err != nil || open {
		return g, err
	}
	g.hold = true
	g.opens, err = policy.Window.Next(now)
	return g, err
}

func (r *Reconciler) releaseStamp() string {
	parts := []string{fmt.Sprintf("%#v", &r.Charts)}
	if info, ok := debug.ReadBuildInfo(); ok {
		parts = append(parts, info.Main.Version)
		for _, s := range info.Settings {
			if s.Key == "vcs.revision" {
				parts = append(parts, s.Value)
			}
		}
	}
	return stamp(parts...)
}

var ownVariables = []string{headlampAddon, monitoringAddon, logsAddon, backupsVariable, istioAddon, gitopsVariable, rancherAddon}

var proxyReads = map[string][]string{
	headlampAddon:   {headlampAddon},
	monitoringAddon: {monitoringAddon, logsAddon},
	veleroRelease:   {backupsVariable},
	kyvernoAddon:    nil,
}

func settingsStamp(cluster *clusterv1.Cluster, suffix string) string {
	reads, listed := proxyReads[suffix]
	parts := make([]string, 0, len(cluster.Spec.Topology.Variables))
	for _, v := range cluster.Spec.Topology.Variables {
		if v.Name == upgradesVariable || (listed && slices.Contains(ownVariables, v.Name) && !slices.Contains(reads, v.Name)) {
			continue
		}
		parts = append(parts, v.Name+"="+string(v.Value.Raw))
	}
	slices.Sort(parts)
	return stamp(parts...)
}

func stamp(parts ...string) string {
	h := sha256.New()
	for _, p := range parts {
		_, _ = h.Write([]byte(p))
		_, _ = h.Write([]byte{0})
	}
	return hex.EncodeToString(h.Sum(nil))[:stampLength]
}

func (r *Reconciler) applyProxy(ctx context.Context, cluster *clusterv1.Cluster, p *unstructured.Unstructured, addons *Addons) (bool, error) {
	if len(addons.pluginWaits) > 0 && p.GetName() == headlampProxy(cluster) {
		return false, nil
	}
	g := addons.rollout
	if p.GetName() == headlampProxy(cluster) && addons.headlampPin != "" {
		g.release = stamp(g.release, addons.headlampPin)
	}
	desired := p.Object["spec"]
	settings := settingsStamp(cluster, strings.TrimPrefix(p.GetName(), cluster.Name+"-"))
	version := ""
	if p.GetName() == headlampProxy(cluster) {
		version = addons.headlampVersion
	}
	var held *AddonChange
	var removing bool
	mutate := func(got *unstructured.Unstructured) {
		if !got.GetDeletionTimestamp().IsZero() {
			removing = true
			return
		}
		if got.GetResourceVersion() != "" {
			if change, wait := g.holds(got, desired, cluster.Name, settings); wait {
				held = &change
				return
			}
		}
		got.Object["spec"] = desired
		annotations := got.GetAnnotations()
		if annotations == nil {
			annotations = map[string]string{}
		}
		annotations[releaseStampAnnotation], annotations[settingsStampAnnotation] = g.release, settings
		if version != "" {
			annotations[pluginVersionAnnotation] = version
		}
		got.SetAnnotations(annotations)
	}
	err := applyOwned(ctx, r.Client, cluster, p, mutate)
	if held != nil {
		addons.pending = append(addons.pending, *held)
	}
	return removing, err
}

func releaseNotReady(p *unstructured.Unstructured) bool {
	conditions, _, _ := unstructured.NestedSlice(p.Object, "status", "conditions")
	for _, c := range conditions {
		if m, ok := c.(map[string]any); ok && m["type"] == "Ready" {
			return m["status"] != string(metav1.ConditionTrue)
		}
	}
	return false
}

func (g *rolloutGate) holds(stored *unstructured.Unstructured, desired any, cluster, settings string) (AddonChange, bool) {
	if !g.hold || releaseNotReady(stored) || covers(stored.Object["spec"], desired) {
		return AddonChange{}, false
	}
	a := stored.GetAnnotations()
	if a[releaseStampAnnotation] == "" || a[releaseStampAnnotation] == g.release || a[settingsStampAnnotation] != settings {
		return AddonChange{}, false
	}
	return AddonChange{
		Addon: strings.TrimPrefix(stored.GetName(), cluster+"-"),
		Chart: specText(desired, "chartName"),
		From:  chartVersion(specText(stored.Object["spec"], "version")),
		To:    chartVersion(specText(desired, "version")),
	}, true
}

func specText(spec any, key string) string {
	m, ok := spec.(map[string]any)
	if !ok {
		return ""
	}
	if s, isText := m[key].(string); isText {
		return s
	}
	return ""
}

func chartVersion(pinned string) string {
	v, _, _ := strings.Cut(pinned, "@")
	return v
}

func covers(have, want any) bool {
	wm, ok := want.(map[string]any)
	if !ok {
		return reflect.DeepEqual(have, want)
	}
	hm, ok := have.(map[string]any)
	if !ok {
		return false
	}
	for k, w := range wm {
		if h, found := hm[k]; !found || !covers(h, w) {
			return false
		}
	}
	return true
}

func (r *Reconciler) recordAddonChanges(ctx context.Context, cluster *clusterv1.Cluster, addons *Addons) error {
	changes, g := addons.pending, addons.rollout
	value := any(nil)
	if len(changes) > 0 {
		raw, err := json.Marshal(AddonChangesStatus{Opens: g.opens.UTC(), Changes: changes})
		if err != nil {
			return fmt.Errorf("recording the add-on changes that wait: %w", err)
		}
		value = string(raw)
	}
	_, asked := cluster.Annotations[ApplyAddonChangesAnnotation]
	if current, has := cluster.Annotations[AddonChangesAnnotation]; has != (value != nil) || (has && current != value) || asked {
		body := map[string]any{AddonChangesAnnotation: value}
		if asked {
			body[ApplyAddonChangesAnnotation] = nil
		}
		patch, err := json.Marshal(map[string]any{"metadata": map[string]any{annotationsKey: body}})
		if err != nil {
			return fmt.Errorf("recording the add-on changes that wait: %w", err)
		}
		target := &clusterv1.Cluster{}
		target.Namespace, target.Name = cluster.Namespace, cluster.Name
		if err := r.Client.Patch(ctx, target, client.RawPatch(types.MergePatchType, patch)); err != nil {
			return fmt.Errorf("recording the add-on changes that wait: %w", err)
		}
	}
	return r.markAddonChanges(ctx, cluster, changes, g.opens)
}

func (r *Reconciler) markAddonChanges(ctx context.Context, cluster *clusterv1.Cluster, changes []AddonChange, opens time.Time) error {
	found := meta.FindStatusCondition(cluster.Status.Conditions, AddonChangesPendingCondition)
	if len(changes) == 0 {
		if found == nil {
			return nil
		}
		_, err := markCluster(ctx, r.Client, r.Reader, client.ObjectKeyFromObject(cluster), AddonChangesPendingCondition, nil)
		return err
	}
	cond := metav1.Condition{
		Type: AddonChangesPendingCondition, Status: metav1.ConditionTrue, Reason: AddonChangesWaiting,
		Message: changesText(changes) + " wait for the upgrade window, which opens " + opens.UTC().Format(time.RFC3339),
	}
	if found != nil && found.Status == cond.Status && found.Reason == cond.Reason && found.Message == shorten(cond.Message, watchMessageMax) {
		return nil
	}
	_, err := markCluster(ctx, r.Client, r.Reader, client.ObjectKeyFromObject(cluster), AddonChangesPendingCondition, &cond)
	return err
}

func changesText(changes []AddonChange) string {
	parts := make([]string, 0, len(changes))
	for _, c := range changes {
		if c.From == c.To {
			parts = append(parts, c.Addon+" values")
			continue
		}
		parts = append(parts, c.Addon+" "+c.From+" to "+c.To)
	}
	return strings.Join(parts, ", ")
}

func (a *Addons) untilWindow(now time.Time) (time.Duration, bool) {
	if len(a.pending) == 0 || a.rollout.opens.IsZero() {
		return 0, false
	}
	until := max(a.rollout.opens.Sub(now), 0) + time.Second
	return until, until < resync
}
