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

// interfaceConfigMap is where the chart lists the namespaces it gives the interface rights in,
// beside the ClusterClasses, under namespacesKey as a JSON list.
const (
	interfaceConfigMap = "kubehenge-interface"
	namespacesKey      = "namespaces"
)

// managedNamespaces are the namespaces the interface creates and changes clusters in, the one new
// clusters go to unless they name another first.
type managedNamespaces []string

func (m managedNamespaces) has(namespace string) bool { return slices.Contains(m, namespace) }

// namespacesPhrase names the namespaces in a sentence: "namespace clusters", or "namespaces
// clusters, team-a".
func namespacesPhrase(m managedNamespaces) string {
	if len(m) == 1 {
		return "namespace " + m[0]
	}
	return "namespaces " + strings.Join(m, ", ")
}

// namespaces reads the namespaces the chart gives the interface rights in. A chart that lists
// none, or that does not let the interface read the list, gives it rights in Namespace alone.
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

// madeNamespaces are the namespaces the controller made on request, in the order of their names.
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

// namespaceRefusedError is why the controller refused a namespace, against an error that a later try may get past.
type namespaceRefusedError string

func (r namespaceRefusedError) Error() string { return string(r) }

// How long a request for a namespace waits for the controller's answer, and how often it looks.
var (
	namespaceWait = 20 * time.Second
	namespacePoll = time.Second
)

// requestNamespace has the controller make namespace for clusters, with the interface's role in it,
// and waits for it. The name is checked already. The request is always written, since the controller
// puts back what was deleted since, and the answer is read once the request is gone. A refusal is the
// controller's own words.
func (s *Server) requestNamespace(ctx context.Context, kube client.Client, namespace string) error {
	cm := &corev1.ConfigMap{}
	key := client.ObjectKey{Namespace: s.ClassNamespace, Name: provisioner.ManagedNamespacesName}
	if err := kube.Get(ctx, key, cm); err != nil {
		return fmt.Errorf("asking for namespace %s: %w", namespace, err)
	}
	data := map[string]*string{provisioner.NamespaceRequestPrefix + namespace: new(string)}
	// A ready answer stays, so that the namespace is listed throughout. Any other is stale.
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
				// The API's own words stay behind the interface's Detail, which finds them after "not made:".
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

// newNamespaceRefusal says why namespace may not be made, as the controller would answer, or "". An
// interface that may not read namespaces leaves a namespace that exists to the controller.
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

// mayAskForNamespace tries the request for a namespace as a dry run, so that an interface without the
// right to ask is told so before the cluster is made, and answers the request where it may not.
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

// newNamespace checks that clusters may go to a new namespace, and unless dryRun is All has the
// controller make it, so that the wizard can show each stage of creating a cluster in it.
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
