package templates

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"maps"
	"math"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/luthermonson/go-proxmox"

	"github.com/kubehenge/kubehenge/pkg/pve"
)

type Builder struct {
	Client              *proxmox.Client
	Sources             *Sources
	Node                string
	Candidates          []string
	SiteCache           *SiteCache
	ImportStorage       string
	Storage             string
	ISOStorage          string
	Pool                string
	FirstVMID, LastVMID int
	Log                 func(format string, args ...any)
	KeepOnFailure       bool
	Hardware            HardwareChoice
	// cloud-config is then the same as it is without this field.
	Proxy *GuestProxy

	selectableSettle time.Duration
	selectablePoll   time.Duration
	buildMedium      func(ctx context.Context, plan *MediumPlan, iso string) error
	execRetry        time.Duration
	isoChosen        string
}

var ErrNoTemplate = errors.New("no template carries these tags")

const DefaultCPUType = "x86-64-v2-AES"

const (
	templateCores    = 1
	templateMemoryMB = 512
	bakeCores        = 2
	bakeMemoryMB     = 2048
	bakeDevice       = "ide2"
)

const (
	configTimeout     = 2 * time.Minute
	shortTaskTimeout  = 5 * time.Minute
	longTaskTimeout   = 10 * time.Minute
	transferTimeout   = 30 * time.Minute
	bakeTimeout       = 45 * time.Minute
	selectableTimeout = 2 * time.Minute
	pollGrace         = 5 * time.Minute
)

const selectableSettle = 5 * time.Second

const defaultExecRetry = 5 * time.Second

func (b *Builder) Find(ctx context.Context, t *Template) (*proxmox.ClusterResource, error) {
	resources, err := b.vms(ctx)
	if err != nil {
		return nil, err
	}
	var found []*proxmox.ClusterResource
	for _, r := range resources {
		if !b.carries(r, t) {
			continue
		}
		c, err := b.config(ctx, r)
		// A candidate on a down node is not skipped: a second template with the same tags breaks Cluster API's choice.
		if err != nil {
			return nil, err
		}
		if bool(c.Template) {
			found = append(found, confirmed(r, c))
		}
	}
	switch len(found) {
	case 0:
		return nil, ErrNoTemplate
	case 1:
		return found[0], nil
	default:
		return nil, fmt.Errorf("%d templates carry the tags %s; Cluster API needs exactly one", len(found), strings.Join(t.Tags, ";"))
	}
}

func (b *Builder) List(ctx context.Context) ([]*proxmox.ClusterResource, error) {
	inv, err := b.Inventory(ctx)
	return inv.Templates, err
}

func (b *Builder) Facts(ctx context.Context) (map[uint64]BuildFacts, error) {
	inv, err := b.Inventory(ctx)
	return inv.Facts, err
}

type Inventory struct {
	Templates []*proxmox.ClusterResource
	Down      []*proxmox.ClusterResource
	Sites     []Site
	Facts     map[uint64]BuildFacts
	Hardware  map[uint64]Hardware
}

type Site struct {
	Storages []string
	CPU      string
}

type NodeDownError struct {
	VMID int
	Name string
	Node string
}

func (e *NodeDownError) Error() string {
	return fmt.Sprintf("%s is on node %s, which is down", e.What(), e.Node)
}

func (e *NodeDownError) What() string {
	if e.Name != "" {
		return e.Name
	}
	return fmt.Sprintf("VM %d", e.VMID)
}

func (b *Builder) Inventory(ctx context.Context) (Inventory, error) {
	resources, err := b.vms(ctx)
	if err != nil {
		return Inventory{}, err
	}
	l, err := b.readTemplates(ctx, resources)
	if err != nil {
		return Inventory{}, err
	}
	unreachable := b.unreachableNodes(ctx, l.cached)
	for _, t := range l.cached {
		if unreachable[t.resource.Node] {
			l.down = append(l.down, t.resource)
			continue
		}
		out := *t.resource
		out.Name, out.Template = t.name, 1
		l.found = append(l.found, placedTemplate{&out, t.site, t.facts, t.hardware})
	}
	return inventoryFrom(l.found, l.down), nil
}

func inventoryFrom(found []placedTemplate, down []*proxmox.ClusterResource) Inventory {
	slices.SortFunc(found, func(x, y placedTemplate) int { return strings.Compare(x.resource.Name, y.resource.Name) })
	inv := Inventory{Down: down, Facts: map[uint64]BuildFacts{}, Hardware: map[uint64]Hardware{}}
	for _, p := range found {
		inv.Templates = append(inv.Templates, p.resource)
		inv.Sites = append(inv.Sites, p.site)
		if p.facts != nil {
			inv.Facts[p.resource.VMID] = *p.facts
		}
		if p.hardware != nil {
			inv.Hardware[p.resource.VMID] = *p.hardware
		}
	}
	return inv
}

type placedTemplate struct {
	resource *proxmox.ClusterResource
	site     Site
	facts    *BuildFacts
	hardware *Hardware
}

type cachedTemplate struct {
	cachedSite

	resource *proxmox.ClusterResource
}

type listing struct {
	found  []placedTemplate
	down   []*proxmox.ClusterResource
	cached []cachedTemplate
}

func siteOf(c *proxmox.VirtualMachineConfig) Site {
	site := Site{CPU: c.CPU}
	disks := slices.Collect(maps.Values(c.MergeDisks()))
	for _, disk := range append(disks, c.EFIDisk0, c.TPMState0) {
		if s := diskStorage(disk); s != "" && !slices.Contains(site.Storages, s) {
			site.Storages = append(site.Storages, s)
		}
	}
	slices.Sort(site.Storages)
	return site
}

func diskStorage(disk string) string {
	volume, _, _ := strings.Cut(disk, ",")
	storage, _, ok := strings.Cut(volume, ":")
	if !ok {
		return ""
	}
	return storage
}

func (b *Builder) Delete(ctx context.Context, t *Template) (int, error) {
	existing, err := b.Find(ctx, t)
	if errors.Is(err, ErrNoTemplate) {
		return 0, nil
	}
	if err != nil {
		return 0, err
	}
	if err = b.DeleteBuild(ctx, existing); err != nil {
		return 0, err
	}
	return VMID(existing)
}

func VMID(r *proxmox.ClusterResource) (int, error) {
	const largest = 999999999
	if r.VMID > largest {
		return 0, fmt.Errorf("VM ID %d is outside Proxmox VE's range", r.VMID)
	}
	return int(r.VMID), nil
}

func (b *Builder) Create(ctx context.Context, t *Template) (_ int, err error) {
	existing, err := b.Find(ctx, t)
	switch {
	case err == nil:
		b.logf("template %s already exists as VM %d", strings.Join(t.Tags, ";"), existing.VMID)
		return VMID(existing)
	case !errors.Is(err, ErrNoTemplate):
		return 0, err
	}
	if err = EnsurePool(ctx, b.Client, b.Pool); err != nil {
		return 0, err
	}
	if err = b.pickNode(ctx, t); err != nil {
		return 0, err
	}
	hw, recipe, err := b.prepare(ctx, t)
	if err != nil {
		return 0, err
	}
	if err = b.checkBuild(ctx, t, recipe); err != nil {
		return 0, err
	}
	done, err := b.makeMedium(ctx, recipe)
	if err != nil {
		return 0, err
	}
	defer done()
	image, err := b.Sources.Resolve(withLog(ctx, b.logf), t.Image)
	if err != nil {
		return 0, err
	}
	node, err := b.Client.Node(ctx, b.Node)
	if err != nil {
		return 0, fmt.Errorf("reading node %s: %w", b.Node, err)
	}
	volume, forget, err := b.importImage(ctx, node, image)
	if err != nil {
		return 0, err
	}
	defer forget()

	cluster, err := b.Client.Cluster(ctx)
	if err != nil {
		return 0, fmt.Errorf("reading the Proxmox VE cluster: %w", err)
	}
	vmid, err := b.createFresh(ctx, cluster, node, t, volume, hw, image.URL, recipe)
	if err != nil {
		if vmid != 0 && !b.KeepOnFailure {
			b.discardCut(context.WithoutCancel(ctx), node, vmid, t.Name)
		}
		return 0, err
	}
	vm, err := node.VirtualMachine(ctx, vmid)
	if err != nil {
		return 0, fmt.Errorf("reading VM %d: %w", vmid, err)
	}
	defer func() {
		if err != nil && !b.KeepOnFailure {
			b.discard(context.WithoutCancel(ctx), node, vm)
		}
	}()
	err = b.finish(ctx, node, vm, vmid, t, hw, recipe)
	if err != nil {
		return 0, err
	}
	b.logf("template %s is VM %d (%s)", strings.Join(t.Tags, ";"), vmid, hw.Describe())
	return vmid, nil
}

func EnsurePool(ctx context.Context, c *proxmox.Client, pool string) error {
	if pool == "" {
		return nil
	}
	pools, err := c.Pools(ctx)
	if err != nil {
		return fmt.Errorf("listing the pools to find pool %s: %w", pool, err)
	}
	if slices.ContainsFunc(pools, func(p *proxmox.Pool) bool { return p.PoolID == pool }) {
		return nil
	}
	if err = c.NewPool(ctx, pool, "Kubehenge templates"); err != nil {
		return fmt.Errorf("pool %s is missing and creating it takes Pool.Allocate on /: %w", pool, err)
	}
	return nil
}

type Built struct {
	Resource *proxmox.ClusterResource
	At       time.Time
}

func (b *Builder) Builds(ctx context.Context, line *Template) ([]Built, error) {
	inv, err := b.Inventory(ctx)
	if err != nil {
		return nil, err
	}
	for _, r := range inv.Down {
		if slices.Equal(LineOf(ParseTags(r.Tags)), line.Tags) {
			id, idErr := VMID(r)
			if idErr != nil {
				return nil, idErr
			}
			return nil, &NodeDownError{VMID: id, Name: r.Name, Node: r.Node}
		}
	}
	var out []Built
	for _, r := range inv.Templates {
		tags := ParseTags(r.Tags)
		at, built := BuildOf(tags)
		if built && slices.Equal(LineOf(tags), line.Tags) {
			out = append(out, Built{Resource: r, At: at})
		}
	}
	slices.SortFunc(out, func(x, y Built) int { return y.At.Compare(x.At) })
	return out, nil
}

func (b *Builder) Ensure(ctx context.Context, line *Template, now time.Time) (int, error) {
	if !line.Refreshed() {
		return b.Create(ctx, line)
	}
	builds, err := b.Builds(ctx, line)
	if err != nil {
		return 0, err
	}
	if len(builds) > 0 {
		b.logf("template %s is the newest build of %s, VM %d", builds[0].Resource.Name, line.LineName, builds[0].Resource.VMID)
		return VMID(builds[0].Resource)
	}
	build, err := line.Build(now)
	if err != nil {
		return 0, err
	}
	return b.Create(ctx, &build)
}

func (b *Builder) RemoveLeftovers(ctx context.Context, line *Template, olderThan time.Duration, now time.Time) ([]int, error) {
	sweepMedia(olderThan, now)
	resources, err := b.vms(ctx)
	if err != nil {
		return nil, err
	}
	var removed []int
	for _, r := range resources {
		if !b.inPool(r) || !b.mayBeBuild(r) {
			continue
		}
		c, err := b.config(ctx, r)
		if _, down := errors.AsType[*NodeDownError](err); down {
			b.logf("VM %d on node %s is down; leaving it alone", r.VMID, r.Node)
			continue
		}
		if err != nil {
			return removed, err
		}
		made, known := createdAt(c.Meta)
		if !building(c, line) || !known || now.Sub(made) < olderThan {
			continue
		}
		if !b.oldOnItsNode(ctx, r, made, olderThan) {
			continue
		}
		id, err := VMID(r)
		if err != nil {
			return removed, err
		}
		node, err := b.Client.Node(ctx, r.Node)
		if err != nil {
			return removed, fmt.Errorf("reading node %s: %w", r.Node, err)
		}
		vm, err := node.VirtualMachine(ctx, id)
		if err != nil {
			return removed, fmt.Errorf("reading VM %d: %w", id, err)
		}
		b.logf("VM %d (%s) was left by a build that did not finish", id, c.Name)
		b.discard(ctx, node, vm)
		removed = append(removed, id)
	}
	return removed, nil
}

func (b *Builder) DeleteBuild(ctx context.Context, r *proxmox.ClusterResource) error {
	id, err := VMID(r)
	if err != nil {
		return err
	}
	vm, err := b.vm(ctx, r.Node, id)
	if err != nil {
		return err
	}
	if vm.Name != r.Name || !bool(vm.Template) {
		return fmt.Errorf("VM %d is no longer the template %s; nothing was deleted", id, r.Name)
	}
	task, err := vm.Delete(ctx, &proxmox.VirtualMachineDeleteOptions{Purge: true})
	return waitTask(ctx, task, err, longTaskTimeout)
}

func (b *Builder) readTemplates(ctx context.Context, resources proxmox.ClusterResources) (listing, error) {
	var l listing
	seen := map[int]bool{}
	for _, r := range resources {
		if !isQemu(r) || !b.inPool(r) || !slices.Contains(ParseTags(r.Tags), kubehengeTag) {
			continue
		}
		id, err := VMID(r)
		if err != nil {
			return listing{}, err
		}
		seen[id] = true
		if e, ok := b.SiteCache.get(id); ok && r.Status != pve.StatusUnknown {
			l.cached = append(l.cached, cachedTemplate{e, r})
			continue
		}
		p, err := b.readSite(ctx, id, r)
		if _, isDown := errors.AsType[*NodeDownError](err); isDown {
			l.down = append(l.down, r)
			continue
		}
		if err != nil {
			return listing{}, err
		}
		if p != nil {
			l.found = append(l.found, *p)
		}
	}
	b.SiteCache.keepOnly(seen)
	return l, nil
}

func (b *Builder) readSite(ctx context.Context, id int, r *proxmox.ClusterResource) (*placedTemplate, error) {
	c, err := b.config(ctx, r)
	if err != nil {
		return nil, err
	}
	if !bool(c.Template) {
		return nil, nil //nolint:nilnil // a VM that is no template has no site to report
	}
	e := cachedSite{name: c.Name, site: siteOf(c)}
	if facts, ok := ParseBuildFacts(c.Description); ok {
		e.facts = &facts
	}
	if hw, ok := HardwareOfNotes(c.Description); ok {
		e.hardware = &hw
	}
	b.SiteCache.put(id, e)
	return &placedTemplate{confirmed(r, c), e.site, e.facts, e.hardware}, nil
}

func (b *Builder) unreachableNodes(ctx context.Context, cached []cachedTemplate) map[string]bool {
	unreachable := map[string]bool{}
	asked := map[string]bool{}
	for _, t := range cached {
		node := t.resource.Node
		if asked[node] {
			continue
		}
		asked[node] = true
		var status map[string]any
		err := b.Client.Get(ctx, fmt.Sprintf("/nodes/%s/qemu/%d/status/current", node, t.resource.VMID), &status)
		if pve.NodeUnreachable(err) {
			unreachable[node] = true
		}
	}
	return unreachable
}

func (b *Builder) inPool(r *proxmox.ClusterResource) bool {
	return b.Pool == "" || r.Pool == b.Pool
}

func (b *Builder) carries(r *proxmox.ClusterResource, t *Template) bool {
	return isQemu(r) && b.inPool(r) && slices.Equal(ParseTags(r.Tags), t.Tags)
}

func (b *Builder) mayBeBuild(r *proxmox.ClusterResource) bool {
	return isQemu(r) && (slices.Contains(ParseTags(r.Tags), kubehengeTag) || (b.Pool != "" && r.Pool == b.Pool))
}

func isQemu(r *proxmox.ClusterResource) bool {
	return r.Type == "qemu"
}

func confirmed(r *proxmox.ClusterResource, c *proxmox.VirtualMachineConfig) *proxmox.ClusterResource {
	out := *r
	out.Name = c.Name
	out.Template = 1
	return &out
}

func (b *Builder) config(ctx context.Context, r *proxmox.ClusterResource) (*proxmox.VirtualMachineConfig, error) {
	id, err := VMID(r)
	if err != nil {
		return nil, err
	}
	if r.Status == pve.StatusUnknown {
		return nil, &NodeDownError{VMID: id, Name: r.Name, Node: r.Node}
	}
	var c proxmox.VirtualMachineConfig
	err = b.Client.Get(ctx, fmt.Sprintf("/nodes/%s/qemu/%d/config", r.Node, id), &c)
	if pve.NodeUnreachable(err) {
		return nil, &NodeDownError{VMID: id, Name: r.Name, Node: r.Node}
	}
	if err != nil {
		// Proxmox VE puts this in the status line of its answer for a missing configuration, and
		// the status line is all go-proxmox keeps of an error response.
		if strings.Contains(err.Error(), "does not exist") || pve.VMDeleted(ctx, b.Client, id, err) {
			return &proxmox.VirtualMachineConfig{}, nil
		}
		return nil, fmt.Errorf("reading VM %d's configuration: %w", id, err)
	}
	return &c, nil
}

func (b *Builder) finish(ctx context.Context, node *proxmox.Node, vm *proxmox.VirtualMachine, vmid int, t *Template, hw Hardware, recipe *Recipe) error {
	if err := markBuilding(ctx, vm); err != nil {
		return err
	}
	var recorded *BuildFacts
	if recipe != nil {
		facts, err := b.bake(ctx, node, vm, recipe)
		if err != nil {
			return fmt.Errorf("baking %s: %w", t.Name, err)
		}
		if facts != (BuildFacts{}) {
			b.logf("%s installed kernel %s and packages %s", t.Name, facts.Kernel, facts.Packages)
			recorded = &facts
		}
	}
	task, err := vm.Config(ctx,
		proxmox.VirtualMachineOption{Name: "tags", Value: strings.Join(t.Tags, ";")},
		proxmox.VirtualMachineOption{Name: "cores", Value: templateCores},
		proxmox.VirtualMachineOption{Name: "memory", Value: templateMemoryMB},
		bootFrom(templateDisk),
		proxmox.VirtualMachineOption{Name: "description", Value: Notes(templateDescription, hw, recorded)},
	)
	err = waitTask(ctx, task, err, configTimeout)
	if err != nil {
		return err
	}
	task, err = vm.ConvertToTemplate(ctx)
	err = waitTask(ctx, task, err, longTaskTimeout)
	if err != nil {
		return err
	}
	return b.waitSelectable(ctx, t, vmid)
}

func (b *Builder) vms(ctx context.Context) (proxmox.ClusterResources, error) {
	cluster, err := b.Client.Cluster(ctx)
	if err != nil {
		return nil, fmt.Errorf("reading the Proxmox VE cluster: %w", err)
	}
	resources, err := cluster.Resources(ctx, "vm")
	if err != nil {
		return nil, fmt.Errorf("listing the cluster's VMs: %w", err)
	}
	return resources, nil
}

func (b *Builder) vm(ctx context.Context, nodeName string, id int) (*proxmox.VirtualMachine, error) {
	node, err := b.Client.Node(ctx, nodeName)
	if err != nil {
		return nil, fmt.Errorf("reading node %s: %w", nodeName, err)
	}
	vm, err := node.VirtualMachine(ctx, id)
	if err != nil {
		return nil, fmt.Errorf("reading VM %d: %w", id, err)
	}
	return vm, nil
}

func (b *Builder) checkNotInProgress(ctx context.Context, t *Template) error {
	resources, err := b.vms(ctx)
	if err != nil {
		return err
	}
	for _, r := range resources {
		if !b.mayBeBuild(r) {
			continue
		}
		c, err := b.config(ctx, r)
		if _, down := errors.AsType[*NodeDownError](err); down {
			b.logf("VM %d on node %s is down; it cannot be checked for a build in progress", r.VMID, r.Node)
			continue
		}
		if err != nil {
			return err
		}
		if building(c, t) {
			return lasting(fmt.Errorf("VM %d on %s is already named %s: another run is building it, or a failed run left it; wait, or remove it", r.VMID, r.Node, c.Name))
		}
	}
	return nil
}

func building(c *proxmox.VirtualMachineConfig, t *Template) bool {
	return !bool(c.Template) && (c.Name == t.Name || strings.HasPrefix(c.Name, t.LineName+"-"+buildTagPrefix))
}

func createdAt(meta string) (time.Time, bool) {
	for field := range strings.SplitSeq(meta, ",") {
		if v, ok := strings.CutPrefix(field, "ctime="); ok {
			if s, err := strconv.ParseInt(v, 10, 64); err == nil {
				return time.Unix(s, 0), true
			}
		}
	}
	return time.Time{}, false
}

func (b *Builder) waitSelectable(ctx context.Context, t *Template, vmid int) error {
	settle := cmp.Or(b.selectableSettle, selectableSettle)
	poll := cmp.Or(b.selectablePoll, pve.PollLongest)
	deadline := time.Now().Add(selectableTimeout)
	var since time.Time
	for {
		shown, err := b.selectable(ctx, t, vmid)
		if err != nil {
			return err
		}
		switch {
		case !shown:
			since = time.Time{}
		case since.IsZero():
			since = time.Now()
		case time.Since(since) >= settle:
			return nil
		}
		if time.Now().After(deadline) {
			return fmt.Errorf("template VM %d does not show steadily in the cluster's resources", vmid)
		}
		select {
		case <-ctx.Done():
			return fmt.Errorf("waiting for template VM %d to show: %w", vmid, ctx.Err())
		case <-time.After(poll):
		}
	}
}

func (b *Builder) selectable(ctx context.Context, t *Template, vmid int) (bool, error) {
	resources, err := b.vms(ctx)
	if err != nil {
		return false, err
	}
	var shown []int
	for _, r := range resources {
		if !isQemu(r) {
			continue
		}
		id, err := VMID(r)
		if err != nil {
			return false, err
		}
		if id == vmid && b.Pool != "" && r.Pool == "" {
			return false, fmt.Errorf("the cluster's resources show VM %d in no pool: seeing the VMs in pool %s takes Pool.Audit on /pool/%s", vmid, b.Pool, b.Pool)
		}
		if r.Template == 1 && b.carries(r, t) {
			shown = append(shown, id)
		}
	}
	if len(shown) > 1 {
		return false, fmt.Errorf("%d templates carry the tags %s; Cluster API needs exactly one", len(shown), strings.Join(t.Tags, ";"))
	}
	return slices.Equal(shown, []int{vmid}), nil
}

func (b *Builder) download(ctx context.Context, storage *proxmox.Storage, image Resolved, volume string) error {
	if err := deleteVolume(ctx, storage, volume); err != nil {
		return err
	}
	b.logf("downloading %s", image.URL)
	task, err := storage.DownloadURLWithHash(ctx, "import", image.FileName, image.URL, image.Checksum, image.ChecksumAlgorithm)
	return waitTask(ctx, task, err, transferTimeout)
}

func (b *Builder) prepare(ctx context.Context, t *Template) (Hardware, *Recipe, error) {
	if err := b.checkNotInProgress(ctx, t); err != nil {
		return Hardware{}, nil, err
	}
	hw, err := b.hardware(ctx, t)
	if err != nil || t.Bake == nil {
		return hw, nil, err
	}
	if err = b.checkCPU(ctx, t.Bake.NodeOS); err != nil {
		return Hardware{}, nil, err
	}
	recipe, err := b.recipe(ctx, t.Bake)
	return hw, recipe, err
}

func (b *Builder) recipe(ctx context.Context, bake *Bake) (*Recipe, error) {
	f, r, err := Available(bake.NodeOS)
	if err != nil {
		return nil, err
	}
	keys := map[string]string{}
	for _, k := range f.Keys(&r, bake) {
		armoured, kerr := b.Sources.RepositoryKey(ctx, k)
		if kerr != nil {
			return nil, kerr
		}
		keys[k.Name] = armoured
	}
	withProxy := *bake
	withProxy.Proxy = b.Proxy
	withProxy.Talos = b.Sources.TalosPins[bake.TalosVersion]
	recipe, err := f.Recipe(&r, &withProxy, keys)
	if err != nil {
		return nil, fmt.Errorf("the bake of %s %s: %w", f.Title(), r.Name, err)
	}
	return &recipe, nil
}

type nodeStatus struct {
	CPUInfo cpuInfo `json:"cpuinfo"`
}

type cpuInfo struct {
	Flags string `json:"flags"`
}

func (b *Builder) checkCPU(ctx context.Context, o NodeOS) error {
	need := CPULevel(o)
	if need <= 1 {
		return nil
	}
	var status nodeStatus
	if err := b.Client.Get(ctx, "/nodes/"+b.Node+"/status", &status); err != nil {
		return fmt.Errorf("reading node %s's CPU: %w", b.Node, err)
	}
	if have := CPULevelOf(status.CPUInfo.Flags); have < need {
		return lasting(fmt.Errorf("node %s's CPU reaches x86-64-v%d, and %s needs x86-64-v%d: build its templates on another node", b.Node, have, o, need))
	}
	return nil
}

func (b *Builder) hardware(ctx context.Context, t *Template) (Hardware, error) {
	choice := b.Hardware
	if err := ValidateCPUType(choice.CPUType); err != nil {
		return Hardware{}, err
	}
	least := DefaultCPUType
	if t.Bake != nil {
		if _, r, err := ReleaseOf(t.Bake.NodeOS); err == nil {
			least = CPUTypeOf(&r)
		}
	}
	hw := DefaultHardware(least)
	complete := choice.CPUType != "" && choice.SSD != nil && choice.Discard != nil && choice.IOThread != nil && choice.NUMA != nil
	if _, built := BuildOf(t.Tags); built && !complete {
		inherited, err := b.inheritedHardware(ctx, t, least)
		if err != nil {
			return Hardware{}, err
		}
		if inherited != nil {
			hw = *inherited
		}
	}
	return choice.apply(hw), nil
}

func (b *Builder) inheritedHardware(ctx context.Context, t *Template, least string) (*Hardware, error) {
	inherited, err := b.newestHardware(ctx, t)
	if err != nil || inherited != nil {
		return inherited, err
	}
	inherited, err = b.poolHardware(ctx)
	if err != nil {
		return nil, err
	}
	if inherited != nil && CPUTypeLevel(inherited.CPUType) < CPUTypeLevel(least) {
		inherited.CPUType = least
	}
	return inherited, nil
}

func (c HardwareChoice) apply(h Hardware) Hardware {
	if c.CPUType != "" {
		h.CPUType = c.CPUType
	}
	for _, o := range []struct {
		set *bool
		to  *bool
	}{{c.SSD, &h.SSD}, {c.Discard, &h.Discard}, {c.IOThread, &h.IOThread}, {c.NUMA, &h.NUMA}} {
		if o.set != nil {
			*o.to = *o.set
		}
	}
	return h
}

func (b *Builder) newestHardware(ctx context.Context, t *Template) (*Hardware, error) {
	builds, err := b.Builds(ctx, &Template{Tags: LineOf(t.Tags)})
	if err != nil || len(builds) == 0 {
		return nil, err
	}
	return b.hardwareOf(ctx, builds[0].Resource)
}

func (b *Builder) poolHardware(ctx context.Context) (*Hardware, error) {
	builds, err := b.newestBuilds(ctx)
	if err != nil || len(builds) == 0 {
		return nil, err
	}
	return b.hardwareOf(ctx, builds[0])
}

func (b *Builder) hardwareOf(ctx context.Context, r *proxmox.ClusterResource) (*Hardware, error) {
	c, err := b.config(ctx, r)
	if err != nil {
		return nil, err
	}
	hw, recorded := HardwareOfNotes(c.Description)
	if !recorded {
		hw = DefaultHardware("")
	}
	hw.CPUType, _, _ = strings.Cut(c.CPU, ",")
	if hw.CPUType == "" {
		hw.CPUType = "kvm64"
	}
	return &hw, nil
}

const createAttempts = 5

func (b *Builder) nextID(ctx context.Context, cluster *proxmox.Cluster, taken map[int]bool) (int, error) {
	if b.LastVMID == 0 {
		return cluster.NextID(ctx) //nolint:wrapcheck // createFresh names the step
	}
	vms, err := cluster.Resources(ctx, "vm")
	if err != nil {
		return 0, fmt.Errorf("listing the cluster's VMs: %w", err)
	}
	used := make(map[int]bool, len(vms))
	for _, vm := range vms {
		if vm.VMID <= math.MaxInt32 {
			used[int(vm.VMID)] = true
		}
	}
	for id := b.FirstVMID; id <= b.LastVMID; id++ {
		if used[id] || taken[id] {
			continue
		}
		free, checkErr := cluster.CheckID(ctx, id)
		if checkErr != nil {
			return 0, fmt.Errorf("asking Proxmox VE whether VM ID %d is free: %w", id, checkErr)
		}
		if free {
			return id, nil
		}
	}
	return 0, fmt.Errorf("no free VM ID in %d-%d. Widen the site's VM ID range, or free IDs in it", b.FirstVMID, b.LastVMID)
}

func (b *Builder) createFresh(
	ctx context.Context, cluster *proxmox.Cluster, node *proxmox.Node, t *Template, volume string, hw Hardware, source string, recipe *Recipe,
) (int, error) {
	// A VM the token cannot list is found out by Proxmox VE refusing its ID, which a range, unlike
	// next-id, would offer again.
	taken := map[int]bool{}
	for attempt := 1; ; attempt++ {
		vmid, err := b.nextID(ctx, cluster, taken)
		if err != nil {
			return 0, fmt.Errorf("choosing a VM ID: %w", err)
		}
		b.logf("creating VM %d %s from %s", vmid, t.Name, source)
		err = b.createVM(ctx, node, vmid, t, volume, hw, recipe)
		if err == nil {
			return vmid, nil
		}
		exists, neverStarted := strings.Contains(err.Error(), "already exists"), pve.CreateNeverStarted(err)
		switch {
		case !exists && !neverStarted:
			return vmid, err
		case attempt == createAttempts:
			return 0, err
		case exists:
			taken[vmid] = true
			b.logf("VM %d was taken meanwhile; choosing another VM ID", vmid)
		default:
			taken[vmid] = true
			b.logf("%s Choosing another VM ID.", pve.LockedVMHint(vmid))
		}
	}
}

func (b *Builder) createVM(ctx context.Context, node *proxmox.Node, vmid int, t *Template, volume string, hw Hardware, recipe *Recipe) error {
	cores, memory := templateCores, templateMemoryMB
	diskOptions := nodeDiskBackup + hw.diskOptions()
	imported := fmt.Sprintf("%s:0,import-from=%s,%s", b.Storage, volume, diskOptions)
	disks := []proxmox.VirtualMachineOption{{Name: templateDisk, Value: imported}, bootFrom(templateDisk)}
	if recipe != nil {
		cores, memory = bakeCores, cmp.Or(recipe.MemoryMiB, bakeMemoryMB)
		if recipe.BuilderDiskGiB > 0 {
			disks = []proxmox.VirtualMachineOption{
				{Name: templateDisk, Value: fmt.Sprintf("%s:%d,%s", b.Storage, recipe.DiskGiB, diskOptions)},
				{Name: builderDisk, Value: imported},
				bootFrom(builderDisk),
			}
		}
	}
	options := []proxmox.VirtualMachineOption{
		{Name: "name", Value: t.Name},
		{Name: "description", Value: templateDescription},
		{Name: "ostype", Value: "l26"},
		{Name: "machine", Value: "q35"},
		{Name: "cpu", Value: hw.CPUType},
		{Name: "cores", Value: cores},
		{Name: "memory", Value: memory},
		{Name: "scsihw", Value: hw.controller()},
		{Name: "serial0", Value: "socket"},
		{Name: "vga", Value: "serial0"},
		// Backups skip the disks, so a freeze would only stall etcd, on every node at the same time.
		{Name: "agent", Value: "enabled=1,freeze-fs=0"},
		// Every clone takes this over, so a node comes back with its Proxmox VE host. Cluster API
		// starts a VM only once, and the health check would replace one left stopped.
		{Name: "onboot", Value: 1},
	}
	options = append(options, disks...)
	if hw.NUMA {
		options = append(options, proxmox.VirtualMachineOption{Name: "numa", Value: 1})
	}
	if b.Pool != "" {
		options = append(options, proxmox.VirtualMachineOption{Name: "pool", Value: b.Pool})
	}
	task, err := node.NewVirtualMachine(ctx, vmid, options...)
	return waitTask(ctx, task, err, transferTimeout)
}

func markBuilding(ctx context.Context, vm *proxmox.VirtualMachine) error {
	task, err := vm.Config(ctx, proxmox.VirtualMachineOption{Name: "tags", Value: kubehengeTag + ";" + buildingTag})
	return waitTask(ctx, task, err, configTimeout)
}

const (
	templateDisk = "scsi0"
	builderDisk  = "scsi1"
)

const nodeDiskBackup = "backup=0"

func bootFrom(disk string) proxmox.VirtualMachineOption {
	return proxmox.VirtualMachineOption{Name: "boot", Value: "order=" + disk}
}

const templateDescription = "Kubehenge template, made by `kubehenge template`; Cluster API selects it by its tags."

func (b *Builder) bake(ctx context.Context, node *proxmox.Node, vm *proxmox.VirtualMachine, recipe *Recipe) (BuildFacts, error) {
	isoStorage, err := b.isoStorage(ctx, node)
	if err != nil {
		return BuildFacts{}, err
	}
	defer b.removeSeed(context.WithoutCancel(ctx), node, vm, isoStorage)
	defer b.removeMedium(context.WithoutCancel(ctx), node, vm, isoStorage)
	if err = b.install(ctx, node, vm, isoStorage, recipe); err != nil {
		return BuildFacts{}, err
	}
	if recipe.Image == nil && recipe.BuilderDiskGiB > 0 {
		if err = shutdown(ctx, vm); err != nil {
			return BuildFacts{}, err
		}
		return BuildFacts{}, dropBuilder(ctx, vm, recipe.drives())
	}
	facts, err := b.readFacts(ctx, vm)
	if err != nil {
		return BuildFacts{}, err
	}
	for _, step := range recipe.Cleanup {
		if err := b.exec(ctx, vm, step, longTaskTimeout); err != nil {
			return BuildFacts{}, err
		}
	}
	return facts, detach(ctx, vm, recipe.drives())
}

func (b *Builder) install(ctx context.Context, node *proxmox.Node, vm *proxmox.VirtualMachine, isoStorage string, recipe *Recipe) error {
	if err := growDisk(ctx, vm, recipe); err != nil {
		return err
	}
	if err := attachMedium(ctx, node, vm, isoStorage, recipe); err != nil {
		return err
	}
	if err := boot(ctx, node, vm, isoStorage, "bake", recipe.UserData); err != nil {
		return err
	}
	b.logf("VM %d is building the node; waiting for its guest agent", vm.VMID)
	if err := b.waitAndCheck(ctx, vm, recipe.Checks, recipe.Log); err != nil {
		return err
	}
	if recipe.Reboot {
		b.logf("VM %d boots what it installed", vm.VMID)
		if err := restart(ctx, vm); err != nil {
			return err
		}
		if err := b.waitAndCheck(ctx, vm, recipe.RebootChecks, recipe.Log); err != nil {
			return err
		}
	}
	if recipe.Image != nil {
		b.logf("VM %d boots the node image it installed", vm.VMID)
		if err := b.bootNodeImage(ctx, node, vm, isoStorage, recipe.Image); err != nil {
			return err
		}
		if err := b.waitAndCheck(ctx, vm, recipe.Image.Checks, ""); err != nil {
			return err
		}
	}
	if recipe.BootLog {
		return b.checkBootLog(ctx, vm)
	}
	return nil
}

func (b *Builder) readFacts(ctx context.Context, vm *proxmox.VirtualMachine) (BuildFacts, error) {
	out, err := b.output(ctx, vm, []string{"sh", "-c", factsCommand})
	if err != nil {
		return BuildFacts{}, err
	}
	return parseFactsOutput(out)
}

func growDisk(ctx context.Context, vm *proxmox.VirtualMachine, recipe *Recipe) error {
	disk, size := templateDisk, recipe.DiskGiB
	if recipe.BuilderDiskGiB > 0 {
		disk, size = builderDisk, recipe.BuilderDiskGiB
	}
	task, err := vm.ResizeDisk(ctx, disk, fmt.Sprintf("%dG", size))
	if err = waitTask(ctx, task, err, shortTaskTimeout); err != nil {
		return fmt.Errorf("growing the disk: %w", err)
	}
	return nil
}

func boot(ctx context.Context, node *proxmox.Node, vm *proxmox.VirtualMachine, isoStorage, stage, userData string) error {
	metaData := fmt.Sprintf("instance-id: kubehenge-%s-%d\nlocal-hostname: kubehenge-%s-%d\n", stage, vm.VMID, stage, vm.VMID)
	seed := map[string]string{"user-data": userData, "meta-data": metaData, "network-config": noNetwork}
	if err := attachSeed(ctx, node, isoStorage, vm, bakeDevice, seed); err != nil {
		return err
	}
	task, err := vm.Start(ctx)
	return waitTask(ctx, task, err, shortTaskTimeout)
}

func dropBuilder(ctx context.Context, vm *proxmox.VirtualMachine, drop string) error {
	task, err := vm.UnlinkDisk(ctx, builderDisk, true)
	if err = waitTask(ctx, task, err, longTaskTimeout); err != nil {
		return fmt.Errorf("removing the builder's disk: %w", err)
	}
	task, err = vm.Config(ctx, bootFrom(templateDisk), proxmox.VirtualMachineOption{Name: "delete", Value: drop})
	return waitTask(ctx, task, err, configTimeout)
}

func (b *Builder) bootNodeImage(ctx context.Context, node *proxmox.Node, vm *proxmox.VirtualMachine, isoStorage string, image *NodeImageBoot) error {
	if err := shutdown(ctx, vm); err != nil {
		return err
	}
	if err := dropBuilder(ctx, vm, bakeDevice); err != nil {
		return err
	}
	b.removeSeed(ctx, node, vm, isoStorage)
	return boot(ctx, node, vm, isoStorage, "node", image.UserData)
}

func (b *Builder) removeSeed(ctx context.Context, node *proxmox.Node, vm *proxmox.VirtualMachine, isoStorage string) {
	iso := fmt.Sprintf("iso/"+proxmox.UserDataISOFormat, vm.VMID)
	if err := deleteVolume(ctx, node.StorageRef(isoStorage), isoStorage+":"+iso); err != nil {
		b.logf("could not remove the cloud-init ISO: %v", err)
	}
}

const bakeAccount = `awk '$1 != t { t = $1; print }' "$1" | tail -n 60; echo ...; tail -n 20 "$1"`

const bakeProcesses = `ps -eo pid,ppid,etimes,stat,wchan:32,args --forest | cut -c1-220 | tail -n 80; echo; ss -tnpo | cut -c1-220 | head -n 40`

const cloudInitAccount = `echo '/var/log/cloud-init-output.log, its end:'; tail -n 60 /var/log/cloud-init-output.log; ` +
	`echo '/var/log/cloud-init.log, its warnings and errors with the lines after each:'; ` +
	`grep -E -A 12 '\[(WARNING|ERROR|CRITICAL)\]' /var/log/cloud-init.log | tail -n 80`

func (b *Builder) waitAndCheck(ctx context.Context, vm *proxmox.VirtualMachine, checks [][]string, log string) error {
	if err := vm.WaitForAgent(ctx, int(bakeTimeout.Seconds())); err != nil {
		return fmt.Errorf("the guest agent did not start: %w", err)
	}
	if err := b.waitForExec(ctx, vm); err != nil {
		return err
	}
	for _, check := range checks {
		if err := b.runCheck(ctx, vm, check, log); err != nil {
			return b.explain(ctx, vm, check, log, err)
		}
	}
	return nil
}

func (b *Builder) explain(ctx context.Context, vm *proxmox.VirtualMachine, check []string, log string, err error) error {
	if check[0] == cloudInit {
		if out, lerr := b.output(ctx, vm, []string{cloudInit, "status", "--long"}); lerr == nil {
			err = fmt.Errorf("%w\n%s", err, out)
		}
		if out, lerr := b.output(ctx, vm, []string{"sh", "-c", cloudInitAccount}); lerr == nil {
			err = fmt.Errorf("%w\n%s", err, out)
		}
	}
	if log != "" {
		if out, lerr := b.output(ctx, vm, []string{"sh", "-c", bakeAccount, "sh", log}); lerr == nil {
			err = fmt.Errorf("%w\n%s, one line for each second of the log, then its last lines:\n%s", err, log, out)
		}
		if out, perr := b.output(ctx, vm, []string{"sh", "-c", bakeProcesses}); perr == nil {
			err = fmt.Errorf("%w\nthe guest's processes, with what each waits on, and its connections:\n%s", err, out)
		}
	}
	return err
}

const (
	bakeStall         = 10 * time.Minute
	bakeStallReceived = 1 << 20
	bakeStallWritten  = 16 << 20
	bakeStallCores    = 0.5
)

const bakeWatch = time.Minute

type bakeActivity struct {
	log      string
	received uint64
	written  uint64
	cores    float64
}

func (a bakeActivity) busySince(earlier bakeActivity) bool {
	return a.log != earlier.log || a.received-earlier.received >= bakeStallReceived ||
		a.written-earlier.written >= bakeStallWritten || a.cores >= bakeStallCores
}

func (b *Builder) activity(ctx context.Context, vm *proxmox.VirtualMachine, log string) (bakeActivity, error) {
	size, err := b.output(ctx, vm, []string{"stat", "-c", "%s", log})
	if err != nil {
		return bakeActivity{}, err
	}
	var status struct {
		NetIn     uint64  `json:"netin"`
		DiskWrite uint64  `json:"diskwrite"`
		CPU       float64 `json:"cpu"`
		CPUs      int     `json:"cpus"`
	}
	if err := b.Client.Get(ctx, fmt.Sprintf("/nodes/%s/qemu/%d/status/current", vm.Node, vm.VMID), &status); err != nil {
		return bakeActivity{}, fmt.Errorf("reading the status of VM %d: %w", vm.VMID, err)
	}
	cores := status.CPU * float64(max(status.CPUs, 1))
	return bakeActivity{log: size, received: status.NetIn, written: status.DiskWrite, cores: cores}, nil
}

func (b *Builder) runCheck(ctx context.Context, vm *proxmox.VirtualMachine, check []string, log string) error {
	if log == "" {
		return b.exec(ctx, vm, check, bakeTimeout)
	}
	return b.execWatched(ctx, vm, check, log)
}

func (b *Builder) execWatched(ctx context.Context, vm *proxmox.VirtualMachine, command []string, log string) error {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- b.exec(ctx, vm, command, bakeTimeout) }()
	tick := time.NewTicker(bakeWatch)
	defer tick.Stop()
	var last bakeActivity
	read := false
	since := time.Now()
	for {
		select {
		case err := <-done:
			return err
		case <-tick.C:
		}
		now, err := b.activity(ctx, vm, log)
		switch {
		case err != nil:
			continue
		case !read || now.busySince(last):
			last, read, since = now, true, time.Now()
		case time.Since(since) >= bakeStall:
			cancel()
			return fmt.Errorf("running %q: no work for %s: no new line in %s, under 1 MiB received and 16 MiB written, CPUs idle",
				strings.Join(command, " "), bakeStall, log)
		}
	}
}

func (b *Builder) waitForExec(ctx context.Context, vm *proxmox.VirtualMachine) error {
	ctx, cancel := context.WithTimeout(ctx, bakeTimeout)
	defer cancel()
	for {
		err := b.exec(ctx, vm, []string{"true"}, time.Minute)
		if err == nil {
			return nil
		}
		select {
		case <-ctx.Done():
			return fmt.Errorf("the guest agent runs no commands: %w", err)
		case <-time.After(cmp.Or(b.execRetry, defaultExecRetry)):
		}
	}
}

func shutdown(ctx context.Context, vm *proxmox.VirtualMachine) error {
	task, err := vm.Shutdown(ctx)
	if err = waitTask(ctx, task, err, longTaskTimeout); err != nil {
		return err
	}
	if err = vm.Ping(ctx); err != nil {
		return fmt.Errorf("reading VM %d after shutdown: %w", vm.VMID, err)
	}
	if !vm.IsStopped() {
		return fmt.Errorf("VM %d did not stop after shutdown", vm.VMID)
	}
	return nil
}

func restart(ctx context.Context, vm *proxmox.VirtualMachine) error {
	if err := shutdown(ctx, vm); err != nil {
		return err
	}
	task, err := vm.Start(ctx)
	return waitTask(ctx, task, err, shortTaskTimeout)
}

func detach(ctx context.Context, vm *proxmox.VirtualMachine, drop string) error {
	if err := shutdown(ctx, vm); err != nil {
		return err
	}
	task, err := vm.Config(ctx, proxmox.VirtualMachineOption{Name: "delete", Value: drop})
	return waitTask(ctx, task, err, configTimeout)
}

func (b *Builder) exec(ctx context.Context, vm *proxmox.VirtualMachine, command []string, timeout time.Duration) error {
	status, err := pve.GuestExec(ctx, b.Client, vm, command, "", timeout)
	if err != nil {
		return fmt.Errorf("running %q: %w", strings.Join(command, " "), err)
	}
	if failure := status.Failure(); failure != "" {
		return fmt.Errorf("%q %s: %s", strings.Join(command, " "), failure, status.Output())
	}
	return nil
}

func (b *Builder) output(ctx context.Context, vm *proxmox.VirtualMachine, command []string) (string, error) {
	status, err := pve.GuestExec(ctx, b.Client, vm, command, "", time.Minute)
	if err != nil {
		return "", fmt.Errorf("running %q: %w", strings.Join(command, " "), err)
	}
	return status.Output(), nil
}

func (b *Builder) isoStorage(ctx context.Context, node *proxmox.Node) (string, error) {
	if b.ISOStorage != "" {
		return b.ISOStorage, nil
	}
	if b.isoChosen != "" {
		return b.isoChosen, nil
	}
	s, err := node.StorageISO(ctx)
	if err != nil {
		return "", fmt.Errorf("no storage on %s takes ISO images: %w", node.Name, err)
	}
	return s.Name, nil
}

func deleteVolume(ctx context.Context, storage *proxmox.Storage, volume string) error {
	content, err := storage.GetContent(ctx)
	if err != nil {
		return fmt.Errorf("listing storage %s: %w", storage.Name, err)
	}
	if !slices.ContainsFunc(content, func(c *proxmox.StorageContent) bool { return c.Volid == volume }) {
		return nil
	}
	task, err := storage.DeleteContent(ctx, volume)
	return waitTask(ctx, task, err, shortTaskTimeout)
}

func (b *Builder) discardCut(ctx context.Context, node *proxmox.Node, vmid int, name string) {
	if vm, err := node.VirtualMachine(ctx, vmid); err == nil && vm.Name == name {
		b.discard(ctx, node, vm)
	}
}

func (b *Builder) discard(ctx context.Context, node *proxmox.Node, vm *proxmox.VirtualMachine) {
	b.logf("removing VM %d", vm.VMID)
	defer func() {
		if storage, err := b.isoStorage(ctx, node); err == nil {
			b.removeMedium(ctx, node, vm, storage)
			b.removeSeed(ctx, node, vm, storage)
		}
	}()
	if err := vm.Ping(ctx); err == nil && !vm.IsStopped() {
		task, stopErr := vm.Stop(ctx)
		if stopErr = waitTask(ctx, task, stopErr, shortTaskTimeout); stopErr != nil {
			b.logf("could not stop VM %d: %v", vm.VMID, stopErr)
		}
	}
	task, err := vm.Delete(ctx, &proxmox.VirtualMachineDeleteOptions{Purge: true, DestroyUnreferencedDisks: true})
	if err = waitTask(ctx, task, err, shortTaskTimeout); err != nil {
		b.logf("could not remove VM %d from %s: %v. Retrying without the search for unreferenced disks (it fails while the first try still runs), which may leave some of VM %d", vm.VMID, node.Name, err, vm.VMID)
		task, err = vm.Delete(ctx, &proxmox.VirtualMachineDeleteOptions{Purge: true})
		if err = waitTask(ctx, task, err, shortTaskTimeout); err != nil {
			b.logf("could not remove VM %d from %s: %v", vm.VMID, node.Name, err)
		}
	}
}

func (b *Builder) logf(format string, args ...any) {
	if b.Log != nil {
		b.Log(format, args...)
	}
}

func taskOutcome(ctx context.Context, task *proxmox.Task) error {
	if !task.IsFailed {
		return nil
	}
	failed := &pve.TaskError{UPID: string(task.UPID), ExitStatus: task.ExitStatus}
	if log, logErr := task.Log(ctx, 0, pve.TaskLogRead); logErr == nil {
		failed.Log = pve.TaskLogEnd(log)
	}
	return failed
}

func waitTask(ctx context.Context, task *proxmox.Task, err error, timeout time.Duration) error {
	if err != nil {
		return fmt.Errorf("starting a Proxmox VE task: %w", err)
	}
	if task == nil {
		return nil
	}
	deadline := time.NewTimer(timeout)
	defer deadline.Stop()
	var failingSince time.Time
	for interval := pve.PollFirst; ; interval = pve.Backoff(interval) {
		if err := task.Ping(ctx); err != nil {
			if failingSince.IsZero() {
				failingSince = time.Now()
			}
			if time.Since(failingSince) >= pollGrace || ctx.Err() != nil {
				return fmt.Errorf("task %s: %w", task.UPID, err)
			}
		} else {
			failingSince = time.Time{}
			if task.IsCompleted {
				return taskOutcome(ctx, task)
			}
		}
		select {
		case <-ctx.Done():
			return fmt.Errorf("task %s: %w", task.UPID, ctx.Err())
		case <-deadline.C:
			return fmt.Errorf("task %s: still running after %s", task.UPID, timeout)
		case <-time.After(interval):
		}
	}
}

func (b *Builder) oldOnItsNode(ctx context.Context, r *proxmox.ClusterResource, made time.Time, olderThan time.Duration) bool {
	var clock struct {
		Time int64 `json:"time"`
	}
	if err := b.Client.Get(ctx, "/nodes/"+r.Node+"/time", &clock); err != nil {
		b.logf("VM %d on node %s: cannot read the node's clock (%v); leaving it alone", r.VMID, r.Node, err)
		return false
	}
	return time.Unix(clock.Time, 0).Sub(made) >= olderThan
}
