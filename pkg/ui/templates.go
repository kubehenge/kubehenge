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

type MakeTemplate func(ctx context.Context, t *pve.Ticket, b templates.Builder, tpl *templates.Template) (vmid int, err error)

type templateView struct {
	VMID     int           `json:"vmid"`
	Node     string        `json:"node"`
	Name     string        `json:"name"`
	Tags     []string      `json:"tags"`
	Line     string        `json:"line"`
	Build    string        `json:"build,omitempty"`
	Built    *time.Time    `json:"built,omitempty"`
	Newest   bool          `json:"newest,omitempty"`
	Older    bool          `json:"older,omitempty"`
	InUse    string        `json:"inUse,omitempty"`
	NodeOS   string        `json:"nodeOS,omitempty"`
	Unused   bool          `json:"unused,omitempty"`
	Hardware *hardwareView `json:"hardware,omitempty"`
	Rollout  *rolloutView  `json:"rollout,omitempty"`
}

type rolloutView struct {
	Clusters []string `json:"clusters"`
	Why      string   `json:"why,omitempty"`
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

type hardwareView struct {
	CPUType  string `json:"cpuType"`
	SSD      bool   `json:"ssd"`
	Discard  bool   `json:"discard"`
	IOThread bool   `json:"ioThread"`
	NUMA     bool   `json:"numa"`
}

type downTemplateView struct {
	VMID int    `json:"vmid"`
	Node string `json:"node"`
	Name string `json:"name,omitempty"`
}

type templatesView struct {
	Templates []templateView         `json:"templates"`
	Down      []downTemplateView     `json:"down"`
	Unread    []downTemplateView     `json:"unread"`
	Job       *appliance.JobView     `json:"job,omitempty"`
	Blocked   map[string]block       `json:"blocked,omitempty"`
	Refresh   *refreshView           `json:"refresh,omitempty"`
	NodeOSes  []templates.NodeOSInfo `json:"nodeOSes"`
}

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

type leftOut struct{ down, unread []downTemplateView }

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

type templateUsers map[string][]string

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
	Distribution      string   `json:"distribution"`
	KubernetesVersion string   `json:"kubernetesVersion,omitempty"`
	TalosVersion      string   `json:"talosVersion,omitempty"`
	NodeOS            string   `json:"nodeOS,omitempty"`
	Node              string   `json:"node"`
	Storage           string   `json:"storage"`
	ImportStorage     string   `json:"importStorage"`
	ISOStorage        string   `json:"isoStorage,omitempty"`
	Bridge            string   `json:"bridge"`
	VLAN              int      `json:"vlan,omitempty"`
	BuildAddress      string   `json:"buildAddress,omitempty"`
	BuildGateway      string   `json:"buildGateway,omitempty"`
	BuildDNS          []string `json:"buildDNS,omitempty"`
	CPUType           string   `json:"cpuType,omitempty"`
	SSD               *bool    `json:"ssd,omitempty"`
	Discard           *bool    `json:"discard,omitempty"`
	IOThread          *bool    `json:"ioThread,omitempty"`
	NUMA              *bool    `json:"numa,omitempty"`
}

var proxmoxName = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]*$`)

func ValidProxmoxName(s string) bool { return proxmoxName.MatchString(s) }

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
	if req.Bridge != "" || req.VLAN != 0 || req.BuildAddress != "" || req.BuildGateway != "" || len(req.BuildDNS) > 0 {
		problems = append(problems, "Network: a template build has no network. Leave it out.")
	}
	return problems
}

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
	if t.Refreshed() {
		var err error
		if t, err = t.Build(s.now()); err != nil {
			writeError(w, http.StatusInternalServerError, err.Error())
			return
		}
	}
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
