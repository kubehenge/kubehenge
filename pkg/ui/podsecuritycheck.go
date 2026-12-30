package ui

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	psapi "k8s.io/pod-security-admission/api"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/kubehenge/kubehenge/pkg/provisioner"
)

// podSecurityExemptKey is where the chart lists, in the interface's ConfigMap, the namespaces Pod
// Security Admission leaves alone in every cluster, as a JSON list.
const podSecurityExemptKey = "podSecurityExempt"

// exemptNamespaces reads the namespaces the chart exempts from Pod Security Admission.
func (s *Server) exemptNamespaces(ctx context.Context, kube client.Client) ([]string, error) {
	cm := &corev1.ConfigMap{}
	err := kube.Get(ctx, client.ObjectKey{Namespace: s.ClassNamespace, Name: interfaceConfigMap}, cm)
	switch {
	case apierrors.IsNotFound(err) || apierrors.IsForbidden(err):
		return []string{metav1.NamespaceSystem}, nil
	case err != nil:
		return nil, fmt.Errorf("reading the namespaces Pod Security Admission exempts: %w", err)
	}
	exempt := []string{metav1.NamespaceSystem}
	if raw := cm.Data[podSecurityExemptKey]; raw != "" {
		var listed []string
		if err := json.Unmarshal([]byte(raw), &listed); err != nil {
			return nil, fmt.Errorf("ConfigMap %s/%s: %s: %w", s.ClassNamespace, interfaceConfigMap, podSecurityExemptKey, err)
		}
		exempt = append(exempt, listed...)
	}
	return exempt, nil
}

// checkPodSecurity answers which running pods a stricter Pod Security level would refuse, restricted
// unless the query asks for baseline. The pods are read as the cluster's health identity, and
// judged by Kubernetes' own checks.
func (s *Server) checkPodSecurity(w http.ResponseWriter, r *http.Request, u user) {
	c, _, ok := s.cluster(w, r, u)
	if !ok {
		return
	}
	exempt, err := s.exemptNamespaces(r.Context(), u.kube)
	if err != nil {
		s.kubeError(w, r, err)
		return
	}
	reached, why, err := s.healthWorkload(r.Context(), u.kube, c, provisioner.IdentityHealth)
	switch {
	case err != nil:
		writeJSON(w, http.StatusOK, provisioner.PodSecurityCheck{Refused: []provisioner.RefusedPod{}, Skipped: "The cluster could not be reached: " + problem(err)})
		return
	case why != "":
		writeJSON(w, http.StatusOK, provisioner.PodSecurityCheck{Refused: []provisioner.RefusedPod{}, Skipped: why})
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), healthDeadline)
	defer cancel()
	level := psapi.LevelRestricted
	if r.URL.Query().Get("level") == string(psapi.LevelBaseline) {
		level = psapi.LevelBaseline
	}
	check, err := provisioner.CheckPods(ctx, reached.Kube, level, exempt)
	if err != nil {
		writeJSON(w, http.StatusOK, provisioner.PodSecurityCheck{Refused: []provisioner.RefusedPod{}, Skipped: "The cluster's pods could not be read: " + problem(err)})
		return
	}
	writeJSON(w, http.StatusOK, check)
}
