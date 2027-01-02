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
	clusterv1 "sigs.k8s.io/cluster-api/api/core/v1beta2"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/kubehenge/kubehenge/pkg/provisioner"
)

const podSecurityExemptKey = "podSecurityExempt"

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

func (s *Server) refusedPods(ctx context.Context, u user, before, after *clusterv1.Cluster) string {
	level, tightens := provisioner.Tightens(before, after)
	if !tightens {
		return ""
	}
	exempt, err := s.exemptNamespaces(ctx, u.kube)
	var reached *Workload
	var why string
	if err == nil {
		reached, why, err = s.healthWorkload(ctx, u.kube, before, provisioner.IdentityHealth)
	}
	var check provisioner.PodSecurityCheck
	if err == nil && why == "" {
		bounded, cancel := context.WithTimeout(ctx, healthDeadline)
		defer cancel()
		check, err = provisioner.CheckPods(bounded, reached.Kube, level, exempt)
	}
	switch {
	case err != nil:
		s.Log.InfoContext(ctx, "the running pods were not checked against the new Pod Security level", "why", err.Error())
	case len(check.Refused) > 0:
		return check.Summary()
	}
	return ""
}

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
