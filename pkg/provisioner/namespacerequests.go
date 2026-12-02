package provisioner

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	corev1 "k8s.io/api/core/v1"
	rbacv1 "k8s.io/api/rbac/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
)

const (
	// ManagedNamespacesName is the ConfigMap the interface asks for a new namespace for clusters in,
	// and where the controller answers. A request is the key NamespaceRequestPrefix + namespace. The
	// answer is the key namespace, whose value is NamespaceReady, or why the namespace was refused.
	ManagedNamespacesName = "kubehenge-namespaces"
	// NamespaceRequestPrefix starts the key of a request for a namespace.
	NamespaceRequestPrefix = "request."
	// NamespaceReady is the answer to a request that the controller carried out.
	NamespaceReady = "ready"
	// NamespaceRefusedPrefix starts the answer to a request that the controller refused.
	NamespaceRefusedPrefix = "refused: "
	// NamespaceErrorPrefix starts the answer to a request that kept failing.
	NamespaceErrorPrefix = "error: "
	// InterfaceName names the interface's account.
	InterfaceName = "kubehenge-interface"
	// InterfaceClusterRole is the role the chart gives the interface in every namespace it manages,
	// and the name of each RoleBinding that grants it.
	InterfaceClusterRole = InterfaceName + "-clusters"
	// InterfaceNamespaceLabel marks a namespace the controller made for the interface's clusters.
	InterfaceNamespaceLabel = "kubehenge.dev/interface-namespace"
)

// ValidNewNamespace tells whether the interface may have a namespace made for its clusters: any
// that ValidExtraNamespace allows, but the controller's own.
func ValidNewNamespace(namespace, controllerNamespace string) error {
	if namespace == controllerNamespace {
		return fmt.Errorf("%s holds Kubernetes', the providers' or Kubehenge's own objects", namespace)
	}
	return ValidExtraNamespace(namespace)
}

// NewNamespaceRefusal says why a namespace may not be made for the interface's clusters, or "" where
// it may: a name ValidNewNamespace refuses, or a namespace that exists and was not made this way, since
// asking would otherwise give the interface rights in any. The controller answers by it, and the
// interface checks a name by it before asking.
func NewNamespaceRefusal(ctx context.Context, reader client.Reader, namespace, controllerNamespace string) (string, error) {
	if err := ValidNewNamespace(namespace, controllerNamespace); err != nil {
		return err.Error(), nil //nolint:nilerr // a name that is refused is an answer, not a failure
	}
	ns := &corev1.Namespace{}
	err := reader.Get(ctx, client.ObjectKey{Name: namespace}, ns)
	switch {
	case apierrors.IsNotFound(err):
		return "", nil
	case err != nil:
		return "", fmt.Errorf("reading namespace %s: %w", namespace, err)
	case ns.Labels[InterfaceNamespaceLabel] != trueText:
		return namespace + " is taken. Enter another name.", nil
	}
	return "", nil
}

// NamespaceRequests makes the namespaces the interface asks for in ManagedNamespacesName, each with
// the interface's role binding (InterfaceClusterRole, which the chart defines), so that the
// interface needs no right to make namespaces or to grant roles.
type NamespaceRequests struct {
	Client client.Client
	// Reader reads past any cache: nothing else here watches these ConfigMaps.
	Reader    client.Reader
	Namespace string
	Interval  time.Duration

	// failures counts the tries that failed for each request, so that one that keeps failing is answered.
	failures map[string]int
}

// namespaceTries is how often a request may fail before it is answered with the error.
const namespaceTries = 3

// NeedLeaderElection implements manager.LeaderElectionRunnable.
func (*NamespaceRequests) NeedLeaderElection() bool { return true }

// Start implements manager.Runnable.
func (n *NamespaceRequests) Start(ctx context.Context) error {
	tick := time.NewTicker(n.Interval)
	defer tick.Stop()
	for {
		if err := n.Reconcile(ctx); err != nil && ctx.Err() == nil {
			ctrl.LoggerFrom(ctx).WithName("namespace-requests").Error(err, "making a requested namespace")
		}
		select {
		case <-ctx.Done():
			return nil
		case <-tick.C:
		}
	}
}

// Reconcile answers every request there is.
func (n *NamespaceRequests) Reconcile(ctx context.Context) error {
	cm := &corev1.ConfigMap{}
	err := n.Reader.Get(ctx, client.ObjectKey{Namespace: n.Namespace, Name: ManagedNamespacesName}, cm)
	if apierrors.IsNotFound(err) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("reading the namespace requests: %w", err)
	}
	var asked []string
	for key := range cm.Data {
		if namespace, ok := strings.CutPrefix(key, NamespaceRequestPrefix); ok {
			asked = append(asked, namespace)
		}
	}
	if n.failures == nil {
		n.failures = map[string]int{}
	}
	log := ctrl.LoggerFrom(ctx).WithName("namespace-requests")
	answered := false
	for _, namespace := range asked {
		answer := NamespaceReady
		if err := n.provide(ctx, namespace); err != nil {
			switch {
			case isRefusal(err):
				answer = NamespaceRefusedPrefix + err.Error()
			case n.failures[namespace]+1 < namespaceTries:
				// One failing request holds up none of the others. It is tried again.
				n.failures[namespace]++
				log.Error(err, "making a requested namespace", "namespace", namespace)
				continue
			default:
				answer = NamespaceErrorPrefix + err.Error()
			}
		}
		delete(n.failures, namespace)
		delete(cm.Data, NamespaceRequestPrefix+namespace)
		cm.Data[namespace] = answer
		answered = true
		log.Info("answered a namespace request", "namespace", namespace, "answer", answer)
	}
	if !answered {
		return nil
	}
	if err := n.Client.Update(ctx, cm); err != nil {
		return fmt.Errorf("answering the namespace requests: %w", err)
	}
	return nil
}

// refusal is why a namespace is not made, as the interface shows it, against an error that a later
// try may get past.
type refusal string

func (r refusal) Error() string { return string(r) }

func isRefusal(err error) bool {
	var r refusal
	return errors.As(err, &r)
}

// provide makes the namespace and the interface's role binding in it. A namespace that exists and was
// not made this way stays as it is (NewNamespaceRefusal).
func (n *NamespaceRequests) provide(ctx context.Context, namespace string) error {
	why, err := NewNamespaceRefusal(ctx, n.Reader, namespace, n.Namespace)
	if err != nil {
		return err
	}
	if why != "" {
		return refusal(why)
	}
	ns := &corev1.Namespace{Name: namespace, Labels: map[string]string{InterfaceNamespaceLabel: trueText}}
	if err := n.Client.Create(ctx, ns); err != nil && !apierrors.IsAlreadyExists(err) {
		return fmt.Errorf("making namespace %s: %w", namespace, err)
	}
	if err := n.Client.Create(ctx, n.binding(namespace)); err != nil && !apierrors.IsAlreadyExists(err) {
		return fmt.Errorf("binding the interface's role in %s: %w", namespace, err)
	}
	return nil
}

func (n *NamespaceRequests) binding(namespace string) *rbacv1.RoleBinding {
	return &rbacv1.RoleBinding{
		Name: InterfaceClusterRole, Namespace: namespace,
		RoleRef:  rbacv1.RoleRef{APIGroup: rbacv1.GroupName, Kind: "ClusterRole", Name: InterfaceClusterRole},
		Subjects: []rbacv1.Subject{{Kind: rbacv1.ServiceAccountKind, Name: InterfaceName, Namespace: n.Namespace}},
	}
}
