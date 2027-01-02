package provisioner

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/luthermonson/go-proxmox"
	"k8s.io/apimachinery/pkg/api/meta"
	"k8s.io/apimachinery/pkg/types"
	toolscache "k8s.io/client-go/tools/cache"
	"k8s.io/client-go/tools/events"
	"k8s.io/client-go/util/retry"
	"k8s.io/utils/ptr"
	clusterv1 "sigs.k8s.io/cluster-api/api/core/v1beta2"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/cache"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/kubehenge/kubehenge/pkg/templates"
)

type UpgradePolicy struct {
	Mode       string `json:"mode"`
	Window     Window `json:"window"`
	NodeImages *bool  `json:"nodeImages,omitempty"`
}

type Window struct {
	Weekdays        []string `json:"weekdays,omitempty"`
	MonthDays       []int    `json:"monthDays,omitempty"`
	Start           string   `json:"start,omitempty"`
	DurationMinutes int      `json:"durationMinutes,omitempty"`
	TimeZone        string   `json:"timeZone,omitempty"`
}

const defaultWindowMinutes = 240

func (w *Window) Open(now time.Time) (bool, error) {
	loc, hm, err := w.zoneAndStart()
	if err != nil {
		return false, err
	}
	minutes := w.DurationMinutes
	if minutes == 0 {
		minutes = defaultWindowMinutes
	}
	t := now.In(loc)
	for _, back := range []int{0, 1} {
		day := t.AddDate(0, 0, -back)
		if !w.onDay(day) {
			continue
		}
		opens := time.Date(day.Year(), day.Month(), day.Day(), hm.Hour(), hm.Minute(), 0, 0, loc)
		if !t.Before(opens) && t.Before(opens.Add(time.Duration(minutes)*time.Minute)) {
			return true, nil
		}
	}
	return false, nil
}

func (w *Window) zoneAndStart() (*time.Location, time.Time, error) {
	loc, err := time.LoadLocation(cmp.Or(w.TimeZone, siteZone()))
	if err != nil {
		return nil, time.Time{}, fmt.Errorf("window time zone: %w", err)
	}
	start := cmp.Or(w.Start, "02:00")
	hm, err := time.Parse("15:04", start)
	if err != nil {
		return nil, time.Time{}, fmt.Errorf("window start %q: %w", start, err)
	}
	return loc, hm, nil
}

func (w *Window) onDay(d time.Time) bool {
	if len(w.Weekdays) == 0 && len(w.MonthDays) == 0 {
		return true
	}
	return slices.Contains(w.Weekdays, d.Weekday().String()[:3]) || slices.Contains(w.MonthDays, d.Day())
}

type kubeVersion struct {
	Minor, Patch, Build int
	Raw                 string
}

var kubeVersionFormat = regexp.MustCompile(`^v1\.(\d+)\.(\d+)(?:\+(?:rke2r|k3s)(\d+))?$`)

func parseKubeVersion(s string) (kubeVersion, bool) {
	m := kubeVersionFormat.FindStringSubmatch(s)
	if m == nil {
		return kubeVersion{}, false
	}
	minor, _ := strconv.Atoi(m[1])
	patch, _ := strconv.Atoi(m[2])
	build, _ := strconv.Atoi(m[3])
	return kubeVersion{Minor: minor, Patch: patch, Build: build, Raw: s}, true
}

func (a kubeVersion) less(b kubeVersion) bool {
	if a.Minor != b.Minor {
		return a.Minor < b.Minor
	}
	if a.Patch != b.Patch {
		return a.Patch < b.Patch
	}
	return a.Build < b.Build
}

type Channels struct {
	Latest      map[int]kubeVersion
	StableMinor int
}

const supportedMinors = 4

type Offer struct {
	Current []string
	Older   []string
	Stable  string
}

func (ch Channels) Versions() Offer {
	minors := slices.Sorted(maps.Keys(ch.Latest))
	slices.Reverse(minors)
	o := Offer{Current: []string{}, Older: []string{}}
	if len(minors) == 0 {
		return o
	}
	for _, m := range minors {
		if ch.offeredNew(m, minors[0]) {
			o.Current = append(o.Current, ch.Latest[m].Raw)
		} else {
			o.Older = append(o.Older, ch.Latest[m].Raw)
		}
	}
	o.Stable = ch.Latest[ch.StableMinor].Raw
	return o
}

func (ch Channels) OldestOffered() (int, bool) {
	if len(ch.Latest) == 0 {
		return 0, false
	}
	minors := slices.Sorted(maps.Keys(ch.Latest))
	newest := minors[len(minors)-1]
	i := slices.IndexFunc(minors, func(m int) bool { return ch.offeredNew(m, newest) })
	return minors[i], true
}

const (
	upgradePatch = "patch"
	upgradeMinor = "minor"
)

func (ch Channels) Target(current, mode string) string {
	cur, ok := parseKubeVersion(current)
	if !ok || (mode != upgradePatch && mode != upgradeMinor) {
		return ""
	}
	if mode == upgradeMinor && cur.Minor+1 <= ch.StableMinor {
		if next, ok := ch.Latest[cur.Minor+1]; ok {
			return next.Raw
		}
	}
	if same, ok := ch.Latest[cur.Minor]; ok && cur.less(same) {
		return same.Raw
	}
	return ""
}

func (ch Channels) offeredNew(minor, newest int) bool {
	return minor > newest-supportedMinors || minor >= ch.StableMinor
}

type Releases interface {
	Channels(ctx context.Context, distribution string, os templates.NodeOS) (Channels, error)
}

type ChannelServer struct {
	HTTP      *http.Client
	URLs      map[string]string
	Proxmox   *proxmox.Client
	Pins      ReleasePins
	Store     *PinStore
	Checksums *ReleaseChecksums
}

var DefaultChannelURLs = map[string]string{
	"rke2":  "https://update.rke2.io/v1-release/channels",
	"k3s":   "https://update.k3s.io/v1-release/channels",
	"talos": KubernetesReleaseMarkers,
}

const KubernetesReleaseMarkers = "https://dl.k8s.io/release"

type channelList struct {
	Data []channel `json:"data"`
}

type channel struct {
	ID     string `json:"id"`
	Latest string `json:"latest"`
}

const maxChannelList = 4 << 20

func (s *ChannelServer) Channels(ctx context.Context, distribution string, os templates.NodeOS) (Channels, error) {
	if distribution == "kubeadm" {
		return s.templateChannels(ctx, os)
	}
	url, ok := s.URLs[distribution]
	if !ok {
		return Channels{}, fmt.Errorf("no release channels for %s", distribution)
	}
	if distribution == string(templates.Talos) {
		return s.kubernetesChannels(ctx, url)
	}
	raw, found, err := s.get(ctx, url)
	if err != nil {
		return Channels{}, err
	}
	if !found {
		return Channels{}, fmt.Errorf("%s: not found", url)
	}
	var body channelList
	if err := json.Unmarshal(raw, &body); err != nil {
		return Channels{}, fmt.Errorf("%s: %w", url, err)
	}
	ch := Channels{Latest: map[int]kubeVersion{}}
	for _, c := range body.Data {
		v, ok := parseKubeVersion(c.Latest)
		if !ok {
			continue
		}
		switch {
		case c.ID == "stable":
			ch.StableMinor = v.Minor
		case strings.HasPrefix(c.ID, "v1."):
			ch.Latest[v.Minor] = v
		}
	}
	if ch.StableMinor == 0 {
		return Channels{}, fmt.Errorf("%s names no stable channel", url)
	}
	if err := s.keepPinned(ctx, distribution, &ch); err != nil {
		return Channels{}, err
	}
	return ch, nil
}

func (s *ChannelServer) NewestPatch(ctx context.Context, base string, minor int) (string, bool, error) {
	v, found, err := s.markedRelease(ctx, base, minor)
	if err != nil {
		return "", false, fmt.Errorf("the newest Kubernetes 1.%d release: %w", minor, err)
	}
	return v.Raw, found, nil
}

func (s *ChannelServer) keepPinned(ctx context.Context, distribution string, ch *Channels) error {
	if s.Pins == nil {
		return nil
	}
	pins := s.Pins
	if s.Store != nil {
		added, err := s.Store.Added(ctx)
		if err != nil {
			return err
		}
		pins = maps.Clone(s.Pins)
		maps.Copy(pins, added)
	}
	release := map[string]*distributionRelease{string(templates.RKE2): rke2Release, string(templates.K3s): k3sRelease}[distribution]
	named := ch.Latest
	ch.Latest = map[int]kubeVersion{}
	var mu sync.Mutex
	var reads sync.WaitGroup
	for m, newest := range named {
		v, ok := pins.newest(release, m)
		if !ok {
			continue
		}
		reads.Go(func() {
			if v.less(newest) && s.readable(ctx, newest.Raw) {
				v = newest
			}
			mu.Lock()
			defer mu.Unlock()
			ch.Latest[m] = v
		})
	}
	reads.Wait()
	return nil
}

func (s *ChannelServer) readable(ctx context.Context, version string) bool {
	if s.Checksums == nil {
		return false
	}
	ctx, cancel := context.WithTimeout(ctx, releaseReadTimeout)
	defer cancel()
	if _, err := s.Checksums.Digests(ctx, version); err != nil {
		ctrl.LoggerFrom(ctx).Info("not offering a release that cannot be read", "version", version, "reason", err.Error())
		return false
	}
	return true
}

func (s *ChannelServer) get(ctx context.Context, url string) ([]byte, bool, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, http.NoBody)
	if err != nil {
		return nil, false, fmt.Errorf("reading %s: %w", url, err)
	}
	resp, err := s.HTTP.Do(req)
	if err != nil {
		return nil, false, fmt.Errorf("reading %s: %w", url, err)
	}
	defer func() { _ = resp.Body.Close() }()
	switch resp.StatusCode {
	case http.StatusOK:
	case http.StatusNotFound:
		return nil, false, nil
	default:
		return nil, false, fmt.Errorf("%s: %s", url, resp.Status)
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxChannelList))
	if err != nil {
		return nil, false, fmt.Errorf("reading %s: %w", url, err)
	}
	return body, true, nil
}

func (s *ChannelServer) kubernetesChannels(ctx context.Context, base string) (Channels, error) {
	minors, err := templates.TalosKubernetesMinors(templates.DefaultTalosVersion)
	if err != nil {
		return Channels{}, fmt.Errorf("the Kubernetes channels of Talos: %w", err)
	}
	stable, ok := parseKubeVersion(templates.TalosDefaultKubernetes)
	if !ok {
		return Channels{}, fmt.Errorf("talos's default kubernetes %q is no version", templates.TalosDefaultKubernetes)
	}
	ch := Channels{Latest: map[int]kubeVersion{}, StableMinor: stable.Minor}
	for _, m := range minors {
		v, found, err := s.markedRelease(ctx, base, m)
		if err != nil {
			return Channels{}, err
		}
		if found {
			ch.Latest[m] = v
		}
	}
	if _, ok := ch.Latest[ch.StableMinor]; !ok {
		return Channels{}, fmt.Errorf("%s names no Kubernetes 1.%d release", base, ch.StableMinor)
	}
	return ch, nil
}

func (s *ChannelServer) markedRelease(ctx context.Context, base string, minor int) (kubeVersion, bool, error) {
	url := fmt.Sprintf("%s/stable-1.%d.txt", base, minor)
	raw, found, err := s.get(ctx, url)
	if err != nil || !found {
		return kubeVersion{}, false, err
	}
	v, ok := parseKubeVersion(strings.TrimSpace(string(raw)))
	if !ok || v.Minor != minor || v.Build != 0 {
		return kubeVersion{}, false, fmt.Errorf("%s names no Kubernetes 1.%d release: %q", url, minor, raw)
	}
	return v, true, nil
}

func (s *ChannelServer) templateChannels(ctx context.Context, os templates.NodeOS) (Channels, error) {
	seen, err := listPoolTemplates(ctx, s.Proxmox)
	if err != nil {
		return Channels{}, err
	}
	ch := Channels{Latest: map[int]kubeVersion{}}
	for _, v := range seen.kubeadm[os] {
		if old, seen := ch.Latest[v.Minor]; !seen || old.less(v) {
			ch.Latest[v.Minor] = v
		}
		ch.StableMinor = max(ch.StableMinor, v.Minor)
	}
	return ch, nil
}

type poolTemplates struct {
	kubeadm  map[templates.NodeOS][]kubeVersion
	nodeOSes map[templates.Distribution][]templates.NodeOS
	builds   NodeImageBuilds
	older    NodeImageBuilds
	facts    map[string]map[time.Time]templates.BuildFacts
	talos    []string
	down     []DownTemplate
}

func talosVersionOf(tags []string) (string, bool) {
	for _, tag := range tags {
		v, ok := strings.CutPrefix(tag, "talos-")
		if !ok {
			continue
		}
		if line, err := TalosLine(v); err == nil && slices.Equal(line, templates.NormaliseTags(tags)) {
			return v, true
		}
	}
	return "", false
}

func kubeadmVersionOf(tags []string) (kubeVersion, bool) {
	req, ok := templates.RequestOf(tags)
	if !ok || req.Distribution != templates.Kubeadm {
		return kubeVersion{}, false
	}
	return parseKubeVersion(req.KubernetesVersion)
}

func listPoolTemplates(ctx context.Context, c *proxmox.Client) (poolTemplates, error) {
	inv, err := (&templates.Builder{Client: c}).Inventory(ctx)
	if err != nil {
		return poolTemplates{}, fmt.Errorf("listing the Proxmox VE templates: %w", err)
	}
	seen := poolTemplates{
		builds: NodeImageBuilds{}, older: NodeImageBuilds{},
		facts:   map[string]map[time.Time]templates.BuildFacts{},
		kubeadm: map[templates.NodeOS][]kubeVersion{}, nodeOSes: make(map[templates.Distribution][]templates.NodeOS),
	}
	for _, r := range inv.Templates {
		var facts *templates.BuildFacts
		if f, ok := inv.Facts[r.VMID]; ok {
			facts = &f
		}
		seen.add(templates.ParseTags(r.Tags), facts)
	}
	for _, r := range inv.Down {
		seen.addDown(r)
	}
	seen.sort()
	return seen, nil
}

func (p *poolTemplates) add(tags []string, facts *templates.BuildFacts) {
	if v, ok := talosVersionOf(tags); ok && !slices.Contains(p.talos, v) {
		p.talos = append(p.talos, v)
	}
	at, built := templates.BuildOf(tags)
	os, known := templates.NodeOSOf(tags)
	if _, _, err := templates.ReleaseOf(os); !built || !known || err != nil {
		return
	}
	line := templates.LineKey(tags)
	p.builds[line] = append(p.builds[line], at)
	if facts != nil {
		if p.facts[line] == nil {
			p.facts[line] = map[time.Time]templates.BuildFacts{}
		}
		p.facts[line][at.UTC()] = *facts
	}
	if req, _ := templates.RequestOf(tags); (req.Distribution == templates.RKE2 || req.Distribution == templates.K3s) && !slices.Contains(p.nodeOSes[req.Distribution], os) {
		p.nodeOSes[req.Distribution] = append(p.nodeOSes[req.Distribution], os)
	}
	if v, ok := kubeadmVersionOf(tags); ok && !slices.Contains(p.kubeadm[os], v) {
		p.kubeadm[os] = append(p.kubeadm[os], v)
	}
}

func (p *poolTemplates) addDown(r *proxmox.ClusterResource) {
	tags := templates.NormaliseTags(templates.ParseTags(r.Tags))
	vmid, _ := templates.VMID(r)
	p.down = append(p.down, DownTemplate{Name: r.Name, VMID: vmid, Node: r.Node, Tags: tags})
	at, built := templates.BuildOf(tags)
	os, known := templates.NodeOSOf(tags)
	if _, _, err := templates.ReleaseOf(os); !built || !known || err != nil {
		return
	}
	line := templates.LineKey(tags)
	p.builds[line] = append(p.builds[line], at)
}

func (p *poolTemplates) sort() {
	for os := range p.kubeadm {
		slices.SortFunc(p.kubeadm[os], func(a, b kubeVersion) int {
			switch {
			case b.less(a):
				return -1
			case a.less(b):
				return 1
			}
			return 0
		})
	}
	for d := range p.nodeOSes {
		slices.SortFunc(p.nodeOSes[d], func(a, b templates.NodeOS) int { return strings.Compare(a.String(), b.String()) })
	}
	slices.SortFunc(p.talos, newerFirst)
	for line, builds := range p.builds {
		slices.SortFunc(builds, time.Time.Compare)
		recorded := make([]*templates.BuildFacts, len(builds))
		for i, at := range builds {
			if f, ok := p.facts[line][at.UTC()]; ok {
				recorded[i] = &f
			}
		}
		older := templates.OlderBuilds(recorded)
		accepted := builds[:0:0]
		for i, at := range builds {
			if older[i] {
				p.older[line] = append(p.older[line], at)
			} else {
				accepted = append(accepted, at)
			}
		}
		p.builds[line] = accepted
	}
}

func newerFirst(a, b string) int {
	va, _ := parseKubeVersion(a)
	vb, _ := parseKubeVersion(b)
	switch {
	case vb.less(va):
		return -1
	case va.less(vb):
		return 1
	}
	return 0
}

const autoUpgraded = "kubehenge.dev/auto-upgraded"

type Upgrader struct {
	Client            client.Client
	Reader            client.Reader
	ClassNamespace    string
	Releases          Releases
	RancherKubernetes KubernetesMinors
	Soak              time.Duration
	TalosImages       TalosImages
	Checker           UpgradeChecker
	Events            events.EventRecorder
	Interval          time.Duration
	Now               func() time.Time
	Informers         cache.Informers

	supportAt time.Time
}

func (*Upgrader) NeedLeaderElection() bool { return true }

func (u *Upgrader) Start(ctx context.Context) error {
	wake := make(chan struct{}, 1)
	if u.Informers != nil {
		if err := u.watch(ctx, wake); err != nil {
			return err
		}
	}
	t := time.NewTicker(u.Interval)
	defer t.Stop()
	for {
		u.RunOnce(ctx)
		select {
		case <-ctx.Done():
			return nil
		case <-t.C:
		case <-wake:
		}
	}
}

func (u *Upgrader) RunOnce(ctx context.Context) {
	log := ctrl.LoggerFrom(ctx).WithName("upgrader")
	var list clusterv1.ClusterList
	if err := u.Client.List(ctx, &list); err != nil {
		log.Error(err, "listing clusters")
		return
	}
	channels := map[string]Channels{}
	compare := u.supportDue()
	for i := range list.Items {
		c := &list.Items[i]
		if compare {
			u.markSupport(ctx, c, channels)
		}
		if LocationAway(c) != "" {
			continue
		}
		to, err := u.next(ctx, c, channels)
		if err != nil {
			log.Error(err, "automatic upgrade", "cluster", client.ObjectKeyFromObject(c))
			continue
		}
		if to == "" {
			if err = u.refresh(ctx, c); err != nil {
				log.Error(err, "node image refresh", "cluster", client.ObjectKeyFromObject(c))
			}
			continue
		}
		from := c.Spec.Topology.Version
		started, err := u.patchUnmoved(ctx, c, func(c *clusterv1.Cluster) {
			c.Annotations[autoUpgraded] = fmt.Sprintf("%s to %s at %s", from, to, u.Now().UTC().Format(time.RFC3339))
			c.Spec.Topology.Version = to
		})
		if err != nil {
			log.Error(err, "starting an automatic upgrade", "cluster", client.ObjectKeyFromObject(c))
			continue
		}
		if !started {
			continue
		}
		log.Info("automatic upgrade started", "cluster", client.ObjectKeyFromObject(c), "from", from, "to", to)
		u.clearSkipped(ctx, c)
	}
	if compare {
		// After the loop, since a condition written first would make the upgrade's patch conflict.
		for i := range list.Items {
			u.recordChecks(ctx, &list.Items[i], channels)
		}
		u.supportAt = u.Now()
	}
}

func (u *Upgrader) patchUnmoved(ctx context.Context, c *clusterv1.Cluster, change func(*clusterv1.Cluster)) (bool, error) {
	read, moved := c, false
	err := retry.RetryOnConflict(retry.DefaultRetry, func() error {
		if read == nil {
			read = &clusterv1.Cluster{}
			if err := client.IgnoreNotFound(liveOr(u.Reader, u.Client).Get(ctx, client.ObjectKeyFromObject(c), read)); err != nil {
				return fmt.Errorf("reading the cluster: %w", err)
			}
			moved = read.UID != c.UID || read.Generation != c.Generation || !read.DeletionTimestamp.IsZero() || !settled(read) ||
				read.Annotations[NodeImageRolloutAnnotation] != c.Annotations[NodeImageRolloutAnnotation]
			if moved {
				return nil
			}
		}
		patched := read.DeepCopy()
		if patched.Annotations == nil {
			patched.Annotations = map[string]string{}
		}
		change(patched)
		if err := u.Client.Patch(ctx, patched, client.MergeFromWithOptions(read, client.MergeFromWithOptimisticLock{})); err != nil {
			read = nil
			return fmt.Errorf("patching the cluster: %w", err)
		}
		patched.DeepCopyInto(c)
		return nil
	})
	if err != nil {
		return false, fmt.Errorf("changing the cluster: %w", err)
	}
	return !moved, nil
}

func (u *Upgrader) watch(ctx context.Context, wake chan<- struct{}) error {
	nudge := func() {
		select {
		case wake <- struct{}{}:
		default:
		}
	}
	for _, w := range []struct {
		obj     client.Object
		changed func(before, after client.Object) bool
	}{
		{&clusterv1.Cluster{}, func(before, after client.Object) bool {
			b, ok := before.(*clusterv1.Cluster)
			a, ok2 := after.(*clusterv1.Cluster)
			return ok && ok2 && upgradeInputChanged(b, a)
		}},
		{&clusterv1.ClusterClass{}, func(before, after client.Object) bool {
			return before.GetAnnotations()[NodeImageBuildsAnnotation] != after.GetAnnotations()[NodeImageBuildsAnnotation]
		}},
	} {
		informer, err := u.Informers.GetInformer(ctx, w.obj)
		if err != nil {
			return fmt.Errorf("watching %T: %w", w.obj, err)
		}
		changed := w.changed
		_, err = informer.AddEventHandler(toolscache.ResourceEventHandlerFuncs{
			UpdateFunc: func(oldObj, newObj any) {
				before, ok := oldObj.(client.Object)
				after, ok2 := newObj.(client.Object)
				if ok && ok2 && changed(before, after) {
					nudge()
				}
			},
		})
		if err != nil {
			return fmt.Errorf("watching %T: %w", w.obj, err)
		}
	}
	return nil
}

func upgradeInputChanged(before, after *clusterv1.Cluster) bool {
	return !settled(before) && settled(after) ||
		before.Annotations[NodeImageRolloutAnnotation] != after.Annotations[NodeImageRolloutAnnotation] ||
		!bytes.Equal(variableValue(before, "upgrades"), variableValue(after, "upgrades"))
}

func variableValue(c *clusterv1.Cluster, name string) []byte {
	for _, v := range c.Spec.Topology.Variables {
		if v.Name == name {
			return v.Value.Raw
		}
	}
	return nil
}

func (u *Upgrader) next(ctx context.Context, c *clusterv1.Cluster, channels map[string]Channels) (string, error) {
	if !ownedAndLive(c, u.ClassNamespace) {
		return "", nil
	}
	policy, set, err := optionalVariable[UpgradePolicy](c, "upgrades")
	if err != nil || !set || (policy.Mode != upgradePatch && policy.Mode != upgradeMinor) {
		u.clearSkipped(ctx, c)
		return "", err
	}
	if paused(c) {
		return "", u.markPaused(ctx, c, channels, policy.Mode)
	}
	if !settled(c) {
		return "", nil
	}
	open, err := policy.Window.Open(u.Now())
	if err != nil || !open {
		return "", err
	}
	ch, err := u.channelsOf(ctx, c, channels)
	if err != nil {
		return "", err
	}
	to := ch.Target(c.Spec.Topology.Version, policy.Mode)
	if to == "" {
		u.clearSkipped(ctx, c)
		return "", nil
	}
	return u.unheld(ctx, c, ch, to)
}

func (u *Upgrader) unheld(ctx context.Context, c *clusterv1.Cluster, ch Channels, to string) (string, error) {
	targets := []string{to}
	if patch := ch.Target(c.Spec.Topology.Version, upgradePatch); patch != "" && patch != to {
		targets = append(targets, patch)
	}
	var reason, message string
	for i, target := range targets {
		r, m, err := u.heldBy(ctx, c, target)
		if err != nil {
			return "", err
		}
		if r != "" {
			if i == 0 {
				reason, message = r, m
			}
			continue
		}
		if !u.vetUpgrade(ctx, c, target) {
			return "", nil
		}
		return target, nil
	}
	u.markSkipped(ctx, c, to, reason, fmt.Sprintf("An automatic upgrade to %s is held back. %s", to, message))
	return "", nil
}

func (u *Upgrader) channelsOf(ctx context.Context, c *clusterv1.Cluster, channels map[string]Channels) (Channels, error) {
	dist := strings.TrimPrefix(c.Spec.Topology.ClassRef.Name, ClassPrefix)
	var os templates.NodeOS
	where := dist
	if !isTalos(c) {
		var err error
		if os, err = ClusterNodeOS(c); err != nil {
			return Channels{}, err
		}
		where = dist + " on " + os.String()
	}
	if ch, ok := channels[where]; ok {
		return ch, nil
	}
	ch, err := u.Releases.Channels(ctx, dist, os)
	if err != nil {
		return Channels{}, fmt.Errorf("reading the releases of %s: %w", where, err)
	}
	channels[where] = ch
	return ch, nil
}

func (u *Upgrader) refresh(ctx context.Context, c *clusterv1.Cluster) error {
	if !ownedAndLive(c, u.ClassNamespace) {
		return nil
	}
	if isTalos(c) {
		return u.talosPatch(ctx, c)
	}
	if !RefreshesNodes(c) {
		return nil
	}
	policy, _, err := optionalVariable[UpgradePolicy](c, "upgrades")
	if err != nil {
		return err
	}
	now := u.Now().UTC().Truncate(time.Second)
	rollout := c.Annotations[NodeImageRolloutAnnotation]
	var w waiting
	switch {
	case rollout != "":
		w, err = u.rolloutBuild(ctx, c, rollout, now)
	case policy.RefreshesNodeImages():
		w, err = u.waitingBuild(ctx, c, now)
	}
	if err != nil {
		return err
	}
	if err = u.markNodeImageHeld(ctx, c, w.blocked); err != nil {
		return err
	}
	from, to := w.from, w.to
	if to.IsZero() {
		if err = u.forgetRollout(ctx, c); err != nil {
			return err
		}
		return u.hold(ctx, c, "")
	}
	open, err := policy.Window.Open(now)
	if err != nil {
		return err
	}
	if !open && rollout == "" {
		opens, nextErr := policy.Window.Next(now)
		if nextErr != nil {
			return nextErr
		}
		return u.hold(ctx, c, fmt.Sprintf("%s at %s", templates.BuildTag(to), opens.UTC().Format(time.RFC3339)))
	}
	if !settled(c) {
		return nil
	}
	started, err := u.patchUnmoved(ctx, c, func(c *clusterv1.Cluster) {
		c.Annotations[NodeImageAnnotation] = w.at.Format(time.RFC3339)
		c.Annotations[NodeImageRefreshedAnnotation] = fmt.Sprintf("%s to %s at %s", templates.BuildTag(from), templates.BuildTag(to), now.Format(time.RFC3339))
		delete(c.Annotations, NodeImageHeldAnnotation)
		delete(c.Annotations, NodeImageRolloutAnnotation)
	})
	if err != nil {
		return fmt.Errorf("moving the node image time: %w", err)
	}
	if !started {
		return nil
	}
	ctrl.LoggerFrom(ctx).WithName("upgrader").Info("node image refresh started", "cluster", client.ObjectKeyFromObject(c), "from", templates.BuildTag(from), "to", templates.BuildTag(to))
	return nil
}

func (u *Upgrader) talosPatch(ctx context.Context, c *clusterv1.Cluster) error {
	policy, _, err := optionalVariable[UpgradePolicy](c, "upgrades")
	if err != nil || !policy.RefreshesNodeImages() || u.TalosImages == nil {
		return err
	}
	_, upgrading := c.Annotations[TalosUpgradingAnnotation]
	_, failed := c.Annotations[TalosUpgradeFailedAnnotation]
	if upgrading || failed || !settled(c) {
		return nil
	}
	open, err := policy.Window.Open(u.Now())
	if err != nil || !open {
		return err
	}
	current, err := TalosVersion(c)
	if err != nil {
		return err
	}
	releases, err := u.TalosImages.TalosReleases(ctx)
	if err != nil {
		return fmt.Errorf("patching Talos of %s/%s: %w", c.Namespace, c.Name, err)
	}
	to := newestTalosPatch(current, releases)
	if to == current {
		return nil
	}
	if err = templates.TalosRunsKubernetes(to, c.Spec.Topology.Version); err != nil {
		return nil //nolint:nilerr // not a failure of the upgrader
	}
	value, err := json.Marshal(to)
	if err != nil {
		return fmt.Errorf("the Talos release: %w", err)
	}
	started, err := u.patchUnmoved(ctx, c, func(c *clusterv1.Cluster) {
		for i := range c.Spec.Topology.Variables {
			if c.Spec.Topology.Variables[i].Name == TalosVersionVariable {
				c.Spec.Topology.Variables[i].Value.Raw = value
			}
		}
		c.Annotations[autoUpgraded] = fmt.Sprintf("Talos %s to %s at %s", current, to, u.Now().UTC().Format(time.RFC3339))
	})
	if err != nil {
		return fmt.Errorf("starting an automatic Talos upgrade: %w", err)
	}
	if !started {
		return nil
	}
	ctrl.LoggerFrom(ctx).WithName("upgrader").Info("automatic Talos upgrade started", "cluster", client.ObjectKeyFromObject(c), "from", current, "to", to)
	return nil
}

func newestTalosPatch(current string, releases []string) string {
	minor, err := templates.TalosMinor(current)
	if err != nil {
		return current
	}
	newest := current
	for _, r := range releases {
		if m, err := templates.TalosMinor(r); err == nil && m == minor && newerFirst(r, newest) < 0 {
			newest = r
		}
	}
	return newest
}

type waiting struct {
	from, to time.Time
	at       time.Time
	blocked  DownTemplate
}

func (u *Upgrader) waitingBuild(ctx context.Context, c *clusterv1.Cluster, now time.Time) (waiting, error) {
	builds, down, err := classBuildsAndDown(ctx, u.Client, c)
	if errors.Is(err, errNoBuildsRecorded) {
		return waiting{}, nil
	}
	if err != nil {
		return waiting{}, err
	}
	t, err := NodeImageTime(c)
	if err != nil {
		return waiting{}, err
	}
	lines, err := ClusterLines(c)
	if err != nil {
		return waiting{}, err
	}
	var held waiting
	for _, line := range lines {
		move, moves := nextBuild(builds, down, line, t, now, u.Soak)
		switch {
		case moves:
			move.at = refreshTime(builds, line, move.to, now, u.Soak)
			return move, nil
		case move.blocked.Node != "" && held.blocked.Node == "":
			held.blocked = move.blocked
		}
	}
	return held, nil
}

func (u *Upgrader) rolloutBuild(ctx context.Context, c *clusterv1.Cluster, tag string, now time.Time) (waiting, error) {
	builds, down, err := classBuildsAndDown(ctx, u.Client, c)
	if errors.Is(err, errNoBuildsRecorded) {
		return waiting{}, nil
	}
	if err != nil {
		return waiting{}, err
	}
	return rolloutMove(builds.without(down), c, tag, now, u.Soak)
}

func (u *Upgrader) forgetRollout(ctx context.Context, c *clusterv1.Cluster) error {
	if _, asked := c.Annotations[NodeImageRolloutAnnotation]; !asked {
		return nil
	}
	patch, err := json.Marshal(map[string]any{"metadata": map[string]any{annotationsKey: map[string]any{NodeImageRolloutAnnotation: nil}}})
	if err != nil {
		return fmt.Errorf("forgetting the rollout request: %w", err)
	}
	if err := u.Client.Patch(ctx, c, client.RawPatch(types.MergePatchType, patch)); err != nil {
		return fmt.Errorf("forgetting the rollout request: %w", err)
	}
	return nil
}

func (u *Upgrader) hold(ctx context.Context, c *clusterv1.Cluster, held string) error {
	if c.Annotations[NodeImageHeldAnnotation] == held {
		return nil
	}
	value := any(nil)
	if held != "" {
		value = held
	}
	patch, err := json.Marshal(map[string]any{"metadata": map[string]any{annotationsKey: map[string]any{NodeImageHeldAnnotation: value}}})
	if err != nil {
		return fmt.Errorf("recording the node image hold: %w", err)
	}
	target := &clusterv1.Cluster{}
	target.Namespace, target.Name = c.Namespace, c.Name
	if err := u.Client.Patch(ctx, target, client.RawPatch(types.MergePatchType, patch)); err != nil {
		return fmt.Errorf("recording the node image hold: %w", err)
	}
	return nil
}

var errNoBuildsRecorded = errors.New("no template builds recorded yet")

func ClassBuilds(ctx context.Context, r client.Reader, c *clusterv1.Cluster) (NodeImageBuilds, error) {
	builds, _, err := classBuildsAndDown(ctx, r, c)
	return builds, err
}

func classBuildsAndDown(ctx context.Context, r client.Reader, c *clusterv1.Cluster) (NodeImageBuilds, []DownTemplate, error) {
	ref := c.Spec.Topology.ClassRef
	ns := cmp.Or(ref.Namespace, c.Namespace)
	class := &clusterv1.ClusterClass{}
	if err := r.Get(ctx, client.ObjectKey{Namespace: ns, Name: ref.Name}, class); err != nil {
		return nil, nil, fmt.Errorf("reading ClusterClass %s/%s: %w", ns, ref.Name, err)
	}
	class, err := classAt(ctx, r, class, c)
	if err != nil {
		return nil, nil, err
	}
	builds, err := recordedBuilds(class)
	if err != nil {
		return nil, nil, err
	}
	down, err := ClassTemplatesDown(class)
	return builds, down, err
}

func recordedBuilds(class *clusterv1.ClusterClass) (NodeImageBuilds, error) {
	recorded, ok := class.Annotations[NodeImageBuildsAnnotation]
	if !ok {
		return nil, fmt.Errorf("ClusterClass %s/%s: %w", class.Namespace, class.Name, errNoBuildsRecorded)
	}
	return ParseNodeImageBuilds(recorded)
}

func OlderBuilds(ctx context.Context, r client.Reader, namespace string) (NodeImageBuilds, error) {
	return ClusterOlderBuilds(ctx, r, namespace, &clusterv1.Cluster{})
}

// ClusterOlderBuilds reads the older builds of the cluster's own Proxmox VE.
func ClusterOlderBuilds(ctx context.Context, r client.Reader, namespace string, c *clusterv1.Cluster) (NodeImageBuilds, error) {
	class := &clusterv1.ClusterClass{}
	name := ClassPrefix + string(templates.RKE2)
	if err := client.IgnoreNotFound(r.Get(ctx, client.ObjectKey{Namespace: namespace, Name: name}, class)); err != nil {
		return nil, fmt.Errorf("reading ClusterClass %s/%s: %w", namespace, name, err)
	}
	class, err := classAt(ctx, r, class, c)
	if err != nil {
		return nil, err
	}
	recorded, ok := class.Annotations[NodeImageOlderAnnotation]
	if !ok {
		return NodeImageBuilds{}, nil
	}
	return ParseNodeImageBuilds(recorded)
}

func paused(c *clusterv1.Cluster) bool {
	_, annotated := c.Annotations[clusterv1.PausedAnnotation]
	return ptr.Deref(c.Spec.Paused, false) || annotated
}

func (u *Upgrader) markPaused(ctx context.Context, c *clusterv1.Cluster, channels map[string]Channels, mode string) error {
	ch, err := u.channelsOf(ctx, c, channels)
	if err != nil {
		return err
	}
	if to := ch.Target(c.Spec.Topology.Version, mode); to != "" {
		u.markSkipped(ctx, c, to, AutoUpgradeSkippedPaused,
			skippedPrefix+to+" waits. The cluster is paused. Resume it to upgrade.")
	}
	return nil
}

func settled(c *clusterv1.Cluster) bool {
	if RestoreInProgress(c) || paused(c) ||
		!meta.IsStatusConditionTrue(c.Status.Conditions, clusterv1.AvailableCondition) ||
		!meta.IsStatusConditionTrue(c.Status.Conditions, clusterv1.ClusterTopologyReconciledCondition) ||
		meta.IsStatusConditionFalse(c.Status.Conditions, clusterv1.ClusterControlPlaneMachinesUpToDateCondition) ||
		c.Status.ObservedGeneration != c.Generation {
		return false
	}
	cp, w := c.Status.ControlPlane, c.Status.Workers
	if cp == nil || cp.DesiredReplicas == nil || cp.UpToDateReplicas == nil || *cp.UpToDateReplicas != *cp.DesiredReplicas {
		return false
	}
	if w != nil && w.DesiredReplicas != nil && (w.UpToDateReplicas == nil || *w.UpToDateReplicas != *w.DesiredReplicas) {
		return false
	}
	return len(cp.Versions) <= 1 && (w == nil || len(w.Versions) <= 1)
}
