package ui

import (
	"errors"
	"net/http"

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
	Metrics  *sharedView      `json:"metrics,omitempty"`
	Logs     *sharedView      `json:"logs,omitempty"`
	Defaults servicesDefaults `json:"defaults"`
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

type sharedView struct {
	State   string         `json:"state"`
	Address string         `json:"address"`
	Clients []sharedClient `json:"clients"`
}

type sharedClient struct {
	Namespace string `json:"namespace"`
	Name      string `json:"name"`
	Connected bool   `json:"connected"`
	Message   string `json:"message,omitempty"`
}

type servicesDefaults struct {
	Name         string `json:"name"`
	Distribution string `json:"distribution"`
	Nodes        int    `json:"nodes"`
	MemoryMiB    int    `json:"memoryMiB"`
	Cores        int    `json:"cores"`
	RegistryGiB  int    `json:"registryGiB"`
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
	servicesMemoryMiB = 4096
	servicesCores     = 2
)

var defaultServices = servicesDefaults{
	Name: "services", Distribution: "talos", Nodes: 1, MemoryMiB: servicesMemoryMiB, Cores: servicesCores, RegistryGiB: provisioner.DefaultRegistryGiB,
}

func (s *Server) serviceRoutes(mux router) {
	mux.HandleFunc("GET /api/services", s.managed(s.showServices))
	mux.HandleFunc("GET /api/services/push", s.managed(s.showRegistryPush))
	mux.HandleFunc("DELETE /api/services", s.managed(s.forgetServices))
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
	if kept != nil {
		view.Metrics = sharedOf(kept.Metrics, kept.MetricsURL(), clusters.Items, func(s provisioner.SharedServices) bool { return s.Metrics })
		view.Logs = sharedOf(kept.Logs, kept.LogsURL(), clusters.Items, func(s provisioner.SharedServices) bool { return s.Logs })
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
		if shared, err := provisioner.SharedServicesOf(c); err != nil || !wants(shared) {
			continue
		}
		sender := sharedClient{Namespace: c.Namespace, Name: c.Name}
		if condition := meta.FindStatusCondition(c.Status.Conditions, provisioner.ServicesConnected); condition != nil {
			sender.Connected, sender.Message = condition.Status == metav1.ConditionTrue, condition.Message
		}
		view.Clients = append(view.Clients, sender)
	}
	return view
}

func servicesOf(holder *clusterv1.Cluster, record *provisioner.ServicesRecord) servicesView {
	view := servicesView{Exists: holder != nil, Defaults: defaultServices}
	if record != nil {
		view.Cluster = &servicesCluster{Namespace: record.Cluster.Namespace, Name: record.Cluster.Name}
		view.State, view.Message = record.State, record.Message
		view.Address, view.Hostname, view.CA = record.Address, record.Hostname, record.CA
		view.Registry = &registryView{Enabled: record.State != provisioner.ServicesOff, Address: record.Registry()}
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
	}
	return view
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
