package ui

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"net/http"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	clusterv1 "sigs.k8s.io/cluster-api/api/core/v1beta2"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/kubehenge/kubehenge/pkg/appliance"
	"github.com/kubehenge/kubehenge/pkg/provisioner"
	"github.com/kubehenge/kubehenge/pkg/pve"
	"github.com/kubehenge/kubehenge/pkg/templates"
)

// MakeTemplate builds a template with a user's session. The builder comes without its client and
// sources, which this adds.
type MakeTemplate func(ctx context.Context, t *pve.Ticket, b templates.Builder, tpl *templates.Template) (vmid int, err error)

type templateView struct {
	VMID int      `json:"vmid"`
	Node string   `json:"node"`
	Name string   `json:"name"`
	Tags []string `json:"tags"`
	// Line is the template a build is one of, with Build its tag and Built when it was made. A
	// Talos template has neither.
	Line  string     `json:"line"`
	Build string     `json:"build,omitempty"`
	Built *time.Time `json:"built,omitempty"`
	// Newest is the line's newest build that is not older, which new machines are cloned from once it is offered.
	Newest bool `json:"newest,omitempty"`
	// Older says its kernel is older than the previous build's, so no cluster moves to it.
	Older bool `json:"older,omitempty"`
	// InUse names the clusters that clone from it, comma separated. They keep it from being deleted.
	InUse string `json:"inUse,omitempty"`
	// NodeOS is the operating system its machines run, such as AlmaLinux 10. A Talos template has
	// none.
	NodeOS string `json:"nodeOS,omitempty"`
	// Unused says its tags name no template line, as an old build's do: no new machine is cloned
	// from it. Only a Talos template has no node OS and is used.
	Unused bool `json:"unused,omitempty"`
	// Hardware is what its clones carry over from it. A template made before Kubehenge recorded
	// it has none.
	Hardware *hardwareView `json:"hardware,omitempty"`
	// Rollout is what Roll out now does, for a build clusters clone from a line of. It is absent
	// where no cluster does.
	Rollout *rolloutView `json:"rollout,omitempty"`
}

// rolloutView is the clusters a roll out of a build moves, and why it cannot start now.
type rolloutView struct {
	// Clusters are those that move, as namespace/name.
	Clusters []string `json:"clusters"`
	// Why is set while the rollout cannot start.
	Why string `json:"why,omitempty"`
}

func clusterNames(keys []client.ObjectKey) []string {
	names := make([]string, len(keys))
	for i, k := range keys {
		names[i] = k.String()
	}
	return names
}

func rolloutOf(plan provisioner.RolloutPlan) *rolloutView {
	if len(plan.Using) == 0 {
		return nil
	}
	v := &rolloutView{Clusters: clusterNames(plan.Move)}
	switch {
	case len(plan.Move) == 0:
		v.Why = "Nothing to move"
	case len(plan.Busy) > 0:
		v.Why = "Busy: " + strings.Join(clusterNames(plan.Busy), ", ")
	}
	return v
}

// rolloutPlan reads what rolling out the build of template t does, for a build clusters may be
// moved to: one that is made, not older and has a template line.
func (s *Server) rolloutPlan(ctx context.Context, t *templateView, soak time.Duration) (provisioner.RolloutPlan, error) {
	if t.Built == nil || t.Older || t.Unused {
		return provisioner.RolloutPlan{}, nil
	}
	plan, err := provisioner.PlanRollout(ctx, s.currentKube(), s.ClassNamespace, t.Tags, t.Build, soak, s.now())
	if err != nil {
		return provisioner.RolloutPlan{}, fmt.Errorf("finding the clusters that clone from %s: %w", t.Line, err)
	}
	return plan, nil
}

// hardwareView is a template's recorded hardware, which the build dialog sets.
type hardwareView struct {
	CPUType  string `json:"cpuType"`
	SSD      bool   `json:"ssd"`
	Discard  bool   `json:"discard"`
	IOThread bool   `json:"ioThread"`
	NUMA     bool   `json:"numa"`
}

// downTemplateView is a template of the pool on a node that is down, which Proxmox VE cannot read
// anything of but its tags.
type downTemplateView struct {
	VMID int    `json:"vmid"`
	Node string `json:"node"`
	// Name is empty where Proxmox VE's resource view has none for a VM on a down node.
	Name string `json:"name,omitempty"`
}

type templatesView struct {
	Templates []templateView `json:"templates"`
	// Down are the templates left out of Templates because their node is down.
	Down []downTemplateView `json:"down"`
	// Unread are the templates left out of Templates because their configuration could not be read.
	Unread []downTemplateView `json:"unread"`
	Job    *appliance.JobView `json:"job,omitempty"`
	// Blocked are the actions that cannot start now, each with why (applianceBlocks).
	Blocked map[string]block `json:"blocked,omitempty"`
	// Refresh is the weekly build, when it is on.
	Refresh *refreshView `json:"refresh,omitempty"`
	// NodeOSes are those templates can be built of, and those not released yet.
	NodeOSes []templates.NodeOSInfo `json:"nodeOSes"`
}

// templatesReady checks that this is an appliance whose management cluster, which made the
// template pool, exists, and that the user may look after it.
func (s *Server) templatesReady(w http.ResponseWriter, r *http.Request, u user) bool {
	if s.Appliance == nil || s.MakeTemplate == nil {
		writeError(w, http.StatusNotFound, "this interface does not build templates. Use kubehenge template create")
		return false
	}
	if s.currentKube() == nil {
		writeError(w, http.StatusConflict, "set up the management cluster first")
		return false
	}
	return s.require(w, r, u, "/", setupPrivileges...)
}

func (s *Server) listTemplates(w http.ResponseWriter, r *http.Request, u user) {
	if !s.templatesReady(w, r, u) {
		return
	}
	// Read before the list, so that a build shown as finished is in it: the page polls slowly once
	// no build runs.
	job := s.Appliance.TemplateJob()
	list, left, err := s.templates(r.Context(), u.ticket)
	if err != nil {
		s.proxmoxError(w, r, err)
		return
	}
	state, err := s.refreshState(r.Context(), s.currentKube())
	if err != nil {
		s.kubeError(w, r, err)
		return
	}
	older, err := provisioner.OlderBuilds(r.Context(), s.currentKube(), s.ClassNamespace)
	if err != nil {
		s.kubeError(w, r, err)
		return
	}
	for i := range list {
		list[i].Older = list[i].Built != nil && slices.ContainsFunc(older[templates.LineKey(list[i].Tags)], list[i].Built.Equal)
	}
	// Machines clone from the newest build that is not older, so an older one never carries the mark.
	newest := map[string]time.Time{}
	for i := range list {
		if t := &list[i]; t.Built != nil && !t.Older && t.Built.After(newest[templates.LineKey(t.Tags)]) {
			newest[templates.LineKey(t.Tags)] = *t.Built
		}
	}
	for i := range list {
		list[i].Newest = list[i].Built != nil && !list[i].Older && list[i].Built.Equal(newest[templates.LineKey(list[i].Tags)])
	}
	needs, err := s.templateNeeds(r.Context(), list, state.soak())
	if err != nil {
		s.kubeError(w, r, err)
		return
	}
	for i := range list {
		list[i].InUse = needs.of(list[i].Tags)
		plan, err := s.rolloutPlan(r.Context(), &list[i], state.soak())
		if err != nil {
			s.kubeError(w, r, err)
			return
		}
		list[i].Rollout = rolloutOf(plan)
	}
	writeJSON(w, http.StatusOK, templatesView{Templates: list, Down: left.down, Unread: left.unread, Job: job, Blocked: s.applianceBlocks(true), Refresh: state.view(s.now()), NodeOSes: templates.NodeOSes()})
}

// leftOut are the templates left out of the list, those on a down node and those unread.
type leftOut struct{ down, unread []downTemplateView }

// templates lists the VM templates in the template pool, each build beside its line's others,
// newest first. Those on a node that is down are returned apart, and fail nothing.
func (s *Server) templates(ctx context.Context, t *pve.Ticket) ([]templateView, leftOut, error) {
	members, err := s.Accounts.Templates(ctx, t, templatePool)
	if err != nil {
		return nil, leftOut{}, fmt.Errorf("the templates in pool %s: %w", templatePool, err)
	}
	list := []templateView{}
	down := []downTemplateView{}
	unread := []downTemplateView{}
	for i := range members {
		m := &members[i]
		if m.Unread {
			unread = append(unread, downTemplateView{VMID: m.VMID, Node: m.Node, Name: m.Name})
			continue
		}
		if m.Down {
			down = append(down, downTemplateView{VMID: m.VMID, Node: m.Node, Name: m.Name})
			continue
		}
		v := templateView{VMID: m.VMID, Node: m.Node, Name: m.Name, Tags: templates.ParseTags(m.Tags), Line: m.Name}
		if o, ok := templates.NodeOSOf(v.Tags); ok {
			v.NodeOS = provisioner.NodeOSTitle(o)
		} else if !slices.ContainsFunc(v.Tags, func(tag string) bool { return strings.HasPrefix(tag, "talos-") }) {
			v.Unused = true
		}
		if hw, ok := templates.HardwareOfNotes(m.Notes); ok {
			v.Hardware = &hardwareView{CPUType: hw.CPUType, SSD: hw.SSD, Discard: hw.Discard, IOThread: hw.IOThread, NUMA: hw.NUMA}
		}
		if at, built := templates.BuildOf(v.Tags); built {
			v.Build, v.Built = templates.BuildTag(at), &at
			v.Line = strings.TrimSuffix(m.Name, "-"+v.Build)
		}
		list = append(list, v)
	}
	slices.SortFunc(list, func(a, b templateView) int {
		if c := strings.Compare(a.Line, b.Line); c != 0 || a.Built == nil || b.Built == nil {
			return c
		}
		return b.Built.Compare(*a.Built)
	})
	slices.SortFunc(down, func(a, b downTemplateView) int { return a.VMID - b.VMID })
	slices.SortFunc(unread, func(a, b downTemplateView) int { return a.VMID - b.VMID })
	return list, leftOut{down: down, unread: unread}, nil
}

// templateUsers tells, by a template's tags, which clusters clone from it: the build of each line
// their machines run that their node image time picks. During an upgrade a kubeadm cluster runs two
// lines, the Kubernetes version it leaves and the one it goes to.
type templateUsers map[string][]string

// of names the clusters that clone from the template with these tags, or is "".
func (t templateUsers) of(tags []string) string {
	return strings.Join(t[tagsKey(tags)], ", ")
}

func (t templateUsers) record(tags []string, c *clusterv1.Cluster) {
	key, name := tagsKey(tags), c.Namespace+"/"+c.Name
	if !slices.Contains(t[key], name) {
		t[key] = append(t[key], name)
	}
}

func tagsKey(tags []string) string {
	return strings.Join(templates.NormaliseTags(tags), ";")
}

// addTalos records the template of the Talos release a cluster's new machines boot. A cluster that
// names none clones nothing.
func (t templateUsers) addTalos(c *clusterv1.Cluster) {
	version, err := provisioner.TalosImage(c)
	if err != nil {
		return
	}
	if line, err := provisioner.TalosLine(version); err == nil {
		t.record(line, c)
	}
}

func (s *Server) templateNeeds(ctx context.Context, list []templateView, soak time.Duration) (templateUsers, error) {
	builds := listedBuilds(list)
	kube := s.currentKube()
	var clusters clusterv1.ClusterList
	if err := kube.List(ctx, &clusters); err != nil {
		return nil, fmt.Errorf("listing the clusters: %w", err)
	}
	users := templateUsers{}
	for i := range clusters.Items {
		c := &clusters.Items[i]
		if !provisioner.Owns(c, s.ClassNamespace) {
			continue
		}
		if !provisioner.RefreshesNodes(c) {
			users.addTalos(c)
			continue
		}
		if err := users.add(ctx, kube, c, builds, soak); err != nil {
			return nil, err
		}
	}
	return users, nil
}

// listedBuilds are the times of the listed builds by line, oldest first, as the ClusterClasses
// record them.
func listedBuilds(list []templateView) provisioner.NodeImageBuilds {
	builds := provisioner.NodeImageBuilds{}
	for i := range list {
		if t := &list[i]; t.Built != nil && !t.Older {
			key := templates.LineKey(t.Tags)
			builds[key] = append(builds[key], *t.Built)
		}
	}
	for key := range builds {
		slices.SortFunc(builds[key], time.Time.Compare)
	}
	return builds
}

// add records the build of each line a cluster's machines run that its node image time picks.
func (t templateUsers) add(ctx context.Context, kube client.Client, c *clusterv1.Cluster, builds provisioner.NodeImageBuilds, soak time.Duration) error {
	since, err := provisioner.NodeImageTime(c)
	if err != nil {
		return fmt.Errorf("reading cluster %s/%s's node image time: %w", c.Namespace, c.Name, err)
	}
	versions, err := machineVersions(ctx, kube, c)
	if err != nil {
		return err
	}
	dist, _ := distribution(c.Spec.Topology.ClassRef.Name)
	nodeOS, err := provisioner.ClusterNodeOS(c)
	if err != nil {
		return fmt.Errorf("reading cluster %s/%s's node OS: %w", c.Namespace, c.Name, err)
	}
	for _, v := range versions {
		line, lineErr := provisioner.MachineLine(dist, v, nodeOS)
		if lineErr != nil {
			continue
		}
		if at, ok := builds.Pick(line, since, soak); ok {
			t.record(append(slices.Clone(line), templates.BuildTag(at)), c)
		}
	}
	return nil
}

// machineVersions are a cluster's Kubernetes version and each of its machines'.
func machineVersions(ctx context.Context, kube client.Client, c *clusterv1.Cluster) ([]string, error) {
	versions := []string{c.Spec.Topology.Version}
	var machines clusterv1.MachineList
	if err := kube.List(ctx, &machines, client.InNamespace(c.Namespace), client.MatchingLabels{clusterv1.ClusterNameLabel: c.Name}); err != nil {
		return nil, fmt.Errorf("listing cluster %s/%s's machines: %w", c.Namespace, c.Name, err)
	}
	for i := range machines.Items {
		if v := machines.Items[i].Spec.Version; v != "" && !slices.Contains(versions, v) {
			versions = append(versions, v)
		}
	}
	return versions, nil
}

type templateRequest struct {
	// Distribution is rke2, k3s, kubeadm or talos.
	Distribution      string `json:"distribution"`
	KubernetesVersion string `json:"kubernetesVersion,omitempty"`
	TalosVersion      string `json:"talosVersion,omitempty"`
	// NodeOS is the node OS as one word, such as almalinux-10. Empty means the default. Talos is
	// its own OS and takes none.
	NodeOS        string   `json:"nodeOS,omitempty"`
	Node          string   `json:"node"`
	Storage       string   `json:"storage"`
	ImportStorage string   `json:"importStorage"`
	ISOStorage    string   `json:"isoStorage,omitempty"`
	Bridge        string   `json:"bridge"`
	VLAN          int      `json:"vlan,omitempty"`
	BuildAddress  string   `json:"buildAddress,omitempty"`
	BuildGateway  string   `json:"buildGateway,omitempty"`
	BuildDNS      []string `json:"buildDNS,omitempty"`
	// CPUType and the options that follow are the hardware the clones keep. Unset, they are the
	// newest build's, else the default.
	CPUType  string `json:"cpuType,omitempty"`
	SSD      *bool  `json:"ssd,omitempty"`
	Discard  *bool  `json:"discard,omitempty"`
	IOThread *bool  `json:"ioThread,omitempty"`
	NUMA     *bool  `json:"numa,omitempty"`
}

var proxmoxName = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]*$`)

// ValidProxmoxName tells whether s is a node, storage, bridge or pool name as the interface takes it.
func ValidProxmoxName(s string) bool { return proxmoxName.MatchString(s) }

// placementProblems are what is wrong with where the build runs and the network it has.
func (req *templateRequest) placementProblems() []string {
	var problems []string
	for _, f := range [...]struct{ label, value string }{
		{"Node", req.Node}, {"Template disk", req.Storage}, {"Downloaded image", req.ImportStorage},
	} {
		if !proxmoxName.MatchString(f.value) {
			problems = append(problems, f.label+": choose one")
		}
	}
	if req.ISOStorage != "" && !proxmoxName.MatchString(req.ISOStorage) {
		problems = append(problems, "Cloud-init image: choose a storage")
	}
	// Every build is offline, from what the appliance downloaded.
	if req.Bridge != "" || req.VLAN != 0 || req.BuildAddress != "" || req.BuildGateway != "" || len(req.BuildDNS) > 0 {
		problems = append(problems, "Network: a template build has no network. Leave it out.")
	}
	return problems
}

// planRequest is the template's plan for the distribution and node OS asked for, and what is wrong
// with them.
func (req *templateRequest) planRequest() (templates.Request, []string) {
	var problems []string
	plan := templates.Request{NodeOS: templates.DefaultNodeOS}
	switch req.Distribution {
	case string(templates.RKE2), string(templates.K3s):
		plan.Distribution = templates.Distribution(req.Distribution)
	case string(templates.Kubeadm):
		plan.Distribution, plan.KubernetesVersion = templates.Kubeadm, req.KubernetesVersion
	case string(templates.Talos):
		plan = templates.Request{Distribution: templates.Talos, TalosVersion: req.TalosVersion}
		if req.NodeOS != "" {
			problems = append(problems, "Node OS: Talos is its own OS")
		}
	default:
		problems = append(problems, "For: RKE2, k3s, kubeadm or Talos")
	}
	if req.NodeOS != "" && plan.Distribution != templates.Talos {
		o, err := templates.ParseNodeOS(req.NodeOS)
		if err == nil {
			_, _, err = templates.Available(o)
		}
		if err != nil {
			problems = append(problems, "Node OS: "+err.Error())
		}
		plan.NodeOS = o
	}
	return plan, problems
}

func (req *templateRequest) builder() (templates.Builder, templates.Template, error) {
	problems := req.placementProblems()
	plan, planProblems := req.planRequest()
	problems = append(problems, planProblems...)
	if err := templates.ValidateCPUType(req.CPUType); err != nil {
		problems = append(problems, "CPU type: "+err.Error())
	}
	if len(problems) > 0 {
		slices.Sort(problems)
		return templates.Builder{}, templates.Template{}, errors.New(strings.Join(problems, ". "))
	}
	t, err := templates.Plan(&plan)
	if err != nil {
		return templates.Builder{}, templates.Template{}, fmt.Errorf("the template: %w", err)
	}
	b := templates.Builder{
		Node: req.Node, Storage: req.Storage, ImportStorage: req.ImportStorage, ISOStorage: req.ISOStorage,
		Pool:     templatePool,
		Hardware: templates.HardwareChoice{CPUType: req.CPUType, SSD: req.SSD, Discard: req.Discard, IOThread: req.IOThread, NUMA: req.NUMA},
	}
	return b, t, nil
}

// signedRelease refuses a kubeadm template of a Kubernetes release that images.sh would refuse for
// want of Kubernetes' signature, and gives the line to show when the registry did not say.
func (s *Server) signedRelease(w http.ResponseWriter, r *http.Request, distribution, version string) (string, bool) {
	if s.Signatures == nil || distribution != string(templates.Kubeadm) {
		return "", true
	}
	note, err := s.Signatures.Check(r.Context(), version)
	if err != nil {
		writeError(w, http.StatusUnprocessableEntity, "Kubernetes version: "+err.Error())
		return "", false
	}
	if note != "" {
		s.Log.WarnContext(r.Context(), note, "version", version)
	}
	return note, true
}

type templateBuild struct {
	builder  templates.Builder
	template templates.Template
	note     string
}

func (s *Server) buildable(w http.ResponseWriter, r *http.Request, u user, req *templateRequest) (*templateBuild, bool) {
	if !s.templatesReady(w, r, u) {
		return nil, false
	}
	b, t, err := req.builder()
	if err != nil {
		writeError(w, http.StatusUnprocessableEntity, err.Error())
		return nil, false
	}
	note, signed := s.signedRelease(w, r, req.Distribution, req.KubernetesVersion)
	if !signed {
		return nil, false
	}
	return &templateBuild{builder: b, template: t, note: note}, true
}

func (s *Server) createTemplate(w http.ResponseWriter, r *http.Request, u user) {
	var req templateRequest
	if !readJSON(w, r, &req) {
		return
	}
	build, ok := s.buildable(w, r, u, &req)
	if !ok {
		return
	}
	b, t, note := build.builder, build.template, build.note
	// Each build is a template of its own, which clusters move to inside their windows. A Talos
	// release's template is made once: its nodes take updates as Talos releases.
	if t.Refreshed() {
		var err error
		if t, err = t.Build(s.now()); err != nil {
			writeError(w, http.StatusInternalServerError, err.Error())
			return
		}
	}
	// A build takes minutes, so it gets the whole of a fresh ticket's life.
	ticket, err := s.Accounts.Renew(r.Context(), u.ticket)
	if err != nil {
		s.proxmoxError(w, r, err)
		return
	}
	err = s.Appliance.BuildTemplate(ticket, req, func(ctx context.Context, j *appliance.Job) error { //nolint:contextcheck // the build outlives the request on purpose
		if note != "" {
			j.Add(note)
		}
		j.Add(fmt.Sprintf("Building template %s on node %s", t.Name, b.Node))
		b.Log = func(format string, a ...any) { j.Add(fmt.Sprintf(format, a...)) }
		retry := templates.Retry{Log: b.Log}
		vmid, buildErr := retry.Do(ctx, t.Name, func(ctx context.Context) (int, error) { return s.MakeTemplate(ctx, ticket, b, &t) })
		if buildErr != nil {
			return fmt.Errorf("building template %s: %w", t.Name, buildErr)
		}
		j.Add(fmt.Sprintf("Template %s is VM %d", t.Name, vmid))
		s.offerTemplates(ctx, ticket, t.Name)
		return nil
	})
	switch {
	case jobConflict(err):
		writeError(w, http.StatusConflict, err.Error())
		return
	case err != nil:
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	s.Log.InfoContext(r.Context(), "template build started", "user", u.ticket.Username, "template", t.Name, "node", b.Node)
	writeJSON(w, http.StatusAccepted, s.Appliance.TemplateJob())
}

// offerTemplates records the pool's templates on the classes right after a build, which the
// controller would do within its next look. A failure leaves the build done and is logged once.
func (s *Server) offerTemplates(ctx context.Context, ticket *pve.Ticket, name string) {
	kube := s.currentKube()
	if kube == nil || s.OfferTemplates == nil {
		return
	}
	if err := s.OfferTemplates(ctx, kube, ticket); err != nil {
		s.Log.WarnContext(ctx, "template not offered yet, the controller will offer it", "template", name, "error", err)
	}
}

func (s *Server) rollable(w http.ResponseWriter, r *http.Request, u user) (*templateView, provisioner.RolloutPlan, *rolloutView) {
	vmid, err := strconv.Atoi(r.PathValue("vmid"))
	if err != nil || vmid <= 0 {
		writeError(w, http.StatusNotFound, "no such template")
		return nil, provisioner.RolloutPlan{}, nil
	}
	if s.refuseUnanswered(w, r, s.currentKube()) {
		return nil, provisioner.RolloutPlan{}, nil
	}
	if !s.templatesReady(w, r, u) {
		return nil, provisioner.RolloutPlan{}, nil
	}
	list, _, err := s.templates(r.Context(), u.ticket)
	if err != nil {
		s.proxmoxError(w, r, err)
		return nil, provisioner.RolloutPlan{}, nil
	}
	i := slices.IndexFunc(list, func(t templateView) bool { return t.VMID == vmid })
	if i < 0 {
		writeError(w, http.StatusNotFound, "no such template")
		return nil, provisioner.RolloutPlan{}, nil
	}
	state, err := s.refreshState(r.Context(), s.currentKube())
	if err != nil {
		s.kubeError(w, r, err)
		return nil, provisioner.RolloutPlan{}, nil
	}
	// Whether the build is older is the controller's record, which listTemplates reads too.
	older, err := provisioner.OlderBuilds(r.Context(), s.currentKube(), s.ClassNamespace)
	if err != nil {
		s.kubeError(w, r, err)
		return nil, provisioner.RolloutPlan{}, nil
	}
	t := &list[i]
	t.Older = t.Built != nil && slices.ContainsFunc(older[templates.LineKey(t.Tags)], t.Built.Equal)
	if t.Built == nil || t.Older || t.Unused {
		writeError(w, http.StatusConflict, "no cluster moves to "+t.Name)
		return nil, provisioner.RolloutPlan{}, nil
	}
	plan, err := s.rolloutPlan(r.Context(), t, state.soak())
	if err != nil {
		s.kubeError(w, r, err)
		return nil, provisioner.RolloutPlan{}, nil
	}
	view := rolloutOf(plan)
	if view == nil || view.Why != "" {
		writeError(w, http.StatusConflict, cmp.Or(rolloutWhy(view), "no cluster clones from "+t.Line))
		return nil, provisioner.RolloutPlan{}, nil
	}
	return t, plan, view
}

// rollOutTemplate moves the clusters that clone from a build's line and run an older build to it
// now, as the scheduled refresh does inside their windows: it asks the upgrader, which moves each
// once it is settled.
func (s *Server) rollOutTemplate(w http.ResponseWriter, r *http.Request, u user) {
	t, plan, view := s.rollable(w, r, u)
	if view == nil {
		return
	}
	if err := provisioner.RequestRollout(r.Context(), s.currentKube(), plan.Move, t.Build); err != nil {
		s.kubeError(w, r, err)
		return
	}
	s.Log.InfoContext(r.Context(), "template rolled out", "user", u.ticket.Username, "template", t.Name, "clusters", view.Clusters)
	writeJSON(w, http.StatusAccepted, view)
}

func rolloutWhy(v *rolloutView) string {
	if v == nil {
		return ""
	}
	return v.Why
}

func (s *Server) deletableTemplate(w http.ResponseWriter, r *http.Request, u user) (*templateView, bool) {
	vmid, err := strconv.Atoi(r.PathValue("vmid"))
	if err != nil || vmid <= 0 {
		writeError(w, http.StatusNotFound, "no such template")
		return nil, false
	}
	if !s.templatesReady(w, r, u) {
		return nil, false
	}
	list, _, err := s.templates(r.Context(), u.ticket)
	if err != nil {
		s.proxmoxError(w, r, err)
		return nil, false
	}
	i := slices.IndexFunc(list, func(t templateView) bool { return t.VMID == vmid })
	if i < 0 {
		writeError(w, http.StatusNotFound, "no such template")
		return nil, false
	}
	state, err := s.refreshState(r.Context(), s.currentKube())
	if err != nil {
		s.kubeError(w, r, err)
		return nil, false
	}
	needs, err := s.templateNeeds(r.Context(), list, state.soak())
	if err != nil {
		s.kubeError(w, r, err)
		return nil, false
	}
	if c := needs.of(list[i].Tags); c != "" {
		writeError(w, http.StatusConflict, fmt.Sprintf("%s is still used by %s", list[i].Name, c))
		return nil, false
	}
	return &list[i], true
}

func (s *Server) deleteTemplate(w http.ResponseWriter, r *http.Request, u user) {
	t, ok := s.deletableTemplate(w, r, u)
	if !ok {
		return
	}
	if err := s.Accounts.DeleteVM(r.Context(), u.ticket, t.Node, t.VMID); err != nil {
		s.proxmoxError(w, r, err)
		return
	}
	s.Log.InfoContext(r.Context(), "deleted template", "user", u.ticket.Username, "template", t.Name, "vmid", t.VMID)
	w.WriteHeader(http.StatusNoContent)
}
