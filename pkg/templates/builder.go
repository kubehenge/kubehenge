package templates

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"maps"
	"math"
	"net/netip"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/luthermonson/go-proxmox"

	"github.com/kubehenge/kubehenge/pkg/pve"
)

// Builder creates templates on one Proxmox VE node through its API, without SSH.
type Builder struct {
	Client  *proxmox.Client
	Sources *Sources
	Node    string
	// Candidates, when set, are the nodes a build may run on. Create uses the first that is online and
	// whose CPU runs the template's node OS, and sets Node to it.
	Candidates []string
	// SiteCache, when set, keeps each template's site between Inventory calls, so a repeated call
	// reads no template configuration.
	SiteCache *SiteCache
	// ImportStorage is a file storage with the `import` content type, where images are downloaded.
	ImportStorage string
	// Storage holds the templates' disks. On a Proxmox VE cluster it should be shared, so clones can
	// start on any node.
	Storage string
	// ISOStorage receives the cloud-init ISO of a bake. Empty means the node's first ISO storage.
	ISOStorage string
	Pool       string
	// FirstVMID and LastVMID, when LastVMID is set, are the VM IDs a build takes, both included. Unset,
	// it takes Proxmox VE's next free ID.
	FirstVMID, LastVMID int
	// Bridge, VLAN and Network connect a VM being baked, which needs to reach package mirrors.
	Bridge  string
	VLAN    int
	Network *Network
	Log     func(format string, args ...any)
	// KeepOnFailure leaves a failed bake's VM in place for inspection.
	KeepOnFailure bool
	// Hardware is the VM options the template's clones keep. What it leaves open is that of the
	// newest build of the template's line, so that a new build does not change what its clones run
	// on, and for a line without one the default (the CPU type the node OS runs on at the least).
	Hardware HardwareChoice
	// Proxy is what the bake's guests download through. Nil goes direct, and the bake's
	// cloud-config is then the same as it is without this field.
	Proxy *GuestProxy

	// selectableSettle and selectablePoll pace waitSelectable. Zero means selectableSettle and
	// pve.PollLongest.
	selectableSettle time.Duration
	selectablePoll   time.Duration
	// execRetry paces waitForExec. Zero means defaultExecRetry.
	execRetry time.Duration
	// isoChosen is the ISO storage the pre-flight found a bake can write to, when ISOStorage is empty.
	isoChosen string
}

// Network is a static address for a VM being baked. Without it the VM asks DHCP.
type Network struct {
	Address netip.Prefix
	Gateway netip.Addr
	DNS     []netip.Addr
}

// ErrNoTemplate is Find's answer when no template carries the tags.
var ErrNoTemplate = errors.New("no template carries these tags")

// DefaultCPUType runs on every x86-64 host Talos and most node OSes support, so clones can migrate
// between nodes of different CPUs. A node OS built for a higher level names its own (Release.CPUType).
const DefaultCPUType = "x86-64-v2-AES"

const (
	// Templates are deliberately small: a clone that already matches its machine's size never
	// boots under Cluster API's Proxmox VE provider (its issue 848), and every clone is resized anyway.
	templateCores    = 1
	templateMemoryMB = 512
	bakeCores        = 2
	bakeMemoryMB     = 2048
	bakeDevice       = "ide2"
)

// How long each Proxmox VE task or guest command may take.
const (
	configTimeout     = 2 * time.Minute  // a VM configuration change
	shortTaskTimeout  = 5 * time.Minute  // start, stop, disk resize, volume removal
	longTaskTimeout   = 10 * time.Minute // conversion to a template, shutdown, deletion, clean-up steps
	transferTimeout   = 30 * time.Minute // downloading an image, importing it as a disk
	bakeTimeout       = 45 * time.Minute // installing updates and packages in the guest
	selectableTimeout = 2 * time.Minute  // a new template showing in the cluster's resources
)

// selectableSettle is how long the cluster's resource view must show a new template without a
// break before Cluster API can be relied on to see it. The view's template flag comes from the
// node's last status round, and pmxcfs and every pveproxy worker each cache it for up to two
// seconds, so a worker can still answer from before the template for a while after another
// already shows it.
const selectableSettle = 5 * time.Second

// defaultExecRetry is how often waitForExec tries the guest agent. Enabling guest-exec takes a family's
// cloud image a quarter of a minute.
const defaultExecRetry = 5 * time.Second

// Find returns the template in the builder's pool whose tags are exactly t's, or ErrNoTemplate.
// The cluster's resource view reads tags and pools afresh, but takes a VM's name and whether it is
// a template from the status the node broadcast last, up to ten seconds old and cached apart in
// each pveproxy worker, so two requests a moment apart can disagree, and a reused VM ID can show
// the removed VM's. The VM's configuration says it for certain.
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
		// A candidate on a down node is not skipped: Create would take the template for missing,
		// build a second one with the same tags, and Cluster API could not choose between the two
		// once the node is back.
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

// List returns every Kubehenge template in the builder's pool, confirmed from each VM's
// configuration as Find's are.
func (b *Builder) List(ctx context.Context) ([]*proxmox.ClusterResource, error) {
	inv, err := b.Inventory(ctx)
	return inv.Templates, err
}

// Facts returns what the builds in the builder's pool recorded of themselves, by VM ID.
func (b *Builder) Facts(ctx context.Context) (map[uint64]BuildFacts, error) {
	inv, err := b.Inventory(ctx)
	return inv.Facts, err
}

// Inventory is what the builder's pool holds of Kubehenge's templates.
type Inventory struct {
	// Templates are sorted by name.
	Templates []*proxmox.ClusterResource
	// Storages are those the templates have disks on, sorted.
	Storages []string
	// Down are the Kubehenge VMs of the pool whose node is down. They are left out of Templates
	// and Storages, since nothing can be read from them. They may be builds not yet templates.
	Down []*proxmox.ClusterResource
	// Sites say, for each of Templates in the same order, where its disks are and which CPU type it
	// carries: a clone runs on a node only if the disks are reachable from it.
	Sites []Site
	// Facts are what the builds recorded of themselves, by VM ID. A template without any, such as
	// one made before builds recorded them, has no entry.
	Facts map[uint64]BuildFacts
	// Hardware is what each template's notes record of its hardware, by VM ID. A template whose
	// notes record none has no entry.
	Hardware map[uint64]Hardware
}

// Site is where one template's disks are.
type Site struct {
	// Storages are the storages of the template's disks, sorted.
	Storages []string
	// CPU is the template's QEMU CPU type setting, empty for Proxmox VE's default.
	CPU string
}

// NodeDownError is a VM that cannot be read because its node is down.
type NodeDownError struct {
	VMID int
	// Name is empty where the resource view has none for a VM on a down node.
	Name string
	Node string
}

func (e *NodeDownError) Error() string {
	return fmt.Sprintf("%s is on node %s, which is down", e.What(), e.Node)
}

// What names the VM: its name, or its VM ID where the name is unknown.
func (e *NodeDownError) What() string {
	if e.Name != "" {
		return e.Name
	}
	return fmt.Sprintf("VM %d", e.VMID)
}

// Inventory lists the templates as List does, with the storages their disks are on. A VM on a down
// node is reported in Down and does not fail the listing.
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

// inventoryFrom is the inventory of the templates found, sorted by name, and those on down nodes.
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
		for _, s := range p.site.Storages {
			if !slices.Contains(inv.Storages, s) {
				inv.Storages = append(inv.Storages, s)
			}
		}
	}
	slices.Sort(inv.Storages)
	return inv
}

// placedTemplate is a template of the listing with where its disks are, its build facts and its
// hardware.
type placedTemplate struct {
	resource *proxmox.ClusterResource
	site     Site
	facts    *BuildFacts
	hardware *Hardware
}

// cachedTemplate is a template of the listing whose name, site and build facts the SiteCache holds.
type cachedTemplate struct {
	cachedSite

	resource *proxmox.ClusterResource
}

// listing is what a read of the templates finds: those read, those on down nodes, and those whose
// site the SiteCache holds, not yet known to be reachable.
type listing struct {
	found  []placedTemplate
	down   []*proxmox.ClusterResource
	cached []cachedTemplate
}

// siteOf reads where a template's disks are from its configuration.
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

// diskStorage is the storage of a disk as a VM's configuration names it, storage:volume followed by
// its options, or "" for none, such as an empty CD drive.
func diskStorage(disk string) string {
	volume, _, _ := strings.Cut(disk, ",")
	storage, _, ok := strings.Cut(volume, ":")
	if !ok {
		return ""
	}
	return storage
}

// Delete removes the template with t's tags, if there is one, and returns its VM ID or 0.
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

// VMID reads a VM ID from the cluster's resource list, where it is unsigned.
func VMID(r *proxmox.ClusterResource) (int, error) {
	const largest = 999999999 // Proxmox VE's own upper bound
	if r.VMID > largest {
		return 0, fmt.Errorf("VM ID %d is outside Proxmox VE's range", r.VMID)
	}
	return int(r.VMID), nil
}

// Create makes the template unless one with its tags exists, and returns its VM ID.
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
	// Made before any VM exists, so that a medium that cannot be made leaves nothing behind.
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

// EnsurePool creates the pool unless it exists, so that a build in it does not fail with a 403 that
// reads like a missing right. An empty pool is no pool.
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

// Built is one build of a line in the builder's pool.
type Built struct {
	Resource *proxmox.ClusterResource
	At       time.Time
}

// Builds lists the builds of line in the builder's pool, newest first. A VM of the line on a down
// node fails it: its build may be the newest, and a build made meanwhile would take its place.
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

// Ensure returns the newest build of a line in the builder's pool, making the first one at now
// when there is none. A line not built again for updates is made as it is.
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

// RemoveLeftovers deletes the VMs that runs building line left behind: in the builder's pool, not
// templates, and made longer ago than a build can take, so that a build under way is left alone.
// It returns their VM IDs.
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

// DeleteBuild removes one template of the builder's pool, as listed.
func (b *Builder) DeleteBuild(ctx context.Context, r *proxmox.ClusterResource) error {
	id, err := VMID(r)
	if err != nil {
		return err
	}
	vm, err := b.vm(ctx, r.Node, id)
	if err != nil {
		return err
	}
	// Proxmox VE hands a freed VM ID to the next VM created, so the ID listed may hold another VM by now.
	if vm.Name != r.Name || !bool(vm.Template) {
		return fmt.Errorf("VM %d is no longer the template %s; nothing was deleted", id, r.Name)
	}
	task, err := vm.Delete(ctx, &proxmox.VirtualMachineDeleteOptions{Purge: true})
	return waitTask(ctx, task, err, longTaskTimeout)
}

// readTemplates reads the site of each of Kubehenge's templates in the pool. A template whose site
// the SiteCache holds is returned in cached unread, and one on a down node in down.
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
		// A cached site skips the configuration read, which is where a down node shows, so the
		// resource view's word that the node is down goes first.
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

// readSite reads a VM's configuration and caches the site and build facts of a template. It returns
// nil for a VM that is no template.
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

// unreachableNodes are the nodes of the cached templates that pveproxy cannot reach. The resource
// view can still show such a node online, and a cached template's configuration is not read, so
// one status read of a template per node is what notices it. Any other failure of that read keeps
// the templates listed, as the configuration read would have been skipped anyway.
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

// inPool tells whether a VM is in the builder's pool, any VM when it has none. The management
// cluster's Proxmox VE provider may clone only from its template pool, so a template elsewhere with
// the same tags neither stands in for one there nor competes with it.
func (b *Builder) inPool(r *proxmox.ClusterResource) bool {
	return b.Pool == "" || r.Pool == b.Pool
}

// carries tells whether a listed VM is in the builder's pool with exactly t's tags, both of which
// the resource view reads afresh.
func (b *Builder) carries(r *proxmox.ClusterResource, t *Template) bool {
	return isQemu(r) && b.inPool(r) && slices.Equal(ParseTags(r.Tags), t.Tags)
}

// mayBeBuild tells whether a listed VM may be one the builder made: one carrying kubehengeTag, or
// any in the builder's pool, which a new VM joins a moment before markBuilding tags it.
func (b *Builder) mayBeBuild(r *proxmox.ClusterResource) bool {
	return isQemu(r) && (slices.Contains(ParseTags(r.Tags), kubehengeTag) || (b.Pool != "" && r.Pool == b.Pool))
}

func isQemu(r *proxmox.ClusterResource) bool {
	return r.Type == "qemu"
}

// confirmed is a copy of a listed VM whose configuration says it is a template, with the name
// from that configuration and the template flag the view may not show yet.
func confirmed(r *proxmox.ClusterResource, c *proxmox.VirtualMachineConfig) *proxmox.ClusterResource {
	out := *r
	out.Name = c.Name
	out.Template = 1
	return &out
}

// config reads a listed VM's configuration, which Proxmox VE keeps current. A VM removed or moved
// since the listing has an empty one: no name, and no template.
//
// A VM whose node is down has no configuration to read, and gives a *NodeDownError. The resource
// view can say so (status unknown), or only pveproxy does, with a 595 on a node that went down
// after the view was made.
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
		if strings.Contains(err.Error(), "does not exist") {
			return &proxmox.VirtualMachineConfig{}, nil
		}
		return nil, fmt.Errorf("reading VM %d's configuration: %w", id, err)
	}
	return &c, nil
}

// finish tags the new VM as a build under way, bakes it if the template asks for it, gives it its
// final tags, notes (its hardware and what the bake installed) and size, and turns it into the
// template.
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

// vms lists the cluster's VMs and templates.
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

// checkNotInProgress refuses to start while a Kubehenge VM of the template's name exists that is
// not yet a template: another run is building it, or a failed one left it for inspection. Two
// builds would end in two templates with the same tags, which Cluster API cannot choose between.
// The VMs looked at are those mayBeBuild names, and each one's name and template flag are read
// from its configuration, since the resource view shows neither for a VM created in the last few
// seconds, and may still show a removed VM's under a reused VM ID.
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

// building tells whether a VM's configuration is that of a build of t's line not yet a template.
// Two builds of one line at once are refused too: each would find the other's tags missing and
// end as the line's newest.
func building(c *proxmox.VirtualMachineConfig, t *Template) bool {
	return !bool(c.Template) && (c.Name == t.Name || strings.HasPrefix(c.Name, t.LineName+"-"+buildTagPrefix))
}

// createdAt reads when Proxmox VE made a VM from its configuration's meta property, such as
// "creation-qemu=10.0.2,ctime=1761091200".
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

// waitSelectable waits until the cluster's resource view, which Cluster API's Proxmox VE provider
// selects templates from, shows the new template as the only one with its tags, and has gone on
// showing it for the settle window without a break. Unlike Find it trusts the view's template
// flag, as the provider does. The window is what makes that flag hold in every pveproxy worker
// before Create returns.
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

// selectable tells whether one answer of the resource view shows VM vmid as the only template in
// the builder's pool with t's tags.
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
		// The VM was created in the pool, so the view leaving its pool out means the caller lacks
		// Pool.Audit there, and no answer would ever show the template in the pool.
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
	// A file of the same name is a leftover from an interrupted run, fetched again rather than
	// trusted.
	if err := deleteVolume(ctx, storage, volume); err != nil {
		return err
	}
	b.logf("downloading %s", image.URL)
	task, err := storage.DownloadURLWithHash(ctx, "import", image.FileName, image.URL, image.Checksum, image.ChecksumAlgorithm)
	return waitTask(ctx, task, err, transferTimeout)
}

// prepare works out, before anything is made, the new template's hardware and the bake's recipe.
// It refuses a template already being made, hardware Proxmox VE does not know and a node OS this
// node's CPU cannot run.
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

// recipe fetches the keys of the package repositories a bake adds, each checked against the
// fingerprints its family allows, and works out what the bake does.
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

// nodeStatus is the part of a Proxmox VE node's status checkCPU reads.
type nodeStatus struct {
	CPUInfo cpuInfo `json:"cpuinfo"`
}

type cpuInfo struct {
	Flags string `json:"flags"`
}

// checkCPU refuses a bake on a node whose CPU cannot run the node OS: the VM would stop at boot
// without a word from its guest.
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

// hardware is the hardware a new template gets, as Hardware says. What it leaves open is the
// newest build's, and for a line's first build the default, with the CPU type the least its node OS
// runs on.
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

// inheritedHardware is the hardware a rebuild keeps: the line's newest build's, else for a line's
// first build the pool's newest, with a CPU type its node OS runs on. Nil when there is none.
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

// apply is h with what the choice sets.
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

// newestHardware is the hardware of the newest build of t's line, or nil for a line without one.
// The CPU type is read from the VM's configuration, which keeps its case.
func (b *Builder) newestHardware(ctx context.Context, t *Template) (*Hardware, error) {
	builds, err := b.Builds(ctx, &Template{Tags: LineOf(t.Tags)})
	if err != nil || len(builds) == 0 {
		return nil, err
	}
	return b.hardwareOf(ctx, builds[0].Resource)
}

// poolHardware is the hardware of the newest build of any line, or nil for a pool without one.
func (b *Builder) poolHardware(ctx context.Context) (*Hardware, error) {
	builds, err := b.newestBuilds(ctx)
	if err != nil || len(builds) == 0 {
		return nil, err
	}
	return b.hardwareOf(ctx, builds[0])
}

// hardwareOf is the hardware of a build, read from its configuration.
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
		// Proxmox VE's own default, which the VM's clones run on too.
		hw.CPUType = "kvm64"
	}
	return &hw, nil
}

// createAttempts bounds createFresh: a VM ID Proxmox VE offers is not reserved, so another build or
// a machine being created at the same moment can take it first, and the create is then refused. A
// create whose task never started burns its VM ID too.
const createAttempts = 5

// nextID is the lowest VM ID of the builder's range that no listed VM and none of taken holds and
// that Proxmox VE calls free, as Cluster API Provider Proxmox asks it, since the list leaves out the
// VMs the token cannot see. Where the builder has no range it is Proxmox VE's next free ID. A full
// range is an error, never a fallback to IDs outside it. The ID is not reserved, so createFresh
// still asks for another where the create is refused.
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

// createFresh creates t's VM under the next free VM ID, asking for another while the one offered
// turns out taken.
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
		switch {
		case attempt == createAttempts:
			return 0, err
		case strings.Contains(err.Error(), "already exists"):
			taken[vmid] = true
			b.logf("VM %d was taken meanwhile; choosing another VM ID", vmid)
		case pve.CreateNeverStarted(err):
			taken[vmid] = true
			b.logf("%s Choosing another VM ID.", pve.LockedVMHint(vmid))
		default:
			return 0, err
		}
	}
}

// createVM creates the VM that becomes the template. With a builder's disk the template's own disk
// starts empty, and the family's image boots from a second disk beside it to build onto it.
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
	// A bake with a medium has no network device: its VM installs from the medium alone.
	if recipe != nil && recipe.Medium == nil {
		net := "virtio,bridge=" + b.Bridge
		if b.VLAN > 0 {
			net += fmt.Sprintf(",tag=%d", b.VLAN)
		}
		options = append(options, proxmox.VirtualMachineOption{Name: "net0", Value: net})
	}
	task, err := node.NewVirtualMachine(ctx, vmid, options...)
	return waitTask(ctx, task, err, transferTimeout)
}

// markBuilding tags a new VM as a build under way, with tags that are not the template's, since a
// VM that fails half way must not look like the template. Not while creating it: Proxmox VE checks
// a new VM's tags against the VM's own path alone, before the VM joins its pool, so a builder whose
// rights come from the template pool would be refused the VM.
func markBuilding(ctx context.Context, vm *proxmox.VirtualMachine) error {
	task, err := vm.Config(ctx, proxmox.VirtualMachineOption{Name: "tags", Value: kubehengeTag + ";" + buildingTag})
	return waitTask(ctx, task, err, configTimeout)
}

// templateDisk is the template's own disk, which capmox clones boot from. builderDisk is where the
// family's image boots in image mode, beside it.
const (
	templateDisk = "scsi0"
	builderDisk  = "scsi1"
)

// nodeDiskBackup leaves a node's disk out of Proxmox VE backups, which clones take over, whatever
// its hardware. A node holds nothing to keep: etcd snapshots and Velero back up the clusters, and a
// node restored from a backup would bring back a stale etcd member.
const nodeDiskBackup = "backup=0"

// bootFrom has the VM boot from the disk alone. capmox appends its cloud-init ISO to it.
func bootFrom(disk string) proxmox.VirtualMachineOption {
	return proxmox.VirtualMachineOption{Name: "boot", Value: "order=" + disk}
}

// templateDescription is the fixed text of every template's description.
const templateDescription = "Kubehenge template, made by `kubehenge template`; Cluster API selects it by its tags."

// bake carries out the recipe: the first boot, a reboot into what it installed if the recipe asks,
// in image mode a boot of the node image on its own disk, then the clean-up that leaves a first
// boot for every clone. It returns what the node installed, read before the clean-up.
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
		// The builder wrote the template's disk and it is never booted here, so there is nothing to
		// read and no first boot to clean up after.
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

// install runs the recipe's boots and checks, up to a node that is ready for its clean-up.
func (b *Builder) install(ctx context.Context, node *proxmox.Node, vm *proxmox.VirtualMachine, isoStorage string, recipe *Recipe) error {
	if err := growDisk(ctx, vm, recipe); err != nil {
		return err
	}
	if err := attachMedium(ctx, node, vm, isoStorage, recipe); err != nil {
		return err
	}
	if err := b.boot(ctx, node, vm, isoStorage, "bake", recipe.UserData); err != nil {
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

// readFacts reads the kernel the node booted and a hash of its packages.
func (b *Builder) readFacts(ctx context.Context, vm *proxmox.VirtualMachine) (BuildFacts, error) {
	out, err := b.output(ctx, vm, []string{"sh", "-c", factsCommand})
	if err != nil {
		return BuildFacts{}, err
	}
	return parseFactsOutput(out)
}

// growDisk gives the disk the bake runs on the room it needs: with a builder's disk, that one, whose
// image is a few GB at most, otherwise the template's own, which cloud-init grows its file system to.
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

// boot gives the VM a cloud-init seed with the user data, as a first boot named after the stage,
// and starts it.
func (b *Builder) boot(ctx context.Context, node *proxmox.Node, vm *proxmox.VirtualMachine, isoStorage, stage, userData string) error {
	metaData := fmt.Sprintf("instance-id: kubehenge-%s-%d\nlocal-hostname: kubehenge-%s-%d\n", stage, vm.VMID, stage, vm.VMID)
	seed := map[string]string{"user-data": userData, "meta-data": metaData, "network-config": noNetwork}
	if net0, ok := vm.VirtualMachineConfig.Nets["net0"]; ok {
		mac, err := macAddress(net0)
		if err != nil {
			return err
		}
		seed["network-config"] = NetworkConfig(mac, b.Network)
	}
	if err := attachSeed(ctx, node, isoStorage, vm, bakeDevice, seed); err != nil {
		return err
	}
	task, err := vm.Start(ctx)
	return waitTask(ctx, task, err, shortTaskTimeout)
}

// dropBuilder removes the builder's disk for good, with one configuration that boots the template's
// own disk and deletes the devices named in drop. The VM must be stopped.
func dropBuilder(ctx context.Context, vm *proxmox.VirtualMachine, drop string) error {
	task, err := vm.UnlinkDisk(ctx, builderDisk, true)
	if err = waitTask(ctx, task, err, longTaskTimeout); err != nil {
		return fmt.Errorf("removing the builder's disk: %w", err)
	}
	task, err = vm.Config(ctx, bootFrom(templateDisk), proxmox.VirtualMachineOption{Name: "delete", Value: drop})
	return waitTask(ctx, task, err, configTimeout)
}

// bootNodeImage stops the builder, removes its disk for good and boots the node image the builder
// installed onto the template's own disk, with a seed of its own as a clone's first boot has.
func (b *Builder) bootNodeImage(ctx context.Context, node *proxmox.Node, vm *proxmox.VirtualMachine, isoStorage string, image *NodeImageBoot) error {
	if err := shutdown(ctx, vm); err != nil {
		return err
	}
	if err := dropBuilder(ctx, vm, bakeDevice); err != nil {
		return err
	}
	b.removeSeed(ctx, node, vm, isoStorage)
	return b.boot(ctx, node, vm, isoStorage, "node", image.UserData)
}

// removeSeed deletes the cloud-init ISO from its storage.
func (b *Builder) removeSeed(ctx context.Context, node *proxmox.Node, vm *proxmox.VirtualMachine, isoStorage string) {
	iso := fmt.Sprintf("iso/"+proxmox.UserDataISOFormat, vm.VMID)
	if err := deleteVolume(ctx, node.StorageRef(isoStorage), isoStorage+":"+iso); err != nil {
		b.logf("could not remove the cloud-init ISO: %v", err)
	}
}

// bakeAccount prints the timestamped log it is given as a failed bake needs it: the first line of
// each second, so that a step that ran long shows when it began, then the log's last lines. Its end
// alone can be a package manager's list of hundreds of packages, printed in one second.
const bakeAccount = `awk '$1 != t { t = $1; print }' "$1" | tail -n 60; echo ...; tail -n 20 "$1"`

// bakeProcesses prints what still runs in a failed bake and what each process waits on, and the
// guest's connections with their timers. A bake that froze, logging nothing while its guest idles,
// shows there whether it waits on a socket, a lock or a child.
const bakeProcesses = `ps -eo pid,ppid,etimes,stat,wchan:32,args --forest | cut -c1-220 | tail -n 80; echo; ss -tnpo | cut -c1-220 | head -n 40`

// cloudInitAccount prints what a failed cloud-init module left behind, since its status names only
// the module: the end of the output its commands printed (a runcmd script's error among it), and
// each warning and error of cloud-init's own log with the traceback after it. The VM, removed after a
// failed bake, keeps neither.
const cloudInitAccount = `echo '/var/log/cloud-init-output.log, its end:'; tail -n 60 /var/log/cloud-init-output.log; ` +
	`echo '/var/log/cloud-init.log, its warnings and errors with the lines after each:'; ` +
	`grep -E -A 12 '\[(WARNING|ERROR|CRITICAL)\]' /var/log/cloud-init.log | tail -n 80`

// waitAndCheck waits for the guest agent and runs the checks in the guest, up to the first that fails.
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

// explain adds to a failed check what its exit code does not carry, read while the VM still runs:
// for cloud-init's, its own account and what its modules printed, and with a bake log, that log and
// what still runs.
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

// A bake that shows no work for bakeStall has hung, as a package manager waiting on nothing does,
// and would otherwise hold its build until bakeTimeout. Work is a new line in its log, a MiB
// received, 16 MiB written, or half a CPU busy at a reading, whatever the VM's CPU count, as one
// thread of a long step keeps one CPU busy. A mirror at dnf's least rate (build.sh) still sends
// 60 MB in that time.
const (
	bakeStall         = 10 * time.Minute
	bakeStallReceived = 1 << 20
	bakeStallWritten  = 16 << 20
	bakeStallCores    = 0.5
)

// bakeWatch is how often a running bake's work is read.
const bakeWatch = time.Minute

// bakeActivity is what shows a bake at work: its log's size, and the bytes its VM received and
// wrote and the CPUs it kept busy, as Proxmox VE counts them.
type bakeActivity struct {
	log      string
	received uint64
	written  uint64
	cores    float64
}

// busySince tells whether a shows work since earlier. A counter that went back, as after a
// restart, counts as work.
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
		NetIn     uint64 `json:"netin"`
		DiskWrite uint64 `json:"diskwrite"`
		// CPU is the share of all CPUs in use, so CPU times CPUs is the CPUs kept busy.
		CPU  float64 `json:"cpu"`
		CPUs int     `json:"cpus"`
	}
	if err := b.Client.Get(ctx, fmt.Sprintf("/nodes/%s/qemu/%d/status/current", vm.Node, vm.VMID), &status); err != nil {
		return bakeActivity{}, fmt.Errorf("reading the status of VM %d: %w", vm.VMID, err)
	}
	cores := status.CPU * float64(max(status.CPUs, 1))
	return bakeActivity{log: size, received: status.NetIn, written: status.DiskWrite, cores: cores}, nil
}

// runCheck runs a check of a bake, watched for a stall when the bake keeps a log.
func (b *Builder) runCheck(ctx context.Context, vm *proxmox.VirtualMachine, check []string, log string) error {
	if log == "" {
		return b.exec(ctx, vm, check, bakeTimeout)
	}
	return b.execWatched(ctx, vm, check, log)
}

// execWatched runs a bake's check as exec does, and ends it once the bake has shown no work for
// bakeStall.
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
			// A reading that failed shows nothing either way, and bakeTimeout still holds.
			continue
		case !read || now.busySince(last):
			last, read, since = now, true, time.Now()
		case time.Since(since) >= bakeStall:
			// The check, cancelled, ends on its own, into done's room.
			cancel()
			return fmt.Errorf("running %q: no work for %s: no new line in %s, under 1 MiB received and 16 MiB written, CPUs idle",
				strings.Join(command, " "), bakeStall, log)
		}
	}
}

// waitForExec waits until the guest agent runs commands. A family's own cloud image answers pings
// before the bake's first boot has allowed guest-exec, which its agent refuses until then.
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

// shutdown stops the VM through its guest and makes sure it stopped.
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

// restart shuts the VM down and starts it again. A shutdown and a start, rather than a reboot,
// leave no doubt that the guest agent answering afterwards is the new boot's.
func restart(ctx context.Context, vm *proxmox.VirtualMachine) error {
	if err := shutdown(ctx, vm); err != nil {
		return err
	}
	task, err := vm.Start(ctx)
	return waitTask(ctx, task, err, shortTaskTimeout)
}

// detach shuts the baked VM down and removes what the bake needed besides the template's disk, which
// is the devices named in drop.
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

// output runs a command in the VM and returns what it printed, whatever its exit code.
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

// deleteVolume removes a volume if it exists.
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

func (b *Builder) discard(ctx context.Context, node *proxmox.Node, vm *proxmox.VirtualMachine) {
	b.logf("removing VM %d", vm.VMID)
	defer func() {
		if storage, err := b.isoStorage(ctx, node); err == nil {
			b.removeMedium(ctx, node, vm, storage)
		}
	}()
	if err := vm.Ping(ctx); err == nil && !vm.IsStopped() {
		task, stopErr := vm.Stop(ctx)
		if stopErr = waitTask(ctx, task, stopErr, shortTaskTimeout); stopErr != nil {
			b.logf("could not stop VM %d: %v", vm.VMID, stopErr)
		}
	}
	// A build cut off half way can leave a disk the config does not list, so the first try looks for
	// one. That scan fails on one broken storage, so the retry leaves it out.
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

// waitTask waits for a Proxmox VE task started by a call that returned (task, err), and fails if
// the task did. go-proxmox's own Wait reports only that the task ended.
func waitTask(ctx context.Context, task *proxmox.Task, err error, timeout time.Duration) error {
	if err != nil {
		return fmt.Errorf("starting a Proxmox VE task: %w", err)
	}
	if task == nil {
		return nil
	}
	deadline := time.NewTimer(timeout)
	defer deadline.Stop()
	for interval := pve.PollFirst; ; interval = pve.Backoff(interval) {
		if err := task.Ping(ctx); err != nil {
			return fmt.Errorf("task %s: %w", task.UPID, err)
		}
		if task.IsCompleted {
			if task.IsFailed {
				failed := &pve.TaskError{UPID: string(task.UPID), ExitStatus: task.ExitStatus}
				if log, logErr := task.Log(ctx, 0, pve.TaskLogRead); logErr == nil {
					failed.Log = pve.TaskLogEnd(log)
				}
				return failed
			}
			return nil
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

var macRE = regexp.MustCompile(`(?i)=([0-9a-f]{2}(:[0-9a-f]{2}){5})`)

func macAddress(net0 string) (string, error) {
	m := macRE.FindStringSubmatch(net0)
	if m == nil {
		return "", fmt.Errorf("no MAC address in net0 %q", net0)
	}
	return strings.ToLower(m[1]), nil
}

// NetworkConfig renders the NoCloud network-config (version 2) for a VM being baked.
func NetworkConfig(mac string, n *Network) string {
	var sb strings.Builder
	fmt.Fprintf(&sb, "version: 2\nethernets:\n  bake0:\n    match:\n      macaddress: %q\n", mac)
	if n == nil {
		sb.WriteString("    dhcp4: true\n")
		return sb.String()
	}
	// The default route as a prefix: cloud-init's NetworkManager renderer, the one on EL, refuses
	// the word default and brings up no network at all.
	anywhere := netip.PrefixFrom(netip.IPv4Unspecified(), 0)
	if n.Gateway.Is6() {
		anywhere = netip.PrefixFrom(netip.IPv6Unspecified(), 0)
	}
	fmt.Fprintf(&sb, "    addresses: [%q]\n    routes:\n      - to: %s\n        via: %s\n", n.Address.String(), anywhere, n.Gateway)
	if len(n.DNS) > 0 {
		dns := make([]string, len(n.DNS))
		for i, d := range n.DNS {
			dns[i] = d.String()
		}
		fmt.Fprintf(&sb, "    nameservers:\n      addresses: [%s]\n", strings.Join(dns, ", "))
	}
	return sb.String()
}

// oldOnItsNode tells whether a VM made at made is older than olderThan by its node's own clock,
// which made is read from and which may differ from the caller's by hours. A node whose clock
// cannot be read leaves the VM alone.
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
