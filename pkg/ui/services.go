package ui

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	clusterv1 "sigs.k8s.io/cluster-api/api/core/v1beta2"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/kubehenge/kubehenge/pkg/provisioner"
)

type servicesView struct {
	Exists   bool             `json:"exists"`
	Cluster  *servicesCluster `json:"cluster,omitempty"`
	State    string           `json:"state,omitempty"`
	Message  string           `json:"message,omitempty"`
	Address  string           `json:"address,omitempty"`
	Hostname string           `json:"hostname,omitempty"`
	CA       string           `json:"ca,omitempty"`
	Registry *registryView    `json:"registry,omitempty"`
	Clients  []servicesClient `json:"clients,omitempty"`
	Metrics  *sharedView      `json:"metrics,omitempty"`
	Logs     *sharedView      `json:"logs,omitempty"`
	ArgoCD   *sharedArgoCD    `json:"argocd,omitempty"`
	Backups  *storeView       `json:"backups,omitempty"`
	Scanning string           `json:"scanning,omitempty"`
	Defaults servicesDefaults `json:"defaults"`
}

type sharedArgoCD struct {
	Offered bool           `json:"offered"`
	Clients []sharedClient `json:"clients,omitempty"`
}

type servicesCluster struct {
	Namespace string `json:"namespace"`
	Name      string `json:"name"`
}

type registryView struct {
	Enabled bool   `json:"enabled"`
	SizeGiB int    `json:"sizeGiB,omitempty"`
	Address string `json:"address,omitempty"`
}

type storeView struct {
	Enabled bool              `json:"enabled"`
	SizeGiB int               `json:"sizeGiB,omitempty"`
	State   string            `json:"state,omitempty"`
	Message string            `json:"message,omitempty"`
	Address string            `json:"address,omitempty"`
	Clients []servicesCluster `json:"clients,omitempty"`
}

type sharedView struct {
	State   string         `json:"state"`
	Address string         `json:"address"`
	SizeGiB int            `json:"sizeGiB,omitempty"`
	Clients []sharedClient `json:"clients"`
}

type sharedClient struct {
	Namespace string `json:"namespace"`
	Name      string `json:"name"`
	Connected bool   `json:"connected,omitempty"`
	Message   string `json:"message,omitempty"`
	State     string `json:"state,omitempty"`
	LastError string `json:"lastError,omitempty"`
}

type servicesDefaults struct {
	Name         string `json:"name"`
	Distribution string `json:"distribution"`
	Nodes        int    `json:"nodes"`
	MemoryMiB    int    `json:"memoryMiB"`
	Cores        int    `json:"cores"`
	RegistryGiB  int    `json:"registryGiB"`
	BackupsGiB   int    `json:"backupsGiB"`
}

type registryPushView struct {
	Registry   string `json:"registry"`
	Repository string `json:"repository"`
	Username   string `json:"username"`
	Password   string `json:"password"`
	CA         string `json:"ca"`
}

const (
	noServices        = "there are no shared services"
	servicesMemoryMiB = 5120
	servicesCores     = 3
)

var defaultServices = servicesDefaults{
	Name: "services", Distribution: "talos", Nodes: 1, MemoryMiB: servicesMemoryMiB, Cores: servicesCores, RegistryGiB: provisioner.DefaultRegistryGiB,
	BackupsGiB: provisioner.DefaultStoreGiB,
}

func (s *Server) serviceRoutes(mux router) {
	mux.HandleFunc("GET /api/services", s.managed(s.showServices))
	mux.HandleFunc("GET /api/services/push", s.managed(s.showRegistryPush))
	mux.HandleFunc("DELETE /api/services", s.managed(s.forgetServices))
	mux.HandleFunc("GET /api/services/plan", s.managed(s.showServicesPlan))
	mux.HandleFunc("POST /api/clusters/{namespace}/{name}/services-apply", s.managed(s.applyServices))
}

func (s *Server) showServices(w http.ResponseWriter, r *http.Request, u user) {
	clusters := &clusterv1.ClusterList{}
	if err := u.kube.List(r.Context(), clusters); err != nil {
		s.kubeError(w, r, err)
		return
	}
	record, found, err := provisioner.ReadServices(r.Context(), u.kube, s.ClassNamespace)
	if err != nil {
		s.kubeError(w, r, err)
		return
	}
	var kept *provisioner.ServicesRecord
	if found {
		kept = &record
	}
	holder := provisioner.ServicesHolder(clusters.Items, s.ClassNamespace)
	view := servicesOf(holder, kept)
	if going := provisioner.ServicesGoing(clusters.Items, s.ClassNamespace); holder == nil && kept != nil && going != nil {
		view.State = provisioner.ServicesDeleting
		view.Cluster = &servicesCluster{Namespace: going.Namespace, Name: going.Name}
	}
	seen, err := s.seenClusters(r.Context(), u, clusters.Items)
	if err != nil {
		s.proxmoxError(w, r, err)
		return
	}
	view.Clients = servicesClients(seen)
	if kept != nil {
		view.Metrics = sharedOf(kept.Metrics, kept.MetricsURL(), seen, func(s provisioner.SharedServices) bool { return s.Metrics })
		view.Logs = sharedOf(kept.Logs, kept.LogsURL(), seen, func(s provisioner.SharedServices) bool { return s.Logs })
		view.Scanning = kept.Scanning
	}
	if holder != nil {
		metrics, logs := provisioner.SharedDisks(holder)
		if view.Metrics != nil {
			view.Metrics.SizeGiB = metrics
		}
		if view.Logs != nil {
			view.Logs.SizeGiB = logs
		}
	}
	view.ArgoCD = sharedArgoCDOf(holder, seen)
	if view.Backups != nil && view.Cluster != nil {
		key := client.ObjectKey{Namespace: view.Cluster.Namespace, Name: view.Cluster.Name}
		for _, c := range provisioner.StoreClients(seen, s.ClassNamespace, key) {
			view.Backups.Clients = append(view.Backups.Clients, servicesCluster{Namespace: c.Namespace, Name: c.Name})
		}
	}
	writeJSON(w, http.StatusOK, view)
}

func sharedOf(state, address string, clusters []clusterv1.Cluster, wants func(provisioner.SharedServices) bool) *sharedView {
	if state == "" {
		return nil
	}
	view := &sharedView{State: state, Address: address, Clients: []sharedClient{}}
	for i := range clusters {
		c := &clusters[i]
		if shared, _, err := provisioner.SharedServicesOf(c); err != nil || !wants(shared) {
			continue
		}
		sender := sharedClient{Namespace: c.Namespace, Name: c.Name}
		if condition := meta.FindStatusCondition(c.Status.Conditions, provisioner.ServicesSending); condition != nil {
			sender.Connected, sender.Message = condition.Status == metav1.ConditionTrue, condition.Message
		}
		view.Clients = append(view.Clients, sender)
	}
	return view
}

// seenClusters keeps the lists of who uses a service to the clusters the user may see.
func (s *Server) seenClusters(ctx context.Context, u user, clusters []clusterv1.Cluster) ([]clusterv1.Cluster, error) {
	var using []clusterv1.Cluster
	for i := range clusters {
		c := &clusters[i]
		if shared, _, err := provisioner.SharedServicesOf(c); provisioner.ChoosesShared(c) || (err == nil && shared != (provisioner.SharedServices{})) || provisioner.UsesStore(c) ||
			meta.FindStatusCondition(c.Status.Conditions, provisioner.ServicesConnectedCondition) != nil {
			using = append(using, *c)
		}
	}
	if len(using) == 0 {
		return nil, nil
	}
	all, err := s.Accounts.AllPrivileges(ctx, u.ticket)
	if err != nil {
		return nil, fmt.Errorf("reading the user's rights: %w", err)
	}
	visible, err := s.visibleClusters(ctx, u, using, all)
	if err != nil {
		return nil, err
	}
	keys := visibleKeys(visible)
	return slices.DeleteFunc(using, func(c clusterv1.Cluster) bool { return !keys[clusterKey(c.Namespace, c.Name)] }), nil
}

func sharedArgoCDOf(holder *clusterv1.Cluster, clusters []clusterv1.Cluster) *sharedArgoCD {
	view := &sharedArgoCD{Offered: provisioner.OffersSharedArgoCD(holder)}
	for i := range clusters {
		if c := &clusters[i]; provisioner.ChoosesShared(c) {
			view.Clients = append(view.Clients, sharedClientOf(c))
		}
	}
	if !view.Offered && len(view.Clients) == 0 {
		return nil
	}
	slices.SortFunc(view.Clients, func(a, b sharedClient) int {
		return cmp.Or(strings.Compare(a.Namespace, b.Namespace), strings.Compare(a.Name, b.Name))
	})
	return view
}

func sharedClientOf(c *clusterv1.Cluster) sharedClient {
	row := sharedClient{Namespace: c.Namespace, Name: c.Name, State: "Waiting"}
	if cond := meta.FindStatusCondition(c.Status.Conditions, provisioner.SharedArgoCDCondition); cond != nil {
		row.State = cond.Reason
		if cond.Status != metav1.ConditionTrue {
			row.LastError = cond.Message
		}
	}
	if cond := meta.FindStatusCondition(c.Status.Conditions, provisioner.GitOpsNotSyncedCondition); cond != nil {
		row.LastError = cond.Message
	}
	return row
}

func servicesOf(holder *clusterv1.Cluster, record *provisioner.ServicesRecord) servicesView {
	view := servicesView{Exists: holder != nil, Defaults: defaultServices}
	if record != nil {
		view.Cluster = &servicesCluster{Namespace: record.Cluster.Namespace, Name: record.Cluster.Name}
		view.State, view.Message = record.State, record.Message
		view.Address, view.Hostname, view.CA = record.Address, record.Hostname, record.CA
		view.Registry = &registryView{Enabled: !record.RegistryOff(), Address: record.Registry()}
		view.Backups = storeOf(record)
	}
	if holder == nil {
		if record != nil {
			view.State, view.Message = provisioner.ServicesLost, ""
		}
		return view
	}
	if record == nil || record.Cluster != client.ObjectKeyFromObject(holder) {
		view.State, view.Message = provisioner.ServicesSettingUp, ""
	}
	view.Cluster = &servicesCluster{Namespace: holder.Namespace, Name: holder.Name}
	if host, set, err := provisioner.ServicesOf(holder); err == nil && set {
		if view.Registry == nil {
			view.Registry = &registryView{}
		}
		view.Registry.Enabled, view.Registry.SizeGiB = host.Registry.Enabled, host.Registry.GiB()
		if view.Backups == nil {
			view.Backups = &storeView{}
		}
		view.Backups.Enabled, view.Backups.SizeGiB = host.Backups.Enabled, host.Backups.GiB()
	}
	return view
}

func (s *Server) offerStore(ctx context.Context, u user, views []classView) {
	clusters := &clusterv1.ClusterList{}
	record, found, err := provisioner.ReadServices(ctx, u.kube, s.ClassNamespace)
	if err != nil || !found || u.kube.List(ctx, clusters) != nil {
		return
	}
	if provisioner.StoreHolder(clusters.Items, s.ClassNamespace) == nil {
		return
	}
	for i := range views {
		var targets []provisioner.BackupTarget
		if raw := views[i].Annotations[provisioner.BackupTargetsAnnotation]; raw != "" && json.Unmarshal([]byte(raw), &targets) != nil {
			continue
		}
		if slices.ContainsFunc(targets, func(t provisioner.BackupTarget) bool { return t.Name == provisioner.ServicesTargetName }) {
			continue
		}
		raw, err := json.Marshal(append(targets, record.Target()))
		if err != nil {
			continue
		}
		if views[i].Annotations == nil {
			views[i].Annotations = map[string]string{}
		}
		views[i].Annotations[provisioner.BackupTargetsAnnotation] = string(raw)
	}
}

func (s *Server) storeExists(ctx context.Context, u user) bool {
	clusters := &clusterv1.ClusterList{}
	if u.kube.List(ctx, clusters) != nil {
		return false
	}
	return provisioner.StoreHolder(clusters.Items, s.ClassNamespace) != nil
}

func storeOf(record *provisioner.ServicesRecord) *storeView {
	store := &storeView{State: record.StoreState, Message: record.StoreMessage}
	if record.StoreState != "" && record.StoreState != provisioner.ServicesOff {
		store.Enabled, store.Address = true, record.Store()
	}
	return store
}

func (s *Server) showRegistryPush(w http.ResponseWriter, r *http.Request, u user) {
	if !s.require(w, r, u, "/", setupPrivileges...) {
		return
	}
	record, found, err := provisioner.ReadServices(r.Context(), u.kube, s.ClassNamespace)
	if err != nil {
		s.kubeError(w, r, err)
		return
	}
	if !found {
		writeError(w, http.StatusNotFound, noServices)
		return
	}
	secret := &corev1.Secret{}
	if err := u.kube.Get(r.Context(), client.ObjectKey{Namespace: s.ClassNamespace, Name: provisioner.ServicesName}, secret); err != nil {
		s.kubeError(w, r, err)
		return
	}
	s.Log.InfoContext(r.Context(), "showed the registry's push password", "user", u.ticket.Username)
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusOK, registryPushView{
		Registry: record.Registry(), Repository: record.Registry() + "/local", Username: provisioner.ServicesPushUser,
		Password: string(secret.Data[provisioner.ServicesPasswordKey]), CA: record.CA,
	})
}

func (s *Server) forgetServices(w http.ResponseWriter, r *http.Request, u user) {
	if !s.require(w, r, u, "/", setupPrivileges...) {
		return
	}
	err := provisioner.ForgetServices(r.Context(), u.kube, u.kube, s.ClassNamespace, s.ClassNamespace)
	var inUse provisioner.ServicesInUseError
	switch {
	case errors.As(err, &inUse):
		writeError(w, http.StatusConflict, inUse.Error())
		return
	case err != nil:
		s.kubeError(w, r, err)
		return
	}
	s.Log.InfoContext(r.Context(), "removed the shared services' address and CA", "user", u.ticket.Username)
	w.WriteHeader(http.StatusNoContent)
}
