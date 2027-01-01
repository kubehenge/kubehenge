package provisioner

import (
	"context"
	"fmt"
	"io"
	"maps"
	"slices"
	"strings"
	"time"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"sigs.k8s.io/controller-runtime/pkg/client"
)

var operatorAPI = schema.GroupVersion{Group: "operator.cluster.x-k8s.io", Version: "v1alpha2"}

const controlPlaneProviderKind = "ControlPlaneProvider"

var providerKinds = []string{"CoreProvider", "BootstrapProvider", controlPlaneProviderKind, "InfrastructureProvider", "IPAMProvider", "AddonProvider"}

const appliedSpecHashAnnotation = "operator.cluster.x-k8s.io/applied-spec-hash"

const ProvidersSettle = 30 * time.Second

const nudgeEvery = 30 * time.Second

const reconcileRequestedAnnotation = "kubehenge.dev/reconcile-requested"

func WaitForOperator(ctx context.Context, c client.Client, namespace string, interval time.Duration) error {
	for {
		probe := &unstructured.Unstructured{Object: map[string]any{"spec": map[string]any{}}}
		probe.SetGroupVersionKind(operatorAPI.WithKind("AddonProvider"))
		probe.SetNamespace(namespace)
		probe.SetName("webhook-probe")
		err := c.Create(ctx, probe, client.DryRunAll)
		if err == nil {
			return nil
		}
		select {
		case <-ctx.Done():
			return fmt.Errorf("the Cluster API operator's webhooks did not admit a provider: %w", err)
		case <-time.After(interval):
		}
	}
}

func WaitForProviders(ctx context.Context, c client.Client, interval, settle, stall time.Duration, progress io.Writer) error {
	var (
		last       []string
		settled    map[string]string
		since      time.Time
		nudged     = map[string]time.Time{}
		ready      = map[string]bool{}
		progressed = time.Now()
	)
	for {
		nudgeStuck(ctx, c, nudged, progress)
		pending, applied, err := providersPending(ctx, c)
		for name := range applied {
			waits := slices.ContainsFunc(pending, func(why string) bool { return strings.HasPrefix(why, name+": ") })
			if !waits && !ready[name] {
				ready[name], progressed = true, time.Now()
			}
		}
		switch {
		case err != nil:
			pending, since = []string{err.Error()}, time.Time{}
		case len(pending) > 0:
			since = time.Time{}
		case since.IsZero() || !maps.Equal(applied, settled):
			settled, since = applied, time.Now()
			pending = []string{fmt.Sprintf("the providers to stay unchanged for %s", settle)}
		case time.Since(since) >= settle:
			return nil
		default:
			pending = last
		}
		if !slices.Equal(pending, last) {
			_, _ = fmt.Fprintf(progress, "waiting for:\n  %s\n", strings.Join(pending, "\n  "))
			last = pending
		}
		if time.Since(progressed) < stall {
			select {
			case <-ctx.Done():
			case <-time.After(interval):
				continue
			}
		}
		return fmt.Errorf("the Cluster API providers did not all run: %s", strings.Join(last, "; "))
	}
}

func nudgeStuck(ctx context.Context, c client.Client, nudged map[string]time.Time, progress io.Writer) {
	coreReady, stuck, err := coreWaiters(ctx, c)
	if err != nil || !coreReady {
		return
	}
	now := time.Now()
	for _, p := range stuck {
		name := fmt.Sprintf("%s %s/%s", p.GetKind(), p.GetNamespace(), p.GetName())
		if at, ok := nudged[name]; ok && now.Sub(at) < nudgeEvery {
			continue
		}
		nudged[name] = now
		patch := client.MergeFrom(p.DeepCopy())
		annotations := p.GetAnnotations()
		if annotations == nil {
			annotations = map[string]string{}
		}
		annotations[reconcileRequestedAnnotation] = now.UTC().Format(time.RFC3339Nano)
		p.SetAnnotations(annotations)
		if err := c.Patch(ctx, p, patch); err != nil {
			_, _ = fmt.Fprintf(progress, "could not ask the operator to retry %s: %v\n", name, err)
			continue
		}
		_, _ = fmt.Fprintf(progress, "asked the operator to retry %s: it waits for the core provider to be ready\n", name)
	}
}

func coreWaiters(ctx context.Context, c client.Reader) (bool, []*unstructured.Unstructured, error) {
	coreReady := false
	var stuck []*unstructured.Unstructured
	for _, kind := range providerKinds {
		list := &unstructured.UnstructuredList{}
		list.SetGroupVersionKind(operatorAPI.WithKind(kind + "List"))
		if err := c.List(ctx, list); err != nil {
			return false, nil, fmt.Errorf("listing %ss: %w", kind, err)
		}
		for i := range list.Items {
			p := &list.Items[i]
			coreReady = coreReady || kind == "CoreProvider" && hasCondition(p, "Ready", metav1.ConditionTrue, "")
			if hasCondition(p, "PreflightCheckPassed", metav1.ConditionFalse, "WaitingForCoreProviderReady") {
				stuck = append(stuck, p)
			}
		}
	}
	return coreReady, stuck, nil
}

func hasCondition(p *unstructured.Unstructured, kind string, status metav1.ConditionStatus, reason string) bool {
	conditions, _, _ := unstructured.NestedSlice(p.Object, "status", "conditions")
	for _, raw := range conditions {
		c, ok := raw.(map[string]any)
		if ok && c["type"] == kind && c["status"] == string(status) && (reason == "" || c["reason"] == reason) {
			return true
		}
	}
	return false
}

func providersPending(ctx context.Context, c client.Reader) ([]string, map[string]string, error) {
	var pending []string
	applied := map[string]string{}
	namespaces := map[string]bool{}
	for _, kind := range providerKinds {
		list := &unstructured.UnstructuredList{}
		list.SetGroupVersionKind(operatorAPI.WithKind(kind + "List"))
		if err := c.List(ctx, list); err != nil {
			return nil, nil, fmt.Errorf("listing %ss: %w", kind, err)
		}
		for i := range list.Items {
			p := &list.Items[i]
			namespaces[p.GetNamespace()] = true
			name := fmt.Sprintf("%s %s/%s", kind, p.GetNamespace(), p.GetName())
			why, err := providerPending(ctx, c, kind, p)
			if err != nil {
				return nil, nil, err
			}
			if why != "" {
				pending = append(pending, fmt.Sprintf("%s: %s", name, why))
			}
			applied[name] = p.GetAnnotations()[appliedSpecHashAnnotation]
		}
	}
	for _, ns := range slices.Sorted(maps.Keys(namespaces)) {
		waiting, err := deploymentsPending(ctx, c, ns, applied)
		if err != nil {
			return nil, nil, err
		}
		pending = append(pending, waiting...)
	}
	return pending, applied, nil
}

func deploymentsPending(ctx context.Context, c client.Reader, ns string, applied map[string]string) ([]string, error) {
	deployments := &appsv1.DeploymentList{}
	if err := c.List(ctx, deployments, client.InNamespace(ns), client.HasLabels{providerLabel}); err != nil {
		return nil, fmt.Errorf("listing the provider Deployments in %s: %w", ns, err)
	}
	if len(deployments.Items) == 0 {
		return []string{fmt.Sprintf("namespace %s: no provider Deployment", ns)}, nil
	}
	var pending []string
	for i := range deployments.Items {
		dep := &deployments.Items[i]
		if !rolledOut(dep) {
			pending = append(pending, fmt.Sprintf("Deployment %s/%s: rolling out", ns, dep.Name))
		}
		applied["Deployment "+ns+"/"+dep.Name] = fmt.Sprintf("%s/%d", dep.UID, dep.Generation)
	}
	return pending, nil
}

func providerPending(ctx context.Context, c client.Reader, kind string, p *unstructured.Unstructured) (string, error) {
	if why := notApplied(p); why != "" {
		return why, nil
	}
	return stillApplying(ctx, c, kind, p)
}

func stillApplying(ctx context.Context, c client.Reader, kind string, p *unstructured.Unstructured) (string, error) {
	hash := p.GetAnnotations()[appliedSpecHashAnnotation]
	if hash == "" {
		return "no applied spec recorded yet", nil
	}
	version, _, _ := unstructured.NestedString(p.Object, "spec", "version")
	cache := &metav1.PartialObjectMetadata{}
	cache.SetGroupVersionKind(corev1.SchemeGroupVersion.WithKind("Secret"))
	key := client.ObjectKey{Namespace: p.GetNamespace(), Name: providerCacheName(kind, p.GetName(), version)}
	switch err := c.Get(ctx, key, cache); {
	case apierrors.IsNotFound(err):
		return fmt.Sprintf("its manifests for %s not cached yet", version), nil
	case err != nil:
		return "", fmt.Errorf("reading the cache Secret %s/%s: %w", key.Namespace, key.Name, err)
	}
	if cache.GetAnnotations()[appliedSpecHashAnnotation] != hash {
		return "still being applied", nil
	}
	return "", nil
}

func providerCacheName(kind, name, version string) string {
	return fmt.Sprintf("%s-%s-%s-cache", providerType(kind), name, version)
}

func providerType(kind string) string {
	if kind == controlPlaneProviderKind {
		return "control-plane"
	}
	return strings.ToLower(strings.TrimSuffix(kind, "Provider"))
}

func notApplied(p *unstructured.Unstructured) string {
	var status struct {
		Conditions []metav1.Condition `json:"conditions"`
	}
	if raw, ok := p.Object["status"].(map[string]any); ok {
		if err := runtime.DefaultUnstructuredConverter.FromUnstructured(raw, &status); err != nil {
			return fmt.Sprintf("unreadable status: %v", err)
		}
	}
	generation := p.GetGeneration()
	for _, kind := range []string{"ProviderInstalled", "ProviderUpgraded"} {
		if c := meta.FindStatusCondition(status.Conditions, kind); c != nil && c.Status == metav1.ConditionTrue && c.ObservedGeneration == generation {
			return ""
		}
	}
	for _, c := range status.Conditions {
		if c.Status == metav1.ConditionFalse && c.ObservedGeneration == generation {
			return fmt.Sprintf("%s: %s", c.Type, c.Message)
		}
	}
	return fmt.Sprintf("generation %d not applied yet", generation)
}
