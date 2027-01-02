package ui

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"

	corev1 "k8s.io/api/core/v1"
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
	Registry *registryView    `json:"registry,omitempty"`
	Backups  *storeView       `json:"backups,omitempty"`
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

type storeView struct {
	Enabled bool              `json:"enabled"`
	SizeGiB int               `json:"sizeGiB,omitempty"`
	State   string            `json:"state,omitempty"`
	Message string            `json:"message,omitempty"`
	Address string            `json:"address,omitempty"`
	Clients []servicesCluster `json:"clients,omitempty"`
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
	servicesMemoryMiB = 4096
	servicesCores     = 2
)

var defaultServices = servicesDefaults{
	Name: "services", Distribution: "talos", Nodes: 1, MemoryMiB: servicesMemoryMiB, Cores: servicesCores, RegistryGiB: provisioner.DefaultRegistryGiB,
	BackupsGiB: provisioner.DefaultStoreGiB,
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
	if view.Backups != nil && view.Cluster != nil {
		key := client.ObjectKey{Namespace: view.Cluster.Namespace, Name: view.Cluster.Name}
		for _, c := range provisioner.StoreClients(clusters.Items, s.ClassNamespace, key) {
			view.Backups.Clients = append(view.Backups.Clients, servicesCluster{Namespace: c.Namespace, Name: c.Name})
		}
	}
	writeJSON(w, http.StatusOK, view)
}

func servicesOf(holder *clusterv1.Cluster, record *provisioner.ServicesRecord) servicesView {
	view := servicesView{Exists: holder != nil, Defaults: defaultServices}
	if record != nil {
		view.Cluster = &servicesCluster{Namespace: record.Cluster.Namespace, Name: record.Cluster.Name}
		view.State, view.Message = record.State, record.Message
		view.Address, view.Hostname = record.Address, record.Hostname
		view.Registry = &registryView{Enabled: record.State != provisioner.ServicesOff, Address: record.Registry()}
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
	if storeHolder(clusters.Items, s.ClassNamespace) == nil {
		return
	}
	for i := range views {
		var targets []provisioner.BackupTarget
		if raw := views[i].Annotations[provisioner.BackupTargetsAnnotation]; raw != "" && json.Unmarshal([]byte(raw), &targets) != nil {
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
	return storeHolder(clusters.Items, s.ClassNamespace) != nil
}

func storeHolder(clusters []clusterv1.Cluster, classNamespace string) *clusterv1.Cluster {
	holder := provisioner.ServicesHolder(clusters, classNamespace)
	if holder == nil {
		return nil
	}
	if host, set, err := provisioner.ServicesOf(holder); err != nil || !set || !host.Backups.Enabled {
		return nil
	}
	return holder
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
