package provisioner

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/luthermonson/go-proxmox"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/types"
	clusterv1 "sigs.k8s.io/cluster-api/api/core/v1beta2"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/kubehenge/kubehenge/pkg/templates"
)

type TemplatePool interface {
	List(ctx context.Context) ([]*proxmox.ClusterResource, error)
	Facts(ctx context.Context) (map[uint64]templates.BuildFacts, error)
	Create(ctx context.Context, t *templates.Template) (int, error)
	RemoveLeftovers(ctx context.Context, line *templates.Template, olderThan time.Duration, now time.Time) ([]int, error)
	DeleteBuild(ctx context.Context, r *proxmox.ClusterResource) error
}

const DefaultBuildsKept = 2

const (
	OlderRetries    = 3
	OlderRetryAfter = time.Hour
)

const leftoverAge = 3 * time.Hour

type TemplateRefresh struct {
	Kube           client.Reader
	Pool           TemplatePool
	ClassNamespace string
	Keep           int
	Soak           time.Duration
	Now            func() time.Time
	Log            func(format string, args ...any)
	Missing        []templates.Request
	MissingOnly    bool
	Planned        func(lines []templates.Template)
	Retry          templates.Retry
	Patches        func(ctx context.Context, minor int) (string, bool, error)
	Again          []templates.Request
	Signatures     *templates.ReleaseSignatures
	Location       string
}

type madeBuild struct {
	line  *templates.Template
	vmid  int
	older bool
}

func (r *TemplateRefresh) Run(ctx context.Context) error {
	clusters, err := r.clusters(ctx)
	if err != nil {
		return err
	}
	talos, err := r.talosReleases(ctx)
	if err != nil {
		return err
	}
	list, err := r.Pool.List(ctx)
	if err != nil {
		return fmt.Errorf("listing the templates: %w", err)
	}
	patches, errs := r.patchRequests(ctx, clusters)
	missing, refused := r.signedOnly(ctx, r.Missing)
	errs = append(errs, refused...)
	patches, _ = r.signedOnly(ctx, patches)
	lines, err := r.toBuild(clusters, talos, slices.Concat(missing, patches), poolBuilds(list), poolLines(list))
	if err != nil {
		return err
	}
	if r.Planned != nil {
		r.Planned(lines)
	}
	for i := range lines {
		made, err := r.build(ctx, &lines[i])
		if err != nil {
			r.logf("building %s failed: %v", lines[i].LineName, err)
			errs = append(errs, fmt.Errorf("building %s: %w", lines[i].LineName, err))
		} else if made.older {
			r.logf("%s (VM %d) has an older kernel than the build before. No cluster moves to it, and the controller asks for another build in %s (up to %d times)", made.line.LineName, made.vmid, OlderRetryAfter, OlderRetries)
		}
	}
	if err := r.collect(ctx, clusters, talos); err != nil {
		errs = append(errs, err)
	}
	return errors.Join(errs...)
}

func (r *TemplateRefresh) olderOf(ctx context.Context, vmid int) (bool, error) {
	list, err := r.Pool.List(ctx)
	if err != nil {
		return false, fmt.Errorf("listing the templates: %w", err)
	}
	facts, err := r.Pool.Facts(ctx)
	if err != nil {
		return false, fmt.Errorf("reading what the builds installed: %w", err)
	}
	return olderVMs(poolBuilds(list), facts)[uint64(vmid)], nil //nolint:gosec // a VM ID Proxmox VE handed out is positive
}

func olderVMs(builds map[string][]templates.Built, facts map[uint64]templates.BuildFacts) map[uint64]bool {
	out := map[uint64]bool{}
	for _, newestFirst := range builds {
		oldestFirst := slices.Clone(newestFirst)
		slices.Reverse(oldestFirst)
		recorded := make([]*templates.BuildFacts, len(oldestFirst))
		for i, b := range oldestFirst {
			if f, ok := facts[b.Resource.VMID]; ok {
				recorded[i] = &f
			}
		}
		for i, isOlder := range templates.OlderBuilds(recorded) {
			if isOlder {
				out[oldestFirst[i].Resource.VMID] = true
			}
		}
	}
	return out
}

type refreshedCluster struct {
	name  string
	lines [][]string
	t     time.Time
}

func (r *TemplateRefresh) clusters(ctx context.Context) ([]refreshedCluster, error) {
	var list clusterv1.ClusterList
	if err := r.Kube.List(ctx, &list); err != nil {
		return nil, fmt.Errorf("listing the clusters: %w", err)
	}
	var out []refreshedCluster
	for i := range list.Items {
		c := &list.Items[i]
		if !r.builds(c) || !RefreshesNodes(c) {
			continue
		}
		lines, err := ClusterLines(c)
		if err != nil {
			return nil, err
		}
		t, err := NodeImageTime(c)
		if err != nil {
			return nil, err
		}
		out = append(out, refreshedCluster{name: c.Namespace + "/" + c.Name, lines: lines, t: t})
	}
	return out, nil
}

func (r *TemplateRefresh) builds(c *clusterv1.Cluster) bool {
	id, err := locationID(c)
	return err == nil && id == cmp.Or(r.Location, FirstLocation) && ownedAndLive(c, r.ClassNamespace)
}

const MachinesBeingCreated = "machines being created"

// AskLocationRefreshes has every further Proxmox VE refresh its templates too, each in a Job of its own.
func AskLocationRefreshes(ctx context.Context, c client.Client, namespace, by string, now time.Time) error {
	locations, err := Locations(ctx, c, namespace)
	if err != nil || len(locations) == 0 {
		return err
	}
	raw, err := json.Marshal(TemplateRequest{By: by, At: now.UTC().Truncate(time.Second)})
	if err != nil {
		return fmt.Errorf("writing the request: %w", err)
	}
	asked := map[string]string{}
	for _, l := range locations {
		asked[LocationKey(RefreshRequest, l.ID)] = string(raw)
	}
	patch, err := json.Marshal(map[string]any{"data": asked})
	if err != nil {
		return fmt.Errorf("writing the requests: %w", err)
	}
	back := &corev1.ConfigMap{Namespace: namespace, Name: TemplateRequestsName}
	if err = c.Patch(ctx, back, client.RawPatch(types.MergePatchType, patch)); err != nil {
		return fmt.Errorf("asking the locations for a refresh: %w", err)
	}
	return nil
}

func BuildUsers(ctx context.Context, kube client.Reader, classNamespace string, list []*proxmox.ClusterResource, facts map[uint64]templates.BuildFacts, soak time.Duration) (map[string][]string, error) {
	r := &TemplateRefresh{Kube: kube, ClassNamespace: classNamespace}
	clusters, err := r.clusters(ctx)
	if err != nil {
		return nil, err
	}
	pending, err := r.pendingSelections(ctx)
	if err != nil {
		return nil, err
	}
	builds := poolBuilds(list)
	record := buildTimes(builds, olderVMs(builds, facts))
	users := map[string][]string{}
	for _, c := range clusters {
		for _, line := range c.lines {
			at, ok := record.Pick(line, c.t, soak)
			if !ok {
				continue
			}
			key := strings.Join(templates.NormaliseTags(append(slices.Clone(line), templates.BuildTag(at))), ";")
			if !slices.Contains(users[key], c.name) {
				users[key] = append(users[key], c.name)
			}
		}
	}
	for key := range pending {
		users[key] = append(users[key], MachinesBeingCreated)
	}
	return users, nil
}

func poolBuilds(list []*proxmox.ClusterResource) map[string][]templates.Built {
	out := map[string][]templates.Built{}
	for _, res := range list {
		tags := templates.ParseTags(res.Tags)
		if at, built := templates.BuildOf(tags); built {
			key := templates.LineKey(tags)
			out[key] = append(out[key], templates.Built{Resource: res, At: at})
		}
	}
	for key := range out {
		slices.SortFunc(out[key], func(x, y templates.Built) int { return y.At.Compare(x.At) })
	}
	return out
}

func poolLines(list []*proxmox.ClusterResource) map[string]bool {
	out := map[string]bool{}
	for _, res := range list {
		tags := templates.ParseTags(res.Tags)
		if _, built := templates.BuildOf(tags); !built {
			out[templates.LineKey(tags)] = true
		}
	}
	return out
}

func (r *TemplateRefresh) talosReleases(ctx context.Context) ([]string, error) {
	var list clusterv1.ClusterList
	if err := r.Kube.List(ctx, &list); err != nil {
		return nil, fmt.Errorf("listing the clusters: %w", err)
	}
	var out []string
	for i := range list.Items {
		c := &list.Items[i]
		if !r.builds(c) || !isTalos(c) {
			continue
		}
		for _, release := range []func(*clusterv1.Cluster) (string, error){TalosImage, TalosVersion} {
			v, err := release(c)
			if err != nil {
				return nil, err
			}
			if !slices.Contains(out, v) {
				out = append(out, v)
			}
		}
	}
	return out, nil
}

// ahead is built before a first cluster, on the first Proxmox VE only.
func (r *TemplateRefresh) ahead() []templates.Request {
	if r.Location != "" {
		return nil
	}
	return []templates.Request{{Distribution: templates.RKE2, NodeOS: templates.DefaultNodeOS}}
}

func (r *TemplateRefresh) toBuild(clusters []refreshedCluster, talos []string, asked []templates.Request, builds map[string][]templates.Built, made map[string]bool) ([]templates.Template, error) {
	var reqs []templates.Request
	if !r.MissingOnly {
		reqs = refreshedRequests(r.ahead(), clusters, builds)
		for _, v := range talos {
			reqs = append(reqs, templates.Request{Distribution: templates.Talos, TalosVersion: v})
		}
	}
	var out []templates.Template
	seen := map[string]bool{}
	add := func(req templates.Request, onlyMissing bool) error {
		t, err := templates.Plan(&req)
		if err != nil {
			return fmt.Errorf("planning the %s template: %w", req.Distribution, err)
		}
		key := templates.LineKey(t.Tags)
		if seen[key] || !t.Refreshed() && made[key] || onlyMissing && len(builds[key]) > 0 {
			return nil
		}
		seen[key] = true
		out = append(out, t)
		return nil
	}
	for _, req := range reqs {
		if err := add(req, false); err != nil {
			return nil, err
		}
	}
	for _, req := range asked {
		if err := add(req, true); err != nil {
			return nil, err
		}
	}
	for _, req := range r.Again {
		if err := add(req, false); err != nil {
			return nil, err
		}
	}
	return out, nil
}

func (r *TemplateRefresh) signedOnly(ctx context.Context, reqs []templates.Request) ([]templates.Request, []error) {
	if r.Signatures == nil {
		return reqs, nil
	}
	var out []templates.Request
	var errs []error
	for _, req := range reqs {
		if req.Distribution == templates.Kubeadm {
			note, err := r.Signatures.Check(ctx, req.KubernetesVersion)
			if note != "" {
				r.logf("%s", note)
			}
			if err != nil {
				r.logf("not building kubeadm %s: %v", req.KubernetesVersion, err)
				errs = append(errs, fmt.Errorf("kubeadm %s: %w", req.KubernetesVersion, err))
				continue
			}
		}
		out = append(out, req)
	}
	return out, errs
}

func (r *TemplateRefresh) patchRequests(ctx context.Context, clusters []refreshedCluster) ([]templates.Request, []error) {
	if r.Patches == nil || r.MissingOnly {
		return nil, nil
	}
	var reqs []templates.Request
	var errs []error
	markers := patchMarkers{read: r.Patches, newest: map[int]string{}, failed: map[int]bool{}}
	for _, c := range clusters {
		for _, line := range c.lines {
			running, ok := kubeadmVersionOf(line)
			nodeOS, known := templates.NodeOSOf(line)
			if _, _, err := templates.Available(nodeOS); !ok || !known || err != nil {
				continue
			}
			for _, minor := range []int{running.Minor, running.Minor + 1} {
				v, err := markers.of(ctx, minor)
				if err != nil {
					r.logf("%v", err)
					errs = append(errs, err)
				}
				reqs = addPatchRequest(reqs, nodeOS, v)
			}
		}
	}
	return reqs, errs
}

func addPatchRequest(reqs []templates.Request, nodeOS templates.NodeOS, v string) []templates.Request {
	req := templates.Request{Distribution: templates.Kubeadm, NodeOS: nodeOS, KubernetesVersion: v}
	if v == "" || slices.Contains(reqs, req) {
		return reqs
	}
	return append(reqs, req)
}

type patchMarkers struct {
	read   func(ctx context.Context, minor int) (string, bool, error)
	newest map[int]string
	failed map[int]bool
}

func (m *patchMarkers) of(ctx context.Context, minor int) (string, error) {
	if v, read := m.newest[minor]; read {
		return v, nil
	}
	if m.failed[minor] {
		return "", nil
	}
	v, found, err := m.read(ctx, minor)
	if err != nil {
		m.failed[minor] = true
		return "", err
	}
	if !found {
		v = ""
	}
	m.newest[minor] = v
	return v, nil
}

func refreshedRequests(reqs []templates.Request, clusters []refreshedCluster, builds map[string][]templates.Built) []templates.Request {
	add := func(line []string, kubeadm bool) {
		req, ok := templates.RequestOf(line)
		if !ok || req.Distribution == templates.Kubeadm && !kubeadm {
			return
		}
		if _, _, err := templates.Available(req.NodeOS); err == nil && !slices.Contains(reqs, req) {
			reqs = append(reqs, req)
		}
	}
	for _, c := range clusters {
		for _, line := range c.lines {
			add(line, true)
		}
	}
	for _, key := range slices.Sorted(maps.Keys(builds)) {
		add(strings.Split(key, ";"), false)
	}
	return reqs
}

func (r *TemplateRefresh) build(ctx context.Context, line *templates.Template) (madeBuild, error) {
	now := r.Now()
	retry := r.Retry
	retry.Log = r.logf
	if _, err := r.Pool.RemoveLeftovers(ctx, line, leftoverAge, now); err != nil {
		return madeBuild{}, fmt.Errorf("removing what earlier builds of %s left: %w", line.LineName, err)
	}
	if !line.Refreshed() {
		r.logf("making %s", line.Name)
		vmid, err := retry.Do(ctx, line.Name, func(ctx context.Context) (int, error) { return r.Pool.Create(ctx, line) })
		if err != nil {
			return madeBuild{}, fmt.Errorf("making %s: %w", line.Name, err)
		}
		r.logf("template %s is VM %d", line.Name, vmid)
		return madeBuild{line: line, vmid: vmid}, nil
	}
	build, err := line.Build(now)
	if err != nil {
		return madeBuild{}, fmt.Errorf("naming the build of %s: %w", line.LineName, err)
	}
	r.logf("building %s", build.Name)
	vmid, err := retry.Do(ctx, build.Name, func(ctx context.Context) (int, error) { return r.Pool.Create(ctx, &build) })
	if err != nil {
		return madeBuild{}, fmt.Errorf("building %s: %w", build.Name, err)
	}
	r.logf("template %s is VM %d", build.Name, vmid)
	older, err := r.olderOf(ctx, vmid)
	if err != nil {
		return madeBuild{}, err
	}
	return madeBuild{line: line, vmid: vmid, older: older}, nil
}

func (r *TemplateRefresh) collect(ctx context.Context, clusters []refreshedCluster, talos []string) error {
	list, err := r.Pool.List(ctx)
	if err != nil {
		return fmt.Errorf("listing the templates: %w", err)
	}
	pending, err := r.pendingSelections(ctx)
	if err != nil {
		return err
	}
	facts, err := r.Pool.Facts(ctx)
	if err != nil {
		return fmt.Errorf("reading what the builds installed: %w", err)
	}
	builds := poolBuilds(list)
	var errs []error
	for _, b := range unneededBuilds(builds, olderVMs(builds, facts), clusters, pending, max(r.Keep, 1), r.Soak) {
		r.logf("deleting %s (VM %d), which nothing clones from", b.Resource.Name, b.Resource.VMID)
		if err := r.Pool.DeleteBuild(ctx, b.Resource); err != nil {
			errs = append(errs, fmt.Errorf("deleting %s: %w", b.Resource.Name, err))
		}
	}
	for _, res := range unneededTalos(list, talos, pending, r.Missing, max(r.Keep, 1)) {
		r.logf("deleting %s (VM %d), which nothing clones from", res.Name, res.VMID)
		if err := r.Pool.DeleteBuild(ctx, res); err != nil {
			errs = append(errs, fmt.Errorf("deleting %s: %w", res.Name, err))
		}
	}
	return errors.Join(errs...)
}

func unneededTalos(list []*proxmox.ClusterResource, inUse []string, pending map[string]bool, asked []templates.Request, keep int) []*proxmox.ClusterResource {
	kept := map[string]bool{}
	for _, v := range inUse {
		kept[v] = true
	}
	for _, req := range asked {
		if req.Distribution == templates.Talos {
			kept[req.TalosVersion] = true
		}
	}
	var out []*proxmox.ClusterResource
	byMinor := talosByMinor(list)
	for _, minor := range slices.Sorted(maps.Keys(byMinor)) {
		releases := byMinor[minor]
		slices.SortFunc(releases, func(x, y talosTemplate) int { return slices.Compare(y.version[:], x.version[:]) })
		for i, r := range releases {
			if i < keep || kept[r.raw] || pendingSelects(templates.ParseTags(r.res.Tags), pending) {
				continue
			}
			out = append(out, r.res)
		}
	}
	return out
}

func pendingSelects(tags []string, pending map[string]bool) bool {
	for selector := range pending {
		if !slices.ContainsFunc(strings.Split(selector, ";"), func(s string) bool { return !slices.Contains(tags, s) }) {
			return true
		}
	}
	return false
}

type talosTemplate struct {
	res     *proxmox.ClusterResource
	version [3]int
	raw     string
}

func talosByMinor(list []*proxmox.ClusterResource) map[int][]talosTemplate {
	byMinor := map[int][]talosTemplate{}
	for _, res := range list {
		tags := templates.ParseTags(res.Tags)
		raw, ok := talosTemplateRelease(tags)
		if !ok || !isTalosLine(raw, tags) {
			continue
		}
		var v [3]int
		if _, err := fmt.Sscanf(raw, "v%d.%d.%d", &v[0], &v[1], &v[2]); err == nil {
			byMinor[v[1]] = append(byMinor[v[1]], talosTemplate{res: res, version: v, raw: raw})
		}
	}
	return byMinor
}

func isTalosLine(raw string, tags []string) bool {
	line, err := TalosLine(raw)
	return err == nil && slices.Equal(line, tags)
}

func talosTemplateRelease(tags []string) (string, bool) {
	if _, built := templates.BuildOf(tags); built {
		return "", false
	}
	for _, tag := range tags {
		if v, ok := strings.CutPrefix(tag, string(templates.Talos)+"-"); ok {
			return v, true
		}
	}
	return "", false
}

func unneededBuilds(builds map[string][]templates.Built, older map[uint64]bool, clusters []refreshedCluster, pending map[string]bool, keep int, soak time.Duration) []templates.Built {
	record := buildTimes(builds, older)
	u := usageOf(record, clusters, soak)
	var out []templates.Built
	for _, key := range record.Lines() {
		kept := keep
		if !u.run[key] && !reachable(key, u.kubeadm) {
			kept = 1
			if supersededPatch(key, record) {
				kept = 0
			}
		}
		accepted := 0
		for _, b := range builds[key] {
			full := strings.Join(templates.ParseTags(b.Resource.Tags), ";")
			isOlder := older[b.Resource.VMID]
			if !isOlder {
				accepted++
			}
			stays := accepted <= kept && (!isOlder || accepted == 0)
			if stays || u.used[key+";"+templates.BuildTag(b.At)] || pending[full] {
				continue
			}
			out = append(out, b)
		}
	}
	return out
}

func supersededPatch(key string, record NodeImageBuilds) bool {
	tags := strings.Split(key, ";")
	v, ok := kubeadmVersionOf(tags)
	if !ok {
		return false
	}
	os, _ := templates.NodeOSOf(tags)
	return slices.ContainsFunc(record.Lines(), func(other string) bool {
		otherTags := strings.Split(other, ";")
		o, isKubeadm := kubeadmVersionOf(otherTags)
		otherOS, _ := templates.NodeOSOf(otherTags)
		return isKubeadm && otherOS == os && o.Minor == v.Minor && v.less(o)
	})
}

func buildTimes(builds map[string][]templates.Built, older map[uint64]bool) NodeImageBuilds {
	record := NodeImageBuilds{}
	for key, list := range builds {
		for _, b := range list {
			if !older[b.Resource.VMID] {
				record[key] = append(record[key], b.At)
			}
		}
		slices.SortFunc(record[key], time.Time.Compare)
	}
	return record
}

type buildUsage struct {
	run, used map[string]bool
	kubeadm   map[templates.NodeOS][]kubeVersion
}

func usageOf(record NodeImageBuilds, clusters []refreshedCluster, soak time.Duration) buildUsage {
	u := buildUsage{run: map[string]bool{}, used: map[string]bool{}, kubeadm: map[templates.NodeOS][]kubeVersion{}}
	for _, c := range clusters {
		for _, line := range c.lines {
			key := templates.LineKey(line)
			u.run[key] = true
			if at, ok := record.Pick(line, c.t, soak); ok {
				u.used[key+";"+templates.BuildTag(at)] = true
			}
			if v, ok := kubeadmVersionOf(line); ok {
				os, _ := templates.NodeOSOf(line)
				u.kubeadm[os] = append(u.kubeadm[os], v)
			}
		}
	}
	return u
}

func reachable(key string, running map[templates.NodeOS][]kubeVersion) bool {
	tags := strings.Split(key, ";")
	v, ok := kubeadmVersionOf(tags)
	if !ok {
		return true
	}
	os, _ := templates.NodeOSOf(tags)
	return slices.ContainsFunc(running[os], func(r kubeVersion) bool { return r.less(v) })
}

func (r *TemplateRefresh) pendingSelections(ctx context.Context) (map[string]bool, error) {
	list := proxmoxMachineList()
	if err := r.Kube.List(ctx, list); err != nil {
		return nil, fmt.Errorf("listing the ProxmoxMachines: %w", err)
	}
	out := map[string]bool{}
	for _, pm := range list.Items {
		provisioned, _, _ := unstructured.NestedBool(pm.Object, "status", "initialization", "provisioned")
		if provisioned {
			continue
		}
		tags, _, _ := unstructured.NestedStringSlice(pm.Object, "spec", "templateSelector", "matchTags")
		if len(tags) > 0 {
			out[strings.Join(templates.NormaliseTags(tags), ";")] = true
		}
	}
	return out, nil
}

func (r *TemplateRefresh) logf(format string, args ...any) {
	if r.Log != nil {
		r.Log(format, args...)
	}
}
