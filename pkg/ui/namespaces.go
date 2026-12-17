package ui

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"time"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/kubehenge/kubehenge/pkg/provisioner"
)

const (
	interfaceConfigMap = "kubehenge-interface"
	namespacesKey      = "namespaces"
)

type managedNamespaces []string

func (m managedNamespaces) has(namespace string) bool { return slices.Contains(m, namespace) }

func namespacesPhrase(m managedNamespaces) string {
	if len(m) == 1 {
		return "namespace " + m[0]
	}
	return "namespaces " + strings.Join(m, ", ")
}

func (s *Server) namespaces(ctx context.Context, kube client.Client) (managedNamespaces, error) {
	listed := managedNamespaces{s.Namespace}
	if kube == nil {
		return listed, nil
	}
	cm := &corev1.ConfigMap{}
	err := kube.Get(ctx, client.ObjectKey{Namespace: s.ClassNamespace, Name: interfaceConfigMap}, cm)
	switch {
	case apierrors.IsNotFound(err) || apierrors.IsForbidden(err):
	case err != nil:
		return nil, fmt.Errorf("reading the namespaces the interface manages: %w", err)
	default:
		listed = nil
		if jerr := json.Unmarshal([]byte(cm.Data[namespacesKey]), &listed); jerr != nil || len(listed) == 0 || slices.Contains(listed, "") {
			return nil, fmt.Errorf("ConfigMap %s/%s lists no namespaces under %s", s.ClassNamespace, interfaceConfigMap, namespacesKey)
		}
	}
	made, err := s.madeNamespaces(ctx, kube)
	if err != nil {
		return nil, err
	}
	for _, namespace := range made {
		if !listed.has(namespace) {
			listed = append(listed, namespace)
		}
	}
	return listed, nil
}

func (s *Server) madeNamespaces(ctx context.Context, kube client.Client) ([]string, error) {
	cm := &corev1.ConfigMap{}
	err := kube.Get(ctx, client.ObjectKey{Namespace: s.ClassNamespace, Name: provisioner.ManagedNamespacesName}, cm)
	switch {
	case apierrors.IsNotFound(err) || apierrors.IsForbidden(err):
		return nil, nil
	case err != nil:
		return nil, fmt.Errorf("reading the namespaces made for the interface: %w", err)
	}
	var made []string
	for namespace, answer := range cm.Data {
		if answer == provisioner.NamespaceReady {
			made = append(made, namespace)
		}
	}
	slices.Sort(made)
	return made, nil
}

type namespaceRefusedError string

func (r namespaceRefusedError) Error() string { return string(r) }

var (
	namespaceWait = 20 * time.Second
	namespacePoll = time.Second
)

func (s *Server) requestNamespace(ctx context.Context, kube client.Client, namespace string) error {
	cm := &corev1.ConfigMap{}
	key := client.ObjectKey{Namespace: s.ClassNamespace, Name: provisioner.ManagedNamespacesName}
	if err := kube.Get(ctx, key, cm); err != nil {
		return fmt.Errorf("asking for namespace %s: %w", namespace, err)
	}
	data := map[string]*string{provisioner.NamespaceRequestPrefix + namespace: new(string)}
	if answer, ok := cm.Data[namespace]; ok && answer != provisioner.NamespaceReady {
		data[namespace] = nil
	}
	patch, err := json.Marshal(map[string]any{"data": data})
	if err != nil {
		return fmt.Errorf("writing the request: %w", err)
	}
	if err := kube.Patch(ctx, cm, client.RawPatch(types.MergePatchType, patch)); err != nil {
		return fmt.Errorf("asking for namespace %s: %w", namespace, err)
	}
	ctx, cancel := context.WithTimeout(ctx, namespaceWait)
	defer cancel()
	for {
		if err := kube.Get(ctx, key, cm); err != nil {
			if errors.Is(ctx.Err(), context.DeadlineExceeded) {
				return timedOut(namespace)
			}
			return fmt.Errorf("reading the answer for namespace %s: %w", namespace, err)
		}
		if _, waiting := cm.Data[provisioner.NamespaceRequestPrefix+namespace]; !waiting {
			switch answer := cm.Data[namespace]; {
			case answer == provisioner.NamespaceReady:
				return nil
			case strings.HasPrefix(answer, provisioner.NamespaceRefusedPrefix):
				return namespaceRefusedError(strings.TrimPrefix(answer, provisioner.NamespaceRefusedPrefix))
			case strings.HasPrefix(answer, provisioner.NamespaceErrorPrefix):
				return fmt.Errorf("%s not made: %s", namespace, strings.TrimPrefix(answer, provisioner.NamespaceErrorPrefix))
			}
		}
		select {
		case <-ctx.Done():
			return timedOut(namespace)
		case <-time.After(namespacePoll):
		}
	}
}

func timedOut(namespace string) error {
	return fmt.Errorf("%s is not ready, try again", namespace)
}

func (s *Server) newNamespaceRefusal(ctx context.Context, kube client.Client, namespace string) (string, error) {
	why, err := provisioner.NewNamespaceRefusal(ctx, kube, namespace, s.ClassNamespace)
	if apierrors.IsForbidden(err) {
		if verr := provisioner.ValidNewNamespace(namespace, s.ClassNamespace); verr != nil {
			return verr.Error(), nil //nolint:nilerr // the name is refused, and that is the answer
		}
		return "", nil
	}
	if err != nil {
		return "", fmt.Errorf("checking namespace %s: %w", namespace, err)
	}
	return why, nil
}

func (s *Server) mayAskForNamespace(w http.ResponseWriter, r *http.Request, kube client.Client, namespace string) bool {
	patch, err := json.Marshal(map[string]any{"data": map[string]string{provisioner.NamespaceRequestPrefix + namespace: ""}})
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return false
	}
	cm := &corev1.ConfigMap{}
	cm.Namespace, cm.Name = s.ClassNamespace, provisioner.ManagedNamespacesName
	switch err = kube.Patch(r.Context(), cm, client.RawPatch(types.MergePatchType, patch), client.DryRunAll); {
	case err == nil:
		return true
	case apierrors.IsForbidden(err):
		writeError(w, http.StatusForbidden, "namespace: new namespaces are not allowed here")
	default:
		s.kubeError(w, r, err)
	}
	return false
}

func (s *Server) newNamespace(w http.ResponseWriter, r *http.Request, u user) {
	namespace := r.PathValue("namespace")
	if !u.namespaces.has(namespace) {
		why, err := s.newNamespaceRefusal(r.Context(), u.kube, namespace)
		if err != nil {
			s.kubeError(w, r, err)
			return
		}
		if why != "" {
			writeError(w, http.StatusUnprocessableEntity, "namespace: "+why)
			return
		}
		if !s.mayAskForNamespace(w, r, u.kube, namespace) {
			return
		}
		if r.URL.Query().Get("dryRun") != metav1.DryRunAll && !s.makeNamespace(r.Context(), w, &u, namespace) {
			return
		}
	}
	writeJSON(w, http.StatusOK, struct{}{})
}
