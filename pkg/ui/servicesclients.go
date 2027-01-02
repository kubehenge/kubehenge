package ui

import (
	"encoding/json"
	"maps"
	"net/http"
	"slices"
	"strings"

	"k8s.io/apimachinery/pkg/api/meta"
	clusterv1 "sigs.k8s.io/cluster-api/api/core/v1beta2"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/kubehenge/kubehenge/pkg/provisioner"
)

type servicesClient struct {
	Namespace string `json:"namespace"`
	Name      string `json:"name"`
	Registry  bool   `json:"registry"`
	State     string `json:"state,omitempty"`
	Message   string `json:"message,omitempty"`
}

type servicesPlanRow struct {
	servicesClient

	// Variables are the cluster's variables a tick changes, as stored: a change replaces each as a whole.
	Variables map[string]json.RawMessage `json:"variables,omitempty"`
	// Generation is the cluster's when the variables were read, for the change made on them.
	Generation int64 `json:"generation"`
	// Live says the nodes take the change while they run.
	Live  bool           `json:"live"`
	Own   string         `json:"own,omitempty"`
	Ticks []servicesTick `json:"ticks,omitempty"`
}

type variableFields map[string]map[string]any

type servicesTick struct {
	Service   string         `json:"service"`
	On        bool           `json:"on"`
	Start     bool           `json:"start"`
	Why       string         `json:"why,omitempty"`
	MemoryMiB int            `json:"memoryMiB,omitempty"`
	Set       variableFields `json:"set,omitempty"`
	Unset     variableFields `json:"unset,omitempty"`
}

func servicesClientOf(c *clusterv1.Cluster) servicesClient {
	row := servicesClient{Namespace: c.Namespace, Name: c.Name}
	if shared, _, err := provisioner.SharedServicesOf(c); err == nil {
		row.Registry = shared.Registry
	}
	if cond := meta.FindStatusCondition(c.Status.Conditions, provisioner.ServicesConnectedCondition); cond != nil {
		row.State, row.Message = cond.Reason, cond.Message
	}
	return row
}

func servicesClients(clusters []clusterv1.Cluster) []servicesClient {
	var out []servicesClient
	for i := range clusters {
		if row := servicesClientOf(&clusters[i]); row.Registry || row.State != "" {
			out = append(out, row)
		}
	}
	return out
}

func (s *Server) showServicesPlan(w http.ResponseWriter, r *http.Request, u user) {
	if !s.require(w, r, u, "/", setupPrivileges...) {
		return
	}
	clusters := &clusterv1.ClusterList{}
	if err := u.kube.List(r.Context(), clusters); err != nil {
		s.kubeError(w, r, err)
		return
	}
	record, _, err := provisioner.ReadServices(r.Context(), u.kube, s.ClassNamespace)
	if err != nil {
		s.kubeError(w, r, err)
		return
	}
	hosted := func(c clusterv1.Cluster) bool {
		return c.Labels[clusterv1.ProviderNameLabel] != "" || c.Namespace == s.ClassNamespace || !c.Spec.Topology.IsDefined() ||
			provisioner.HostsServices(&c) || record.Cluster == client.ObjectKeyFromObject(&c)
	}
	holder := provisioner.ServicesHolder(clusters.Items, s.ClassNamespace)
	if holder == nil && record.Address != "" {
		record.State = provisioner.ServicesLost
	}
	offers := planOffers{record: &record, argoCD: provisioner.OffersSharedArgoCD(holder), store: provisioner.StoreHolder(clusters.Items, s.ClassNamespace) != nil}
	classes, err := s.classesByName(r.Context(), u.kube)
	if err != nil {
		s.kubeError(w, r, err)
		return
	}
	others := slices.DeleteFunc(clusters.Items, hosted)
	rows := make([]servicesPlanRow, len(others))
	for i := range others {
		rows[i] = planServices(&offers, &others[i], classes[others[i].Spec.Topology.ClassRef.Name])
	}
	slices.SortFunc(rows, func(a, b servicesPlanRow) int { return strings.Compare(a.Namespace+"/"+a.Name, b.Namespace+"/"+b.Name) })
	writeJSON(w, http.StatusOK, rows)
}

type planOffers struct {
	record        *provisioner.ServicesRecord
	argoCD, store bool
}

const (
	monitoringVariable = "monitoring"
	logsVariable       = "logs"
	backupsVariable    = "backups"
	scanningVariable   = "scanning"
	enabledKey         = "enabled"

	whySetElsewhere = "Set in cluster settings"
	whyNoMemory     = "Not enough memory"
)

func planServices(offers *planOffers, c *clusterv1.Cluster, class *clusterv1.ClusterClass) servicesPlanRow {
	row := servicesPlanRow{servicesClient: servicesClientOf(c), Generation: c.Generation, Live: provisioner.IsTalosCluster(c), Variables: map[string]json.RawMessage{}}
	for _, v := range c.Spec.Topology.Variables {
		switch v.Name {
		case provisioner.SharedServicesVariable, monitoringVariable, logsVariable, backupsVariable, gitopsVariable, scanningVariable:
			row.Variables[v.Name] = v.Value.Raw
		}
	}
	shared, _, err := provisioner.SharedServicesOf(c)
	if err != nil {
		return row
	}
	row.Ticks = append(row.Ticks, registryTick(offers.record, c, &row))
	if offers.record.Metrics != "" || shared.Metrics {
		row.Ticks = append(row.Ticks, sendingTick("metrics", shared.Metrics, monitoringVariable))
	}
	if offers.record.Logs != "" || shared.Logs {
		row.Ticks = append(row.Ticks, sendingTick("logs", shared.Logs, monitoringVariable, logsVariable))
	}
	if offers.argoCD || provisioner.ChoosesShared(c) {
		row.Ticks = append(row.Ticks, argoCDTick(c))
	}
	if offers.store || provisioner.UsesStore(c) {
		row.Ticks = append(row.Ticks, backupsTick(c))
	}
	if offers.record.Scanning != "" || scans(c) {
		row.Ticks = append(row.Ticks, scanningTick(c))
	}
	fitTicks(row.Ticks, c, class)
	return row
}

func registryTick(record *provisioner.ServicesRecord, c *clusterv1.Cluster, row *servicesPlanRow) servicesTick {
	tick := sharedTick("registry", row.Registry)
	var shared map[string]any
	err := json.Unmarshal(row.Variables[provisioner.SharedServicesVariable], &shared)
	wanted, said := shared["registry"].(bool)
	explicitly := err == nil && said && !wanted
	asked := c.DeepCopy()
	if err = provisioner.AskForRegistry(asked); err != nil {
		tick.Why = capitalised(err.Error())
		return tick
	}
	mirrors, err := provisioner.ServiceMirrorsFor(asked, record)
	switch {
	case err != nil:
		tick.Why = capitalised(err.Error())
	case !record.RegistryServes():
		tick.Why = "No registry is running"
	case len(mirrors) == 0:
		tick.Why = "Own mirrors cover every registry"
	default:
		if provisioner.HasOwnMirrors(c) {
			row.Own = "Own mirrors stay"
		}
	}
	tick.Start = tick.On || (tick.Why == "" && !explicitly)
	return tick
}

func sharedTick(service string, on bool) servicesTick {
	return servicesTick{
		Service: service, On: on, Start: on,
		Set:   variableFields{provisioner.SharedServicesVariable: {service: true}},
		Unset: variableFields{provisioner.SharedServicesVariable: {service: false}},
	}
}

func sendingTick(service string, on bool, addons ...string) servicesTick {
	tick := sharedTick(service, on)
	for _, addon := range addons {
		tick.Set[addon] = map[string]any{enabledKey: true}
	}
	return tick
}

func argoCDTick(c *clusterv1.Cluster) servicesTick {
	tick := servicesTick{Service: "argocd", Set: variableFields{gitopsVariable: {enabledKey: true, "engine": "shared"}}}
	var gitops provisioner.GitOps
	for _, v := range c.Spec.Topology.Variables {
		if v.Name == gitopsVariable && json.Unmarshal(v.Value.Raw, &gitops) != nil {
			return tick
		}
	}
	switch {
	case provisioner.ChoosesShared(c):
		tick.On, tick.Start, tick.Why = true, true, whySetElsewhere
	case meta.IsStatusConditionTrue(c.Status.Conditions, provisioner.OwnApplicationsCondition):
		tick.Why = "Has its own Argo CD Applications"
	case gitops.Repository.URL == "":
		tick.Why = "Needs a Git repository"
	}
	return tick
}

func backupsTick(c *clusterv1.Cluster) servicesTick {
	tick := servicesTick{Service: backupsVariable, Set: variableFields{backupsVariable: {enabledKey: true, "target": provisioner.ServicesTargetName}}}
	var backups provisioner.Backups
	for _, v := range c.Spec.Topology.Variables {
		if v.Name == backupsVariable && json.Unmarshal(v.Value.Raw, &backups) != nil {
			return tick
		}
	}
	switch {
	case provisioner.UsesStore(c):
		tick.On, tick.Start, tick.Why = true, true, whySetElsewhere
	case backups.Enabled:
		tick.Why = "Backs up elsewhere"
	default:
		tick.Start = true
	}
	return tick
}

func scans(c *clusterv1.Cluster) bool {
	var scanning provisioner.Scanning
	for _, v := range c.Spec.Topology.Variables {
		if v.Name == scanningVariable && json.Unmarshal(v.Value.Raw, &scanning) != nil {
			return false
		}
	}
	return scanning.Enabled
}

func scanningTick(c *clusterv1.Cluster) servicesTick {
	tick := servicesTick{Service: scanningVariable, Start: true, Set: variableFields{scanningVariable: {enabledKey: true}}}
	if scans(c) {
		tick.On, tick.Why = true, whySetElsewhere
	}
	return tick
}

// fitTicks ticks what fits on top of the ticks before it, as one change sets them all.
func fitTicks(ticks []servicesTick, c *clusterv1.Cluster, class *clusterv1.ClusterClass) {
	together := c
	for i := range ticks {
		tick := &ticks[i]
		if tick.On || tick.Why != "" {
			continue
		}
		start := tick.Start || tick.Service == "metrics" || tick.Service == "logs"
		if class == nil {
			tick.Start = start
			continue
		}
		more, err := provisioner.MoreAddonMemory(c, withFields(c, tick.Set), class)
		if err != nil {
			tick.Why, tick.Start = whyNoMemory, false
			continue
		}
		tick.MemoryMiB = more
		if start {
			next := withFields(together, tick.Set)
			if _, err = provisioner.MoreAddonMemory(together, next, class); err != nil {
				start = false
			} else {
				together = next
			}
		}
		tick.Start = start
	}
}

func withFields(c *clusterv1.Cluster, set variableFields) *clusterv1.Cluster {
	changed := c.DeepCopy()
	for name, fields := range set {
		value := map[string]any{}
		for _, v := range changed.Spec.Topology.Variables {
			if v.Name == name && json.Unmarshal(v.Value.Raw, &value) != nil {
				return changed
			}
		}
		maps.Copy(value, fields)
		if raw, err := json.Marshal(value); err == nil {
			setVariable(changed, name, raw)
		}
	}
	return changed
}

func (s *Server) applyServices(w http.ResponseWriter, r *http.Request, u user) {
	c, _, ok := s.cluster(w, r, u, privChange)
	if !ok {
		return
	}
	patched := c.DeepCopy()
	if patched.Annotations == nil {
		patched.Annotations = map[string]string{}
	}
	patched.Annotations[provisioner.ApplyServicesAnnotation] = "true"
	if err := u.kube.Patch(r.Context(), patched, client.MergeFrom(c)); err != nil {
		s.kubeError(w, r, err)
		return
	}
	s.Log.InfoContext(r.Context(), "asked to apply the shared services now", "user", u.ticket.Username, "cluster", c.Namespace+"/"+c.Name)
	w.WriteHeader(http.StatusAccepted)
}
