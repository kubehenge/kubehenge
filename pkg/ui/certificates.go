package ui

import (
	"encoding/json"
	"fmt"
	"net/http"
	"time"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	clusterv1 "sigs.k8s.io/cluster-api/api/core/v1beta2"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/kubehenge/kubehenge/pkg/provisioner"
)

const certificatesVariable = "certificates"

func sharesDNS01(raw json.RawMessage) bool {
	if raw == nil || string(raw) == jsonNull {
		return false
	}
	var c provisioner.Certificates
	return json.Unmarshal(raw, &c) == nil && c.SharesDNS01Credential()
}

func checkSharedDNS01(w http.ResponseWriter, u user, path string, held map[string]bool, raw, current json.RawMessage) bool {
	if !sharesDNS01(raw) || sharesDNS01(current) || held[privKubeconfig] {
		return true
	}
	writeError(w, http.StatusForbidden, fmt.Sprintf(
		"%s needs %s on %s to use the shared DNS-01 credential",
		u.ticket.Username, privKubeconfig, path))
	return false
}

func (s *Server) ingressCA(w http.ResponseWriter, r *http.Request, u user) {
	c, _, ok := s.cluster(w, r, u, privSee)
	if !ok {
		return
	}
	secret := &corev1.Secret{}
	err := u.kube.Get(r.Context(), client.ObjectKey{Namespace: c.Namespace, Name: provisioner.IngressCAName(c.Name)}, secret)
	if apierrors.IsNotFound(err) || err == nil && len(secret.Data[corev1.TLSCertKey]) == 0 {
		writeError(w, http.StatusNotFound, "the cluster has no CA yet")
		return
	}
	if err != nil {
		s.kubeError(w, r, err)
		return
	}
	w.Header().Set("Content-Type", "application/x-pem-file")
	w.Header().Set("Content-Disposition", fmt.Sprintf("attachment; filename=%q", c.Name+"-ca.crt"))
	_, _ = w.Write(secret.Data[corev1.TLSCertKey])
}

func (s *Server) stampCredentialsStored(r *http.Request, u user, clusters ...*clusterv1.Cluster) {
	at := time.Now().UTC().Format(time.RFC3339)
	for _, c := range clusters {
		if err := annotate(r.Context(), u.kube, c, map[string]any{provisioner.CredentialsStoredAnnotation: at}); err != nil {
			s.Log.WarnContext(r.Context(), "could not mark a cluster as using a changed credential; it gets it at the controller's next resync",
				"cluster", c.Namespace+"/"+c.Name, "error", err)
		}
	}
}

func (s *Server) sharingDNS01(r *http.Request, u user) []*clusterv1.Cluster {
	var list clusterv1.ClusterList
	if err := u.kube.List(r.Context(), &list, client.InNamespace(s.Namespace)); err != nil {
		s.Log.WarnContext(r.Context(), "could not list the clusters using the DNS-01 credential for every cluster; they get it at the controller's next resync", "error", err)
		return nil
	}
	var sharing []*clusterv1.Cluster
	for i := range list.Items {
		c := &list.Items[i]
		if !provisioner.Owns(c, s.ClassNamespace) {
			continue
		}
		if certs, err := provisioner.CertificatesOf(c); err == nil && certs.SharesDNS01Credential() {
			sharing = append(sharing, c)
		}
	}
	return sharing
}
