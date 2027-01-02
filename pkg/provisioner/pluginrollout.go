package provisioner

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"time"

	"k8s.io/apimachinery/pkg/api/equality"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	clusterv1 "sigs.k8s.io/cluster-api/api/core/v1beta2"
	"sigs.k8s.io/controller-runtime/pkg/client"
	ctrllog "sigs.k8s.io/controller-runtime/pkg/log"

	"github.com/kubehenge/kubehenge/pkg/plugin"
	"github.com/kubehenge/kubehenge/pkg/release"
)

const (
	pluginPassEvery = 30 * time.Second
	pluginReadyIn   = 15 * time.Minute
	pluginTrialWait = "5m0s"
)

// Plugins runs the versions of the official plugins: it reads the signed index, keeps the accepted
// files and moves one cluster to a newer version before the others.
type Plugins struct {
	R         *Reconciler
	Dir       string
	Source    PluginIndexSource
	HTTP      *http.Client
	Mirror    string
	Kubehenge string
	reach     func(context.Context, *plugin.File) (plugin.Reach, error)
}

func (*Plugins) NeedLeaderElection() bool { return true }

func (p *Plugins) Start(ctx context.Context) error {
	tick := time.NewTicker(pluginPassEvery)
	defer tick.Stop()
	for {
		if err := p.Pass(ctx); err != nil && ctx.Err() == nil {
			ctrllog.FromContext(ctx).Error(err, "the plugins")
		}
		select {
		case <-ctx.Done():
			return nil
		case <-tick.C:
		}
	}
}

// Pins are what a cluster runs of an official plugin.
func (p *Plugins) Pins(ctx context.Context, cluster *clusterv1.Cluster, addon string) (PluginPins, error) {
	v, trial, err := p.selected(ctx, cluster, plugin.ReservedPrefix+addon)
	if err != nil {
		return PluginPins{}, err
	}
	pins, err := PinnedPlugin(v.raw, addon)
	// Helm's wait makes a version whose pods never start fail its release, which holds it.
	pins.Version, pins.Trial = v.file.Version, trial
	return pins, err
}

// releasesKey is the key of a plugin's releases: the add-on of an official one, else the name.
func releasesKey(name string) string { return strings.TrimPrefix(name, plugin.ReservedPrefix) }

// Running are the pins the cluster's releases run, else those it is to get.
func (p *Plugins) Running(ctx context.Context, cluster *clusterv1.Cluster, addon string) (PluginPins, error) {
	proxies, err := pluginReleases(ctx, p.R.Reader, cluster, addon)
	if err != nil {
		return PluginPins{}, err
	}
	k, err := p.known(ctx, plugin.ReservedPrefix+addon)
	if err != nil {
		return PluginPins{}, err
	}
	runs := (&PluginUser{proxies: proxies}).Runs()
	v, stored := k.versions[runs]
	if !stored {
		return p.Pins(ctx, cluster, addon)
	}
	pins, err := PinnedPlugin(v.raw, addon)
	pins.Version = runs
	return pins, err
}

// Pass moves every official plugin on by one step, from what is stored alone.
func (p *Plugins) Pass(ctx context.Context) error {
	objects, err := p.objects(ctx)
	if err != nil {
		return err
	}
	official := slices.DeleteFunc(slices.Clone(objects), func(o *Plugin) bool { return !officialName(o.Metadata.Name) })
	outside := slices.DeleteFunc(slices.Clone(objects), func(o *Plugin) bool { return officialName(o.Metadata.Name) })
	looks := map[string]pluginLook{}
	if p.due(ctx, official) {
		var look pluginLook
		source := p.officialSource()
		look.got, look.failed = p.fetchIndex(ctx, &source)
		looks[""] = look
	}
	errs := []error{p.lookIndexes(ctx, outside, looks)}
	for _, obj := range objects {
		errs = append(errs, p.move(ctx, obj, looks))
	}
	return errors.Join(errs...)
}

func (p *Plugins) move(ctx context.Context, obj *Plugin, looks map[string]pluginLook) error {
	index := ""
	if !officialName(obj.Metadata.Name) {
		if leaving, err := p.released(ctx, obj); leaving || err != nil {
			return err
		}
		index = obj.Spec.Index
	}
	was := obj.Status
	obj.Status.Held = slices.Clone(was.Held)
	// A signed file has no index to look in.
	if look, ok := looks[index]; ok && (index != "" || officialName(obj.Metadata.Name)) {
		p.looked(ctx, obj, &look.got, look.failed)
	}
	return p.step(ctx, obj, &was)
}

// selected is the version a cluster runs of a plugin: the one on trial for the first cluster, the
// proven one for every other, and what it already runs when that one cannot be installed.
func (p *Plugins) selected(ctx context.Context, cluster *clusterv1.Cluster, name string) (pluginVersion, bool, error) {
	var none pluginVersion
	if !officialName(name) {
		if v, tried, err := p.tried(ctx, cluster, name); tried || err != nil {
			return v, tried, err
		}
	}
	obj, err := ReadPlugin(ctx, p.R.Reader, p.R.ClassNamespace, name)
	if apierrors.IsNotFound(err) && !officialName(name) {
		k, unread := p.known(ctx, name)
		if unread != nil {
			return none, false, unread
		}
		return none, false, errors.New(strings.Join(append(k.problems, "it is not installed"), " "))
	}
	if err != nil {
		return none, false, err
	}
	k, err := p.known(ctx, name)
	if err != nil {
		return none, false, err
	}
	version := obj.Status.Version
	trial := obj.Status.Candidate != "" && obj.Status.FirstCluster == client.ObjectKeyFromObject(cluster).String()
	if trial {
		version = obj.Status.Candidate
	}
	if version == "" && !officialName(name) {
		version = p.proven(&pluginTrial{obj: obj, known: k})
	}
	if version == "" {
		return none, false, errors.New(strings.Join(append(k.problems, "no version is chosen yet"), " "))
	}
	if why := p.unusable(&k, name, version); why != "" {
		proxies, unread := pluginReleases(ctx, p.R.Reader, cluster, releasesKey(name))
		if unread != nil {
			return none, false, unread
		}
		runs := (&PluginUser{proxies: proxies}).Runs()
		if _, stored := k.versions[runs]; !stored {
			return none, false, errors.New(strings.Join(append(k.problems, why), " "))
		}
		version = runs
	}
	return k.versions[version], trial, nil
}

func (p *Plugins) looked(ctx context.Context, obj *Plugin, got *fetchedIndex, failed error) {
	problems := got.warnings
	if failed != nil {
		problems = []string{fmt.Sprintf("The plugin index could not be read: %v.", failed)}
	} else {
		problems = append(slices.Clone(problems), p.fetchVersions(ctx, obj, got)...)
	}
	obj.Status.Checked = &metav1.Time{Time: p.R.now()}
	if failed == nil {
		obj.Status.Read = obj.Status.Checked
	}
	obj.Status.Look = strings.Join(problems, " ")
}

func (p *Plugins) objects(ctx context.Context) ([]*Plugin, error) {
	names, err := p.officialNames()
	if err != nil {
		return nil, err
	}
	objects := make([]*Plugin, 0, len(names))
	for _, name := range names {
		obj, err := ReadPlugin(ctx, p.R.Reader, p.R.ClassNamespace, name)
		if apierrors.IsNotFound(err) {
			obj, err = p.create(ctx, name)
		}
		if err != nil {
			return nil, err
		}
		objects = append(objects, obj)
	}
	all, listErr := ListPlugins(ctx, p.R.Reader, p.R.ClassNamespace)
	if listErr != nil {
		return nil, listErr
	}
	for _, obj := range all {
		if !officialName(obj.Metadata.Name) {
			objects = append(objects, obj)
		}
	}
	return objects, nil
}

func (p *Plugins) create(ctx context.Context, name string) (*Plugin, error) {
	obj := &Plugin{Metadata: metav1.ObjectMeta{Name: name, Namespace: p.R.ClassNamespace}}
	u, err := obj.unstructured()
	if err != nil {
		return nil, err
	}
	if err = p.R.Client.Create(ctx, u); err != nil {
		return nil, fmt.Errorf("creating the plugin %s: %w", name, err)
	}
	return pluginFrom(u)
}

// PluginUser is a live cluster that has a plugin's add-on switched on.
type PluginUser struct {
	cluster *clusterv1.Cluster
	proxies []*unstructured.Unstructured
}

// Cluster is its namespace and name.
func (u *PluginUser) Cluster() string { return client.ObjectKeyFromObject(u.cluster).String() }

// Runs is the oldest plugin version among the add-on's releases, empty when one names none.
func (u *PluginUser) Runs() string {
	oldest := ""
	for i, proxy := range u.proxies {
		v := proxy.GetAnnotations()[pluginVersionAnnotation]
		if v == "" {
			return ""
		}
		if i == 0 || olderPlugin(v, oldest) {
			oldest = v
		}
	}
	return oldest
}

func olderPlugin(a, b string) bool {
	av, aErr := release.ParseVersion(a)
	bv, bErr := release.ParseVersion(b)
	return aErr == nil && bErr == nil && av.Less(bv)
}

// releases are the cluster's HelmChartProxies of a plugin's add-on that exist.
func pluginReleases(ctx context.Context, reader client.Reader, c *clusterv1.Cluster, addon string) ([]*unstructured.Unstructured, error) {
	var found []*unstructured.Unstructured
	if _, official := pluginAddons[addon]; !official {
		return outsideReleases(ctx, reader, c, addon)
	}
	for _, suffix := range pluginAddons[addon].releases {
		proxy, err := releaseProxy(ctx, reader, c, suffix)
		if err != nil {
			return nil, err
		}
		if proxy != nil {
			found = append(found, proxy)
		}
	}
	return found, nil
}

func outsideReleases(ctx context.Context, reader client.Reader, c *clusterv1.Cluster, name string) ([]*unstructured.Unstructured, error) {
	list := &unstructured.UnstructuredList{}
	list.SetGroupVersionKind(helmChartProxyGVK.GroupVersion().WithKind("HelmChartProxyList"))
	err := reader.List(ctx, list, client.InNamespace(c.Namespace),
		client.MatchingLabels{clusterv1.ClusterNameLabel: c.Name, pluginLabel: name})
	if err != nil {
		return nil, fmt.Errorf("listing the releases of %s in cluster %s: %w", name, c.Name, err)
	}
	found := make([]*unstructured.Unstructured, len(list.Items))
	for i := range list.Items {
		found[i] = &list.Items[i]
	}
	return found, nil
}

// release is the cluster's HelmChartProxy of an add-on, or nil.
func releaseProxy(ctx context.Context, reader client.Reader, c *clusterv1.Cluster, addon string) (*unstructured.Unstructured, error) {
	proxy := &unstructured.Unstructured{}
	proxy.SetGroupVersionKind(helmChartProxyGVK)
	err := reader.Get(ctx, client.ObjectKey{Namespace: c.Namespace, Name: c.Name + "-" + addon}, proxy)
	if apierrors.IsNotFound(err) {
		return nil, nil //nolint:nilnil // not installed
	}
	if err != nil {
		return nil, fmt.Errorf("reading the release of %s in cluster %s: %w", addon, c.Name, err)
	}
	return proxy, nil
}

// PluginUsers are the live clusters that have the add-on switched on, with its release.
func PluginUsers(ctx context.Context, reader client.Reader, classNamespace, addon string) ([]PluginUser, error) {
	official, ok := pluginAddons[addon]
	if !ok && !strings.Contains(addon, ".") {
		return nil, nil
	}
	clusters := &clusterv1.ClusterList{}
	if err := reader.List(ctx, clusters); err != nil {
		return nil, fmt.Errorf("listing clusters: %w", err)
	}
	var users []PluginUser
	for i := range clusters.Items {
		c := &clusters.Items[i]
		if !ownedAndLive(c, classNamespace) {
			continue
		}
		addons, err := addonsOf(c)
		if err != nil {
			continue
		}
		if _, chosen := addons.Outside[addon]; (ok && !official.on(&addons)) || (!ok && !chosen) {
			continue
		}
		proxies, err := pluginReleases(ctx, reader, c, addon)
		if err != nil {
			return nil, err
		}
		users = append(users, PluginUser{cluster: c, proxies: proxies})
	}
	return users, nil
}

type pluginTrial struct {
	obj   *Plugin
	known knownPlugin
	users []PluginUser
	addon string
	notes []string
}

func (p *Plugins) step(ctx context.Context, obj *Plugin, was *PluginStatus) error {
	name := obj.Metadata.Name
	k, err := p.known(ctx, name)
	if err != nil {
		return err
	}
	t := &pluginTrial{obj: obj, known: k, addon: releasesKey(name), notes: slices.Clone(k.problems)}
	if t.users, err = PluginUsers(ctx, p.R.Reader, p.R.ClassNamespace, t.addon); err != nil {
		return err
	}
	try := obj.Metadata.Annotations[PluginTryAnnotation]
	retryHeld(&t.obj.Status, try)
	if err = p.decide(ctx, t, try); err != nil {
		return err
	}
	if err = p.save(ctx, t, was); err != nil {
		return err
	}
	return p.settle(ctx, t, try)
}

func retryHeld(s *PluginStatus, version string) {
	if !s.holds(version) {
		return
	}
	s.Held = slices.DeleteFunc(s.Held, func(h PluginHold) bool { return h.Version == version })
	if s.Candidate == version {
		s.Step, s.Since = PluginStepFirst, nil
	}
}

// proven is the version to start from when none is stored: what the releases run, else the newest.
func (p *Plugins) proven(t *pluginTrial) string {
	var running []release.SemVer
	for i := range t.users {
		v, err := release.ParseVersion(t.users[i].Runs())
		if err == nil && p.unusable(&t.known, t.obj.Metadata.Name, v.String()) == "" {
			running = append(running, v)
		}
	}
	if len(running) > 0 {
		return slices.MinFunc(running, compareVersions).String()
	}
	if asked := p.asked(t, release.SemVer{}); asked != "" {
		return asked
	}
	return p.newest(t, release.SemVer{})
}

// newest is the highest usable version above base that is not held, or nothing. It is bundled or
// signed: a stored file without an index only serves what already runs it.
func (p *Plugins) newest(t *pluginTrial, base release.SemVer) string {
	found := ""
	for version, v := range t.known.versions {
		if (v.bundled || v.fetched) && base.Less(v.semver) && p.unusable(&t.known, t.obj.Metadata.Name, version) == "" && !t.obj.Status.holds(version) {
			base, found = v.semver, version
		}
	}
	return found
}

// asked is the version a person installed, if it is above base and usable.
func (p *Plugins) asked(t *pluginTrial, base release.SemVer) string {
	version := reviewedOf(t.obj).Version
	v, ok := t.known.versions[version]
	if !ok || !v.fetched || !base.Less(v.semver) || p.unusable(&t.known, t.obj.Metadata.Name, version) != "" || t.obj.Status.holds(version) {
		return ""
	}
	return version
}

func (s *PluginStatus) endTrial() {
	s.Candidate, s.Step, s.FirstCluster, s.Since = "", "", "", nil
}

func (s *PluginStatus) take(version string) {
	if version != s.Version {
		s.Previous, s.Version = s.Version, version
	}
}

func (p *Plugins) decide(ctx context.Context, t *pluginTrial, try string) error {
	s, name := &t.obj.Status, t.obj.Metadata.Name
	s.Available = ""
	if s.Version == "" {
		if s.Version = p.proven(t); s.Version == "" {
			return nil
		}
	}
	if want := t.obj.Spec.Version; want != "" {
		if why := p.unusable(&t.known, name, want); why != "" && want != s.Version {
			t.notes = append(t.notes, why+" "+s.Version+" stays.")
			return nil
		}
		s.take(want)
		s.endTrial()
	}
	if why := p.unusable(&t.known, name, s.Version); why != "" {
		t.notes = append(t.notes, why+" Releases stay as they are, new installs wait.")
	}
	if t.obj.Spec.Version != "" {
		return nil
	}
	p.choose(ctx, t, try)
	if s.Candidate == "" || s.Step == PluginStepHeld {
		return nil
	}
	return p.trial(ctx, t)
}

// choose sets the version to try next. One that waits takes a click, unless this Kubehenge bundles
// it or a person just installed it.
func (p *Plugins) choose(ctx context.Context, t *pluginTrial, try string) {
	s, name := &t.obj.Status, t.obj.Metadata.Name
	if s.Candidate != "" && p.unusable(&t.known, name, s.Candidate) != "" {
		s.endTrial()
	}
	proven, err := release.ParseVersion(s.Version)
	if err != nil {
		return
	}
	above := proven
	if cand, err := release.ParseVersion(s.Candidate); err == nil {
		above = cand
	}
	newest := p.newest(t, above)
	target := cmp.Or(p.asked(t, above), newest)
	if target == "" {
		return
	}
	v := t.known.versions[target]
	waits := p.waits(ctx, t, proven, target)
	if !v.bundled && waits && target != try && target != reviewedOf(t.obj).Version {
		s.Available = target
		return
	}
	if newest != target {
		s.Available = newest
	}
	s.endTrial()
	s.Candidate, s.Step = target, PluginStepFirst
}

// waits says whether target is not taken by itself: a major version, an outside plugin's minor one,
// any with updates off, and an outside patch that adds something while its plugin asks.
func (p *Plugins) waits(ctx context.Context, t *pluginTrial, proven release.SemVer, target string) bool {
	v, updates := t.known.versions[target].semver, t.obj.Updates()
	outside := !officialName(t.obj.Metadata.Name)
	if v.Major > proven.Major || (outside && v.Minor > proven.Minor) {
		return true
	}
	if !outside {
		return updates == PluginUpdatesNever
	}
	c := p.compare(ctx, t, target)
	return updates == PluginUpdatesNever || (updates == PluginUpdatesAsk && (c.Failed != "" || len(c.New) > 0))
}

// able says why a cluster cannot take a version on trial, or nothing. The window counts until the
// cluster has it.
func (p *Plugins) able(u *PluginUser, candidate string) bool {
	c := u.cluster
	if paused(c) || RestoreBlocker(c) != "" || RestoreInProgress(c) ||
		!meta.IsStatusConditionTrue(c.Status.Conditions, clusterv1.ClusterControlPlaneAvailableCondition) ||
		meta.IsStatusConditionFalse(c.Status.Conditions, clusterv1.ClusterRemoteConnectionProbeCondition) ||
		meta.IsStatusConditionTrue(c.Status.Conditions, clusterv1.ClusterRollingOutCondition) {
		return false
	}
	if u.Runs() == candidate {
		return true
	}
	gate, err := p.R.rolloutGate(c)
	return err == nil && !gate.hold
}

// pick is the first cluster: by spec.order, else the one with the fewest nodes.
func (p *Plugins) pick(ctx context.Context, t *pluginTrial) (*PluginUser, error) {
	type ranked struct {
		user         *PluginUser
		order, nodes int
	}
	var able []ranked
	for i := range t.users {
		u := &t.users[i]
		if !p.able(u, t.obj.Status.Candidate) {
			continue
		}
		machines := &clusterv1.MachineList{}
		err := p.R.Reader.List(ctx, machines, client.InNamespace(u.cluster.Namespace),
			client.MatchingLabels{clusterv1.ClusterNameLabel: u.cluster.Name})
		if err != nil {
			return nil, fmt.Errorf("listing the machines of %s: %w", u.cluster.Name, err)
		}
		order := slices.IndexFunc(t.obj.Spec.Order, func(n string) bool { return n == u.Cluster() || n == u.cluster.Name })
		if order < 0 {
			order = len(t.obj.Spec.Order)
		}
		able = append(able, ranked{user: u, order: order, nodes: len(machines.Items)})
	}
	if len(able) == 0 {
		return nil, nil //nolint:nilnil // no cluster can take it now
	}
	first := slices.MinFunc(able, func(a, b ranked) int {
		return cmp.Or(cmp.Compare(a.order, b.order), cmp.Compare(a.nodes, b.nodes), cmp.Compare(a.user.Cluster(), b.user.Cluster()))
	})
	return first.user, nil
}

// first is the cluster on trial. One that cannot take the version hands over to one that can.
func (p *Plugins) first(ctx context.Context, t *pluginTrial) (*PluginUser, error) {
	s := &t.obj.Status
	var first *PluginUser
	if i := slices.IndexFunc(t.users, func(u PluginUser) bool { return u.Cluster() == s.FirstCluster }); i >= 0 {
		first = &t.users[i]
	}
	if first != nil && p.able(first, s.Candidate) {
		return first, nil
	}
	next, err := p.pick(ctx, t)
	if err != nil {
		return nil, err
	}
	if next == nil && len(t.users) == 1 {
		next = &t.users[0]
	}
	s.FirstCluster, s.Since = "", nil
	if next != nil {
		s.FirstCluster = next.Cluster()
	}
	return next, nil
}

func (p *Plugins) trial(ctx context.Context, t *pluginTrial) error {
	s := &t.obj.Status
	if len(t.users) == 0 {
		s.take(s.Candidate)
		s.endTrial()
		return nil
	}
	first, err := p.first(ctx, t)
	if err != nil || first == nil {
		return err
	}
	if first.Runs() != s.Candidate || !p.able(first, s.Candidate) {
		s.Since = nil
		return nil
	}
	if s.Since == nil {
		s.Since = &metav1.Time{Time: p.R.now()}
	}
	health, err := p.releasesState(ctx, first)
	switch {
	case err != nil:
		return err
	case health.ready:
		s.take(s.Candidate)
		s.endTrial()
		s.Step = PluginStepOthers
	case p.R.now().Sub(s.Since.Time) >= pluginReadyIn:
		s.Step = PluginStepHeld
		s.Held = append(s.Held, PluginHold{Version: s.Candidate, Cluster: first.Cluster(), Release: health.release, Reason: health.reason})
	}
	return nil
}

// releasesHealth names the first release that is not Ready, and why.
type releasesHealth struct {
	ready   bool
	release string
	reason  string
}

// releasesState says whether every release of the add-on is Ready, else which one is not and why.
func (p *Plugins) releasesState(ctx context.Context, u *PluginUser) (releasesHealth, error) {
	list := &unstructured.UnstructuredList{}
	list.SetGroupVersionKind(helmChartProxyGVK.GroupVersion().WithKind("HelmReleaseProxyList"))
	err := p.R.Reader.List(ctx, list, client.InNamespace(u.cluster.Namespace),
		client.MatchingLabels{clusterv1.ClusterNameLabel: u.cluster.Name})
	if err != nil {
		return releasesHealth{}, fmt.Errorf("listing the releases of %s: %w", u.cluster.Name, err)
	}
	for _, proxy := range u.proxies {
		if ready, reason := releaseState(proxy, list); !ready {
			return releasesHealth{release: strings.TrimPrefix(addonOf(u.cluster, proxy.GetName()), u.cluster.Name+"."), reason: reason}, nil
		}
	}
	return releasesHealth{ready: true}, nil
}

// releaseState says whether the release of the proxy's current chart is Ready.
func releaseState(proxy *unstructured.Unstructured, list *unstructured.UnstructuredList) (bool, string) {
	const pending = "The release is not Ready."
	if !observed(proxy) {
		return false, pending
	}
	want, _, _ := unstructured.NestedString(proxy.Object, "spec", "version")
	for i := range list.Items {
		hrp := &list.Items[i]
		if !slices.ContainsFunc(hrp.GetOwnerReferences(), func(o metav1.OwnerReference) bool {
			return o.Kind == helmChartProxyGVK.Kind && o.Name == proxy.GetName()
		}) {
			continue
		}
		runs, _, _ := unstructured.NestedString(hrp.Object, "spec", "version")
		conditions, _, _ := unstructured.NestedSlice(hrp.Object, "status", "conditions")
		for _, c := range conditions {
			m, ok := c.(map[string]any)
			if !ok || m["type"] != "Ready" {
				continue
			}
			if m["status"] == string(metav1.ConditionTrue) && runs == want && observed(hrp) {
				return true, ""
			}
			if message, ok := m["message"].(string); ok && message != "" {
				return false, message
			}
		}
	}
	return false, pending
}

func observed(u *unstructured.Unstructured) bool {
	generation, _, _ := unstructured.NestedInt64(u.Object, "status", "observedGeneration")
	return generation == u.GetGeneration()
}

func (p *Plugins) save(ctx context.Context, t *pluginTrial, was *PluginStatus) error {
	s, name := &t.obj.Status, t.obj.Metadata.Name
	if s.Step == PluginStepOthers && !slices.ContainsFunc(t.users, func(u PluginUser) bool { return u.Runs() != s.Version }) {
		s.Step = ""
	}
	if ix := t.known.accepted; ix != nil && ix.Warning(p.R.now()) != "" {
		t.notes = append(t.notes, ix.Warning(p.R.now()))
	}
	s.Unusable = ""
	if s.Version != "" {
		s.Unusable = p.unusable(&t.known, name, s.Version)
	}
	slices.Sort(t.notes)
	s.Message = strings.Join(t.notes, " ")
	s.ObservedGeneration = t.obj.Metadata.Generation
	for _, version := range []string{s.Version, s.Candidate} {
		if v, ok := t.known.versions[version]; ok {
			if err := p.storeBundled(ctx, name, &v); err != nil {
				return err
			}
		}
	}
	if equality.Semantic.DeepEqual(*was, *s) {
		return nil
	}
	u, err := t.obj.unstructured()
	if err != nil {
		return err
	}
	if err = p.R.Client.Status().Update(ctx, u); err != nil {
		return fmt.Errorf("writing the status of the plugin %s: %w", name, err)
	}
	t.obj.Metadata.ResourceVersion = u.GetResourceVersion()
	return nil
}

// settle ends what the stored status no longer needs: a request that was acted on and old files.
func (p *Plugins) settle(ctx context.Context, t *pluginTrial, try string) error {
	s := &t.obj.Status
	// What a person installed is forgotten once it runs, so that a later rollback holds.
	took := s.Version != "" && s.Version == reviewedOf(t.obj).Version
	if took {
		delete(t.obj.Metadata.Annotations, pluginReviewedAnnotation)
	}
	if try != "" || took {
		delete(t.obj.Metadata.Annotations, PluginTryAnnotation)
		if err := SavePlugin(ctx, p.R.Client, t.obj); err != nil {
			return err
		}
	}
	if s.Version == "" {
		return nil
	}
	wanted := []string{s.Version, s.Previous, s.Candidate, s.Available, t.obj.Spec.Version}
	for _, u := range t.users {
		for _, proxy := range u.proxies {
			wanted = append(wanted, proxy.GetAnnotations()[pluginVersionAnnotation])
		}
	}
	for _, h := range s.Held {
		wanted = append(wanted, h.Version)
	}
	if proven, err := release.ParseVersion(s.Version); err == nil {
		for version, v := range t.known.versions {
			if !v.semver.Less(proven) {
				wanted = append(wanted, version)
			}
		}
	}
	return p.prune(ctx, t.obj.Metadata.Name, &t.known, wanted)
}
