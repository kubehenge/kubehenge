package provisioner

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strconv"
	"strings"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	clusterv1 "sigs.k8s.io/cluster-api/api/core/v1beta2"
	runtimehooksv1 "sigs.k8s.io/cluster-api/api/runtime/hooks/v1alpha1"
)

// The file node-site.sh reads the credentials from, and its key in the Secret.
const (
	proxyAuthFile = "/etc/kubehenge/proxy-auth"
	proxyAuthKey  = "auth"
)

// prepareNamespaces readies the namespaces the add-ons install into: their labels, then the Secrets
// their settings refer to. It reports whether each waits for the cluster's API.
func (r *Reconciler) prepareNamespaces(ctx context.Context, cluster *clusterv1.Cluster, proxies []*unstructured.Unstructured, addons *Addons) (bool, bool, error) {
	labelsWait, err := r.applyNamespaceLabels(ctx, cluster, proxyNamespaces(proxies), addons.NamespaceLabels)
	if err != nil || labelsWait {
		return labelsWait, false, err
	}
	secretsWait, err := r.putProxySecrets(ctx, cluster, proxies, addons.viaProxy)
	return false, secretsWait, err
}

// putProxySecrets puts the proxy's addresses with their credentials beside the add-ons whose
// settings refer to them. It reports whether it waits for the cluster's API.
func (r *Reconciler) putProxySecrets(ctx context.Context, cluster *clusterv1.Cluster, proxies []*unstructured.Unstructured, env egressEnv) (bool, error) {
	if env.auth == nil {
		return false, nil
	}
	namespaces := proxyNamespaces(slices.DeleteFunc(slices.Clone(proxies), func(p *unstructured.Unstructured) bool {
		return !strings.Contains(specText(p.Object["spec"], "valuesTemplate"), env.auth.name)
	}))
	if len(namespaces) == 0 {
		return false, nil
	}
	workload, found, err := r.Remotes.get(ctx, cluster)
	if err != nil || !found {
		return true, err
	}
	data := map[string]map[string][]byte{env.auth.name: {
		httpProxyVar:  []byte(withUserinfo(env.url, env.auth.userinfo)),
		httpsProxyVar: []byte(withUserinfo(env.https(), env.auth.userinfo)),
	}}
	for _, ns := range namespaces {
		if err := putSecrets(ctx, workload.client, ns, data); err != nil {
			return false, err
		}
	}
	return false, nil
}

// nodeTemplateSpecs are where each template that takes the node-site script keeps its files.
var nodeTemplateSpecs = map[string]string{
	"KubeadmControlPlaneTemplate": templateSpec + "/kubeadmConfigSpec",
	"KubeadmConfigTemplate":       templateSpec,
	"RKE2ControlPlaneTemplate":    templateSpec,
	"RKE2ConfigTemplate":          templateSpec,
	"KThreesControlPlaneTemplate": templateSpec + "/kthreesConfigSpec",
	"KThreesConfigTemplate":       templateSpec,
}

var talosPatchPaths = map[string]string{
	talosControlPlaneTemplate: templateSpec + "/controlPlaneConfig/controlplane/strategicPatches",
	talosConfigTemplate:       templateSpec + "/strategicPatches",
}

// proxyCredentials are the operations that give a node template, which takes the management side's
// proxy from the class without credentials, the credentials too.
func (h *Hooks) proxyCredentials(ctx context.Context, cluster *clusterv1.Cluster, item *runtimehooksv1.GeneratePatchesRequestItem) ([]map[string]any, error) {
	set, _, err := optionalVariable[EgressProxy](cluster, egressVariable)
	if err != nil || set.URL != "" {
		return nil, err
	}
	env := h.Egress.resolve(cluster, &set)
	kind := kindOf(item)
	spec, patches := nodeTemplateSpecs[kind], talosPatchPaths[kind]
	if env.auth == nil || spec == "" && patches == "" {
		return nil, nil
	}
	var object map[string]any
	if err := json.Unmarshal(item.Object.Raw, &object); err != nil {
		return nil, fmt.Errorf("reading the %s: %w", kind, err)
	}
	if patches != "" {
		return talosProxyOps(object, patches, env.auth.userinfo), nil
	}
	var ops []map[string]any
	// Talos and the API server's static pod can read no file, so their variables take the address.
	envs := spec + "/clusterConfiguration/apiServer/extraEnvs"
	for i, e := range listAt(object, envs) {
		if m, ok := e.(map[string]any); ok && (m["name"] == httpProxyVar || m["name"] == httpsProxyVar) {
			if address, ok := m[valueKey].(string); ok {
				ops = append(ops, replaceOp(envs+"/"+strconv.Itoa(i)+"/value", withUserinfo(address, env.auth.userinfo)))
			}
		}
	}
	if !slices.ContainsFunc(listAt(object, spec+"/files"), func(f any) bool {
		m, ok := f.(map[string]any)
		return ok && m["path"] == "/etc/kubehenge/node-site.sh"
	}) {
		return ops, nil
	}
	name := cluster.Name + "-proxy-" + nameSuffix(cluster, env.auth.userinfo)
	secret := &corev1.Secret{Namespace: cluster.Namespace, Name: name, Labels: map[string]string{clusterv1.ClusterNameLabel: cluster.Name}}
	fill := func(got *corev1.Secret) { got.Data = map[string][]byte{proxyAuthKey: []byte(env.auth.userinfo)} }
	if err := applyOwned(ctx, h.Client, cluster, secret, fill); err != nil {
		return nil, err
	}
	return append(ops, addOp(spec+"/files/-", map[string]any{
		"path": proxyAuthFile, "owner": "root:root", "permissions": "0600",
		"contentFrom": map[string]any{"secret": map[string]any{"name": name, "key": proxyAuthKey}},
	})), nil
}

func listAt(object map[string]any, path string) []any {
	list, _, err := unstructured.NestedSlice(object, strings.Split(strings.TrimPrefix(path, "/"), "/")...)
	if err != nil {
		return nil
	}
	return list
}

func replaceOp(path string, value any) map[string]any {
	return map[string]any{"op": "replace", "path": path, valueKey: value}
}

// talosProxyOps rewrite the proxy variables of machine.env and of the API server's document.
func talosProxyOps(object map[string]any, path, userinfo string) []map[string]any {
	var ops []map[string]any
	for i, p := range listAt(object, path) {
		text, ok := p.(string)
		var doc map[string]any
		if !ok || json.Unmarshal([]byte(text), &doc) != nil {
			continue
		}
		holder := doc
		if machine, found := doc["machine"].(map[string]any); found {
			holder = machine
		}
		env, ok := holder[envKey].(map[string]any)
		if !ok {
			continue
		}
		changed := false
		for _, name := range []string{httpProxyVar, httpsProxyVar} {
			if address, ok := env[name].(string); ok {
				env[name], changed = withUserinfo(address, userinfo), true
			}
		}
		if !changed {
			continue
		}
		out, err := json.Marshal(doc)
		if err != nil {
			continue
		}
		ops = append(ops, replaceOp(path+"/"+strconv.Itoa(i), string(out)))
	}
	return ops
}

// withOps appends operations to a JSON patch, which may be nil.
func withOps(patch []byte, ops []map[string]any) ([]byte, error) {
	if len(ops) == 0 {
		return patch, nil
	}
	var all []any
	if patch != nil {
		if err := json.Unmarshal(patch, &all); err != nil {
			return nil, fmt.Errorf("reading a patch: %w", err)
		}
	}
	for _, op := range ops {
		all = append(all, op)
	}
	out, err := json.Marshal(all)
	if err != nil {
		return nil, fmt.Errorf("patching the proxy's credentials: %w", err)
	}
	return out, nil
}
