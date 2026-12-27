package ui

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/netip"
	"slices"
	"strconv"
	"strings"

	clusterv1 "sigs.k8s.io/cluster-api/api/core/v1beta2"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/kubehenge/kubehenge/pkg/provisioner"
	"github.com/kubehenge/kubehenge/pkg/templates"
)

// proposalRequest is what a person chooses of a new cluster. All but Name and Distribution may be
// left out.
type proposalRequest struct {
	Name                 string   `json:"name"`
	Distribution         string   `json:"distribution"`
	Version              string   `json:"version"`
	NodeOS               string   `json:"nodeOS"`
	ControlPlaneReplicas *int32   `json:"controlPlaneReplicas"`
	WorkerReplicas       *int32   `json:"workerReplicas"`
	Namespace            string   `json:"namespace"`
	Bridge               string   `json:"bridge"`
	Storage              string   `json:"storage"`
	TimeZone             string   `json:"timeZone"`
	Endpoint             string   `json:"endpoint"`
	Addresses            []string `json:"addresses"`
	// Gateway is the nodes' gateway with the prefix length, such as 192.0.2.1/24.
	Gateway string   `json:"gateway"`
	DNS     []string `json:"dns"`
}

type proposalChoice struct {
	Field  string `json:"field"`
	Value  string `json:"value"`
	Reason string `json:"reason"`
}

// proposalQuestion is what only the person can answer, or an administrator must do first. Field is
// the proposalRequest's it is about.
type proposalQuestion struct {
	Field    string   `json:"field"`
	Question string   `json:"question"`
	Answers  []string `json:"answers,omitempty"`
}

// proposalView is the create request proposed. It is complete once it has no questions.
type proposalView struct {
	Cluster   createRequest      `json:"cluster"`
	Choices   []proposalChoice   `json:"choices"`
	Questions []proposalQuestion `json:"questions"`
}

const (
	haControlPlanes = 3
	givenReason     = "given"
	// The wizard's upgrade window.
	upgradeWindowStart   = "02:00"
	upgradeWindowMinutes = 240
)

// proposal is a proposalView being built.
type proposal struct {
	proposalView

	in    proposalRequest
	class *clusterv1.ClusterClass
	view  classView
}

func (p *proposal) choose(field, value, reason string) {
	p.Choices = append(p.Choices, proposalChoice{Field: field, Value: value, Reason: reason})
}

func (p *proposal) ask(field, question string, answers ...string) {
	p.Questions = append(p.Questions, proposalQuestion{Field: field, Question: question, Answers: answers})
}

func (p *proposal) variable(name string) *classVariable {
	i := slices.IndexFunc(p.view.Variables, func(v classVariable) bool { return v.Name == name })
	if i < 0 {
		return nil
	}
	return &p.view.Variables[i]
}

// set gives the request a variable, where the class defines it.
func (p *proposal) set(name string, value any) {
	if p.variable(name) == nil {
		return
	}
	// Strings, numbers and maps of them always marshal.
	raw, err := json.Marshal(value)
	if err == nil {
		p.Cluster.Variables[name] = raw
	}
}

// proposeCluster answers a create request for a new cluster, each value chosen as the wizard
// chooses it, and what is left to ask. It writes nothing.
func (s *Server) proposeCluster(w http.ResponseWriter, r *http.Request, u user) {
	ctx, cancel := context.WithTimeout(r.Context(), createTimeout)
	defer cancel()
	ctx = context.WithValue(ctx, nodesReadKey{}, &nodesRead{})
	r = r.WithContext(ctx)
	if s.refuseCreate(w, r, u) {
		return
	}
	p := &proposal{Choices: []proposalChoice{}, Questions: []proposalQuestion{}}
	if !readJSON(w, r, &p.in) || !s.startProposal(w, r, u, p) {
		return
	}
	if !s.proposeRelease(w, r, p) {
		return
	}
	if err := s.proposeAddOns(ctx, u, p); err != nil {
		s.kubeError(w, r, err)
		return
	}
	if err := s.proposeNetwork(ctx, u, p); err != nil {
		s.proxmoxError(w, r, err)
		return
	}
	if err := s.proposeStorage(ctx, u, p); err != nil {
		s.proxmoxError(w, r, err)
		return
	}
	controlPlane, worker, err := provisioner.ProposedMachines(s.newCluster(u, &p.Cluster), p.class)
	if err != nil {
		s.kubeError(w, r, err)
		return
	}
	p.setMachine("controlPlaneMachine", controlPlane)
	p.setMachine("workerMachine", worker)
	writeJSON(w, http.StatusOK, p.proposalView)
}

func (p *proposal) setMachine(name string, m provisioner.Machine) {
	if p.variable(name) != nil {
		p.set(name, m)
		p.choose(name, strconv.Itoa(m.Cores)+" cores, "+strconv.Itoa(m.MemoryMiB)+" MiB, "+strconv.Itoa(m.DiskGiB)+" GiB disk", "default, with room for add-ons")
	}
}

// startProposal checks the name, distribution, counts, namespace and the user's rights, reads the
// class and sets the node counts, or answers the request.
func (s *Server) startProposal(w http.ResponseWriter, r *http.Request, u user, p *proposal) bool {
	in := &p.in
	p.Cluster = createRequest{
		Name: in.Name, Class: provisioner.ClassPrefix + in.Distribution, Namespace: in.Namespace,
		ControlPlaneReplicas: 1, WorkerReplicas: 1, Variables: map[string]json.RawMessage{},
	}
	controlPlanesReason, workersReason := "fewer than three online nodes", "default"
	if in.ControlPlaneReplicas != nil {
		p.Cluster.ControlPlaneReplicas, controlPlanesReason = *in.ControlPlaneReplicas, givenReason
	}
	if in.WorkerReplicas != nil {
		p.Cluster.WorkerReplicas, workersReason = *in.WorkerReplicas, givenReason
	}
	// The version is checked once one is chosen.
	check := p.Cluster
	check.Version = provisioner.VersionExample(templates.Distribution(in.Distribution))
	if msg := check.invalid(); msg != "" {
		writeError(w, http.StatusUnprocessableEntity, msg)
		return false
	}
	if in.TimeZone != "" {
		if err := provisioner.CheckTimeZone(in.TimeZone); err != nil {
			writeError(w, http.StatusUnprocessableEntity, err.Error())
			return false
		}
	}
	if _, ok := s.createNamespace(w, r, &p.Cluster, u); !ok || !s.require(w, r, u, s.workloadPoolPath(), privChange) {
		return false
	}
	p.class = &clusterv1.ClusterClass{}
	if err := u.kube.Get(r.Context(), client.ObjectKey{Namespace: s.ClassNamespace, Name: p.Cluster.Class}, p.class); err != nil {
		s.kubeError(w, r, err)
		return false
	}
	p.view = s.classView(r.Context(), p.class, in.Distribution)
	nodes, err := s.visibleNodes(r, u)
	if err != nil {
		s.proxmoxError(w, r, err)
		return false
	}
	online := 0
	for _, n := range nodes {
		if n.Online {
			online++
		}
	}
	if in.ControlPlaneReplicas == nil && online >= haControlPlanes {
		p.Cluster.ControlPlaneReplicas, controlPlanesReason = haControlPlanes, "three or more online nodes"
	}
	namespaceReason := "your first"
	if in.Namespace != "" {
		namespaceReason = givenReason
	}
	p.choose("namespace", p.Cluster.Namespace, namespaceReason)
	p.choose("controlPlaneReplicas", strconv.Itoa(int(p.Cluster.ControlPlaneReplicas)), controlPlanesReason)
	p.choose("workerReplicas", strconv.Itoa(int(p.Cluster.WorkerReplicas)), workersReason)
	return true
}

// proposeRelease sets the node OS or Talos release and the Kubernetes version, and asks about the
// VM template where the class has none for them, or answers the request.
func (s *Server) proposeRelease(w http.ResponseWriter, r *http.Request, p *proposal) bool {
	ctx := r.Context()
	dist := p.in.Distribution
	nodeOS, osReason := templates.DefaultNodeOS, "default"
	if i := slices.IndexFunc(p.view.NodeOSes, func(o nodeOSChoice) bool { return o.Default }); i >= 0 {
		nodeOS = p.view.NodeOSes[i].NodeOS
	}
	if p.in.NodeOS != "" {
		given, err := templates.ParseNodeOS(p.in.NodeOS)
		if err != nil {
			writeError(w, http.StatusUnprocessableEntity, err.Error())
			return false
		}
		nodeOS, osReason = given, givenReason
	}
	if len(p.view.NodeOSes) > 0 {
		p.set(provisioner.NodeOSVariable, nodeOS)
		p.choose(provisioner.NodeOSVariable, nodeOS.String(), osReason)
	}
	var offered versionsView
	if dist == string(templates.Kubeadm) {
		offered = s.kubeadmVersions(ctx, nodeOS)
	} else {
		offered = s.publishedVersions(ctx, dist)
	}
	version, reason := p.in.Version, givenReason
	if version == "" {
		version, reason = offered.Stable, "stable release"
	}
	if version == "" && len(offered.Versions) > 0 {
		version, reason = offered.Versions[0], "newest offered"
	}
	talos := ""
	if dist == string(templates.Talos) {
		talos, version, reason = p.proposeTalos(offered.Versions, version, reason)
	}
	missing := provisioner.MissingTemplate(p.class, dist, cmp.Or(talos, version), nodeOS)
	if missing != "" {
		field := "version"
		if len(p.view.NodeOSes) > 0 && provisioner.MissingTemplate(p.class, dist, "", nodeOS) != "" {
			field = provisioner.NodeOSVariable
		}
		p.ask(field, missing)
	}
	if version == "" {
		if missing == "" {
			p.ask("version", cmp.Or(offered.Error, "no version offered"))
		}
		return true
	}
	p.Cluster.Version = version
	p.choose("version", version, reason)
	return true
}

// proposeTalos picks the newest Talos release with a template, and a version it runs.
func (p *proposal) proposeTalos(offered []string, version, reason string) (string, string, string) {
	talos := ""
	releases := provisioner.ClassTalosTemplates(p.class)
	if len(releases) > 0 {
		talos = releases[0]
		p.set(provisioner.TalosVersionVariable, talos)
		p.choose(provisioner.TalosVersionVariable, talos, "newest with a template")
	}
	if p.in.Version == "" && version != "" && !talosRuns(talos, version) {
		if i := slices.IndexFunc(offered, func(v string) bool { return talosRuns(talos, v) }); i >= 0 {
			return talos, offered[i], "newest the Talos release runs"
		}
	}
	return talos, version, reason
}

func talosRuns(release, version string) bool {
	_, unknown := templates.TalosKubernetesMinors(release)
	return unknown != nil || templates.TalosRunsKubernetes(release, version) == nil
}

// proposeAddOns sets what the wizard switches on by itself.
func (s *Server) proposeAddOns(ctx context.Context, u user, p *proposal) error {
	zone := p.proposeZone()
	p.proposeCNI()
	p.set("firewall", map[string]any{"enabled": true})
	oidc := json.RawMessage("[]")
	if v := p.variable(oidcVariable); v != nil && v.Schema.Default != nil {
		oidc = v.Schema.Default.Raw
	}
	p.set(oidcVariable, oidc)
	window := map[string]any{"start": upgradeWindowStart, "durationMinutes": upgradeWindowMinutes, "timeZone": zone}
	p.set("upgrades", map[string]any{"mode": "patch", "window": window})
	if len(p.view.RegistryMirrors) > 0 {
		p.set("registryMirrors", p.view.RegistryMirrors)
	}
	s.proposeBackups(ctx, u, p, zone)

	var list clusterv1.ClusterList
	if err := u.kube.List(ctx, &list); err != nil {
		return fmt.Errorf("listing the clusters: %w", err)
	}
	if provisioner.RancherCluster(list.Items, s.ClassNamespace) == nil {
		p.set("rancher", map[string]any{"register": false})
	}
	return nil
}

func (p *proposal) proposeZone() string {
	zone, reason := p.in.TimeZone, givenReason
	if zone == "" {
		zone, reason = p.view.Annotations[siteTimeZoneAnnotation], "site setting"
	}
	if zone == "" {
		zone, reason = provisioner.DefaultTimeZone, "no site setting"
	}
	p.choose("timeZone", zone, reason)
	return zone
}

func (p *proposal) proposeCNI() {
	cni := p.variable("cni")
	if cni == nil {
		return
	}
	var raw []byte
	if d := cni.Schema.Default; d != nil {
		raw = d.Raw
	} else if cni.Required && len(cni.Schema.Enum) > 0 {
		raw = cni.Schema.Enum[0].Raw
	}
	var name string
	if json.Unmarshal(raw, &name) == nil && name != "" {
		p.set("cni", name)
		p.choose("cni", name, "default")
	}
}

// proposeBackups switches backups and etcd snapshots on, to the class's first target.
func (s *Server) proposeBackups(ctx context.Context, u user, p *proposal, zone string) {
	// The controller refuses backups of a class whose targets do not read.
	targets, _ := provisioner.BackupTargets(p.class)
	target := ""
	if i := slices.IndexFunc(targets, func(t provisioner.BackupTarget) bool { return t.Name != "" && t.Bucket != "" }); i >= 0 {
		target = targets[i].Name
	}
	const onByDefault, needsKey = "on by default", "Needs a storage access key"
	stored := targetKeys(ctx, s.currentKube(), s.Namespace)
	if target != "" && p.variable("backups") != nil {
		// As the wizard does for those who may: the cluster takes the target's key.
		shared := false
		if held, err := s.Accounts.Privileges(ctx, u.ticket, "/"); err == nil && stored[target] && !u.ownKeys {
			shared = !slices.ContainsFunc(setupPrivileges, func(p string) bool { return !held[p] })
		}
		why := onByDefault
		if stored != nil && !shared {
			why = needsKey
		}
		p.set("backups", provisioner.DefaultBackups(target, zone, shared))
		p.choose("backups", target, why)
	}
	why := onByDefault
	if target != "" && stored != nil && !stored[target] {
		why = needsKey
	}
	if p.variable("etcdSnapshots") != nil {
		p.set("etcdSnapshots", provisioner.DefaultEtcdSnapshots(target, zone))
		p.choose("etcdSnapshots", cmp.Or(target, "backup volume"), why)
	}
}

func (s *Server) proposeStorage(ctx context.Context, u user, p *proposal) error {
	if p.in.Storage != "" {
		p.set("storage", p.in.Storage)
		p.choose("storage", p.in.Storage, givenReason)
		return nil
	}
	storages, err := s.userStorages(ctx, u)
	if err != nil {
		return err
	}
	allowed := classChoices(p.class, "storage")
	var usable []string
	for i := range storages {
		name := storages[i].Storage.Storage
		if storages[i].Usable && !slices.Contains(usable, name) && (allowed == nil || slices.Contains(allowed, name)) {
			usable = append(usable, name)
		}
	}
	if len(usable) != 1 {
		p.ask("storage", "choose a storage", usable...)
		return nil
	}
	p.set("storage", usable[0])
	p.choose("storage", usable[0], "the only usable one")
	return nil
}

// nodeBridges are the bridges of the online nodes the user sees. A node whose bridges cannot be
// read offers none, as in the wizard.
func (s *Server) nodeBridges(ctx context.Context, u user) ([]bridgeView, error) {
	nodes, err := s.Accounts.Nodes(ctx, u.ticket)
	if err != nil {
		return nil, fmt.Errorf("listing the nodes: %w", err)
	}
	var all []bridgeView
	for _, n := range nodes {
		if !n.Online {
			continue
		}
		bridges, err := s.userBridges(ctx, u, n.Node)
		if err != nil {
			s.Log.WarnContext(ctx, "reading the bridges", "node", n.Node, "error", err)
			continue
		}
		for i := range bridges {
			bridges[i].Node = n.Node
		}
		all = append(all, bridges...)
	}
	return all, nil
}

// chosenBridge is the bridge given, else the only one usable, else the first usable one a node
// reaches its gateway through, else none, with those usable.
func chosenBridge(p *proposal, bridges []bridgeView) (string, string, []string) {
	allowed := classChoices(p.class, "network", "bridge")
	var usable []string
	for i := range bridges {
		name := bridges[i].Bridge.Bridge
		if bridges[i].Usable && !slices.Contains(usable, name) && (allowed == nil || slices.Contains(allowed, name)) {
			usable = append(usable, name)
		}
	}
	// A bridge the class allows and no node lists is offered too.
	for _, name := range allowed {
		if !slices.ContainsFunc(bridges, func(b bridgeView) bool { return b.Bridge.Bridge == name }) {
			usable = append(usable, name)
		}
	}
	switch {
	case p.in.Bridge != "":
		return p.in.Bridge, givenReason, usable
	case len(usable) == 1:
		return usable[0], "the only usable one", usable
	}
	for _, name := range usable {
		if slices.ContainsFunc(bridges, func(b bridgeView) bool { return b.Bridge.Bridge == name && (b.Gateway != "" || b.Gateway6 != "") }) {
			return name, "reaches the gateway", usable
		}
	}
	return "", "", usable
}

func (s *Server) proposeNetwork(ctx context.Context, u user, p *proposal) error {
	bridges, err := s.nodeBridges(ctx, u)
	if err != nil {
		return err
	}
	bridge, reason, usable := chosenBridge(p, bridges)
	if bridge == "" {
		p.ask("bridge", "choose a bridge", usable...)
		return nil
	}
	p.choose("bridge", bridge, reason)
	on := bridgeOn(bridges, bridge)
	gateway, prefix, ok := p.proposeGateway(&on)
	if !ok {
		return nil
	}
	dns, search := s.proposeDNS(ctx, u, p, on.Node)
	endpoint, addresses, err := s.proposeAddresses(ctx, u, p, &on, gateway, prefix)
	if err != nil {
		return err
	}
	network := map[string]any{"bridge": bridge, "addresses": addresses, "prefix": prefix, "gateway": gateway, "dnsServers": dns}
	if v := p.variable("network"); v != nil {
		if _, ok := v.Schema.Properties["ipFamilies"]; ok {
			network["ipFamilies"] = []string{familyNameIPv4}
		}
	}
	if len(search) > 0 {
		network["searchDomains"] = search
	}
	p.set("network", network)
	if endpoint != "" {
		p.set("controlPlaneEndpoint", endpoint)
	}
	return nil
}

// bridgeOn is the bridge on a node where it reaches a gateway, else on any node that has it.
func bridgeOn(bridges []bridgeView, name string) bridgeView {
	var on bridgeView
	for i := range bridges {
		b := &bridges[i]
		if b.Bridge.Bridge != name {
			continue
		}
		if b.Gateway != "" || b.Gateway6 != "" {
			return *b
		}
		if on.Node == "" {
			on = *b
		}
	}
	return on
}

// defaultPrefix is the wizard's prefix length where the bridge gives none.
const defaultPrefix = 24

// proposeGateway is the gateway and prefix length given, else the bridge's. It is false when the one
// given does not read.
func (p *proposal) proposeGateway(on *bridgeView) (string, int, bool) {
	gateway, prefix, reason := on.Gateway, defaultPrefix, "the bridge's network"
	if network, err := netip.ParsePrefix(on.CIDR); err == nil {
		prefix = network.Bits()
	}
	if p.in.Gateway != "" {
		given, err := netip.ParsePrefix(p.in.Gateway)
		if err != nil || !given.Addr().Is4() {
			p.ask("gateway", "give the gateway as ADDRESS/PREFIX, such as 192.0.2.1/24")
			return "", 0, false
		}
		gateway, prefix, reason = given.Addr().String(), given.Bits(), givenReason
	}
	if gateway == "" {
		p.ask("gateway", "no gateway known on the bridge. Give ADDRESS/PREFIX")
	} else {
		p.choose("gateway", gateway+"/"+strconv.Itoa(prefix), reason)
	}
	return gateway, prefix, true
}

// proposeDNS are the DNS servers, those given or the node's, and the search domains.
func (s *Server) proposeDNS(ctx context.Context, u user, p *proposal, node string) ([]string, []string) {
	var search []string
	dns, reason := p.in.DNS, givenReason
	if node != "" {
		// A user who may not read a node's resolver is asked for one.
		if resolver, err := s.Accounts.DNS(ctx, u.ticket, node); err == nil {
			search = strings.Fields(strings.ReplaceAll(resolver.Search, ",", " "))
			if len(dns) == 0 {
				reason = "the node's"
				dns = slices.DeleteFunc(slices.Clone(resolver.Servers), func(a string) bool {
					ip, err := netip.ParseAddr(a)
					return err != nil || !ip.Is4()
				})
			}
		}
	}
	if len(dns) > 0 {
		p.choose("dns", strings.Join(dns, ", "), reason)
	} else {
		p.ask("dns", "no IPv4 DNS server known")
	}
	if len(p.view.SearchDomains) > 0 {
		search = p.view.SearchDomains
	}
	return dns, search
}

// proposeAddresses are the API address and the node addresses: those given, else found free.
func (s *Server) proposeAddresses(ctx context.Context, u user, p *proposal, on *bridgeView, gateway string, prefix int) (string, []string, error) {
	endpoint, addresses := p.in.Endpoint, p.in.Addresses
	endpointReason, addressesReason := givenReason, givenReason
	if endpoint == "" || len(addresses) == 0 {
		free, run, err := s.freeForProposal(ctx, u, p, on, gateway, prefix)
		if err != nil {
			return "", nil, err
		}
		if endpoint == "" && free != "" {
			endpoint, endpointReason = free, "free, no host answers"
		}
		if len(addresses) == 0 && run != "" {
			addresses, addressesReason = []string{run}, "free, no host answers"
		}
	}
	if endpoint != "" {
		p.choose("endpoint", endpoint, endpointReason)
	} else {
		p.ask("endpoint", "no free API address found")
	}
	if len(addresses) > 0 {
		p.choose("addresses", strings.Join(addresses, ", "), addressesReason)
	} else {
		p.ask("addresses", "no free node addresses found")
	}
	return endpoint, addresses, nil
}

// freeForProposal is an API address and node addresses free on the bridge's network, found as the
// free-address route finds them, each "" when there is none.
func (s *Server) freeForProposal(ctx context.Context, u user, p *proposal, on *bridgeView, gateway string, prefix int) (string, string, error) {
	if on.Node == "" || gateway == "" {
		return "", "", nil
	}
	v4, _, err := s.bridgeNetworks(ctx, u, on.Node, on.Bridge.Bridge)
	if err != nil {
		return "", "", err
	}
	v4 = searchedIn(v4, familyNameIPv4, gateway, prefix)
	if !v4.network.IsValid() {
		return "", "", nil
	}
	taken, err := s.takenAddresses(ctx, on.Bridge.Bridge, 0)
	if err != nil {
		return "", "", err
	}
	taken = append(taken, s.knownHosts(ctx, u)...)
	// What was given is not suggested again. An entry that does not read is refused at create.
	for _, entry := range append(slices.Clone(p.in.Addresses), p.in.Endpoint) {
		if given, err := provisioner.AddressSpans([]string{entry}); err == nil {
			taken = append(taken, given...)
		}
	}
	endpoint, run := s.suggest(ctx, v4, taken, int(p.Cluster.ControlPlaneReplicas+p.Cluster.WorkerReplicas)+1)
	return endpoint, run, nil
}
