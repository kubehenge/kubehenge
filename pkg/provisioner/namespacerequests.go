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
	ManagedNamespacesName   = "kubehenge-namespaces"
	NamespaceRequestPrefix  = "request."
	NamespaceReady          = "ready"
	NamespaceRefusedPrefix  = "refused: "
	NamespaceErrorPrefix    = "error: "
	InterfaceName           = "kubehenge-interface"
	InterfaceClusterRole    = InterfaceName + "-clusters"
	InterfaceNamespaceLabel = "kubehenge.dev/interface-namespace"
)

func ValidNewNamespace(namespace, controllerNamespace string) error {
	if namespace == controllerNamespace {
		return fmt.Errorf("%s holds Kubernetes', the providers' or Kubehenge's own objects", namespace)
	}
	return ValidExtraNamespace(namespace)
}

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

type NamespaceRequests struct {
	Client    client.Client
	Reader    client.Reader
	Namespace string
	Interval  time.Duration

	failures map[string]int
}

const namespaceTries = 3

func (*NamespaceRequests) NeedLeaderElection() bool { return true }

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

type refusal string

func (r refusal) Error() string { return string(r) }

func isRefusal(err error) bool {
	var r refusal
	return errors.As(err, &r)
}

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
