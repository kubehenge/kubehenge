package ui

import (
	"context"
	"encoding/json"
	"net/http"
	"slices"
	"strings"
	"sync"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/meta"
	"k8s.io/client-go/tools/clientcmd"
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

	// Shared is the cluster's sharedServices as stored, which a change replaces as a whole.
	Shared json.RawMessage `json:"shared,omitempty"`
	// Live says the nodes take the change while they run.
	Live bool   `json:"live"`
	Why  string `json:"why,omitempty"`
	Own  string `json:"own,omitempty"`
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
	others := slices.DeleteFunc(clusters.Items, hosted)
	rows := make([]servicesPlanRow, len(others))
	var wait sync.WaitGroup
	for i := range others {
		wait.Go(func() { rows[i] = s.planServices(r.Context(), u.kube, &record, &others[i]) })
	}
	wait.Wait()
	slices.SortFunc(rows, func(a, b servicesPlanRow) int { return strings.Compare(a.Namespace+"/"+a.Name, b.Namespace+"/"+b.Name) })
	writeJSON(w, http.StatusOK, rows)
}

func (s *Server) planServices(ctx context.Context, kube client.Client, record *provisioner.ServicesRecord, c *clusterv1.Cluster) servicesPlanRow {
	row := servicesPlanRow{servicesClient: servicesClientOf(c), Live: provisioner.IsTalosCluster(c)}
	for _, v := range c.Spec.Topology.Variables {
		if v.Name == provisioner.SharedServicesVariable {
			row.Shared = v.Value.Raw
		}
	}
	asked := c.DeepCopy()
	if err := provisioner.AskForRegistry(asked); err != nil {
		row.Why = err.Error()
		return row
	}
	mirrors, err := provisioner.ServiceMirrorsFor(asked, record)
	switch {
	case err != nil:
		row.Why = err.Error()
	case record.Address == "" || record.State == provisioner.ServicesOff:
		row.Why = "no registry is running"
	case len(mirrors) == 0:
		row.Why = "the cluster's own mirror covers every registry"
	default:
		if provisioner.HasOwnMirrors(c) {
			row.Own = "its own mirrors stay"
		}
		// A connected cluster is not asked again: the controller asks with the same objects.
		if !row.Registry || row.State == provisioner.ServicesUnreachableReason {
			if err := s.reachFrom(ctx, kube, c, record.Address); err != nil {
				row.Why = err.Error()
			}
		}
	}
	return row
}

func (s *Server) reachFrom(ctx context.Context, kube client.Client, c *clusterv1.Cluster, address string) error {
	secret := &corev1.Secret{}
	if err := kube.Get(ctx, client.ObjectKey{Namespace: c.Namespace, Name: c.Name + "-kubeconfig"}, secret); err != nil {
		return client.IgnoreNotFound(err)
	}
	config, err := clientcmd.RESTConfigFromKubeConfig(secret.Data["value"])
	if err != nil {
		return err
	}
	reach := s.ReachRegistry
	if reach == nil {
		reach = provisioner.ReachRegistry
	}
	return reach(ctx, config, address)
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
