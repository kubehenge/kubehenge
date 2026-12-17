package ui

import (
	"fmt"
	"net/http"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	clusterv1 "sigs.k8s.io/cluster-api/api/core/v1beta2"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/yaml"
)

type createCheck struct {
	Manifest string `json:"manifest"`
}

func (s *Server) checkCreate(w http.ResponseWriter, r *http.Request, u user, c *clusterv1.Cluster) {
	if !u.namespaces.has(c.Namespace) {
		if s.mayAskForNamespace(w, r, u.kube, c.Namespace) {
			showCreate(w, c)
		}
		return
	}
	if err := u.kube.Create(r.Context(), c, client.DryRunAll); err != nil {
		s.kubeError(w, r, err)
		return
	}
	showCreate(w, c)
}

func showCreate(w http.ResponseWriter, c *clusterv1.Cluster) {
	manifest, err := clusterManifest(c)
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, createCheck{Manifest: manifest})
}

func clusterManifest(c *clusterv1.Cluster) (string, error) {
	shown := c.DeepCopy()
	shown.SetGroupVersionKind(clusterv1.GroupVersion.WithKind("Cluster"))
	fields, err := runtime.DefaultUnstructuredConverter.ToUnstructured(shown)
	if err != nil {
		return "", fmt.Errorf("converting the cluster: %w", err)
	}
	delete(fields, "status")
	for _, f := range []string{"uid", "resourceVersion", "generation", "creationTimestamp", "managedFields"} {
		unstructured.RemoveNestedField(fields, "metadata", f)
	}
	out, err := yaml.Marshal(fields)
	if err != nil {
		return "", fmt.Errorf("writing the cluster: %w", err)
	}
	return string(out), nil
}
