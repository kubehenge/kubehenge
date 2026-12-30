package provisioner

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"net/url"
	"slices"
	"strconv"
	"strings"

	"golang.org/x/net/http/httpproxy"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/client-go/tools/clientcmd"
	clusterv1 "sigs.k8s.io/cluster-api/api/core/v1beta2"
	runtimehooksv1 "sigs.k8s.io/cluster-api/api/runtime/hooks/v1alpha1"
	"sigs.k8s.io/controller-runtime/pkg/client"
)

// The file node-site.sh reads the credentials from, and its key in the Secret.
const (
	proxyAuthFile = "/etc/kubehenge/proxy-auth"
	proxyAuthKey  = "auth"
)

// node-site.sh's proxy.env ends at proxyEnvEnd. useProxyAuth follows it only where there are
// credentials, so that no other node's script changes and no machine is replaced for it.
const (
	proxyEnvEnd  = "\nKUBEHENGE_PROXY\n"
	useProxyAuth = `sed -i "s#://#://$(cat ` + proxyAuthFile + `)@#" "${site}/proxy.env"
chmod 600 "${site}/proxy.env"
`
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
		// Flux's controllers take the Secret through its FluxInstance, not through a chart's values.
		return specText(p.Object["spec"], "namespace") != fluxNamespace &&
			!strings.Contains(specText(p.Object["spec"], "valuesTemplate"), env.auth.name)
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
	if err = json.Unmarshal(item.Object.Raw, &object); err != nil {
		return nil, fmt.Errorf("reading the %s: %w", kind, err)
	}
	outside, err := h.apiServerNeedsProxy(ctx, cluster, env)
	if err != nil {
		return nil, err
	}
	if patches != "" {
		apiServer := ""
		if outside {
			apiServer = env.auth.userinfo
		}
		return talosProxyOps(object, patches, env.auth.userinfo, apiServer), nil
	}
	var ops []map[string]any
	if outside {
		ops = apiServerProxyOps(object, spec+"/clusterConfiguration/apiServer/extraEnvs", env.auth.userinfo)
	}
	files := listAt(object, spec+"/files")
	at := slices.IndexFunc(files, func(f any) bool {
		m, ok := f.(map[string]any)
		return ok && m["path"] == "/etc/kubehenge/node-site.sh"
	})
	if at < 0 {
		return ops, nil
	}
	if script, ok := files[at].(map[string]any)["content"].(string); ok {
		ops = append(ops, replaceOp(spec+"/files/"+strconv.Itoa(at)+"/content", strings.Replace(script, proxyEnvEnd, proxyEnvEnd+useProxyAuth, 1)))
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

// apiServerNeedsProxy reports whether the API server calls an outside address through the proxy: an
// OIDC issuer or an audit webhook that no exception covers. Its variables show the password in plain
// text, so it gets none otherwise.
func (h *Hooks) apiServerNeedsProxy(ctx context.Context, cluster *clusterv1.Cluster, env egressEnv) (bool, error) {
	providers, _, err := optionalVariable[[]OIDCProvider](cluster, "oidc")
	if err != nil {
		return false, err
	}
	addresses := make([]string, 0, len(providers))
	for i := range providers {
		addresses = append(addresses, providers[i].IssuerURL)
	}
	webhooks, err := h.auditWebhookServers(ctx, cluster)
	if err != nil {
		return false, err
	}
	proxyFor := (&httpproxy.Config{HTTPProxy: env.url, HTTPSProxy: env.https(), NoProxy: env.exceptions()}).ProxyFunc()
	return slices.ContainsFunc(append(addresses, webhooks...), func(address string) bool {
		u, err := url.Parse(address)
		if err != nil {
			return false
		}
		via, err := proxyFor(u)
		return err == nil && via != nil
	}), nil
}

// auditWebhookServers are the addresses in the kubeconfig of the cluster's audit webhook, none
// while its Secret is not there.
func (h *Hooks) auditWebhookServers(ctx context.Context, cluster *clusterv1.Cluster) ([]string, error) {
	custom, _, err := optionalVariable[NodeCustomisation](cluster, NodeCustomisationVariable)
	if err != nil || custom.AuditWebhook == nil {
		return nil, err
	}
	secret := &corev1.Secret{}
	if err = h.Reader.Get(ctx, client.ObjectKey{Namespace: cluster.Namespace, Name: custom.AuditWebhook.Secret}, secret); err != nil {
		if apierrors.IsNotFound(err) {
			return nil, nil
		}
		return nil, fmt.Errorf("reading the audit webhook's Secret: %w", err)
	}
	config, err := clientcmd.Load(secret.Data[cmp.Or(custom.AuditWebhook.Key, IdentityKubeconfigKey)])
	if err != nil {
		return nil, fmt.Errorf("reading the audit webhook's kubeconfig: %w", err)
	}
	var servers []string
	for _, c := range config.Clusters {
		servers = append(servers, c.Server)
	}
	return servers, nil
}

func apiServerProxyOps(object map[string]any, envs, userinfo string) []map[string]any {
	var ops []map[string]any
	// The API server's static pod can read no file, so its variables take the address.
	for i, e := range listAt(object, envs) {
		if m, ok := e.(map[string]any); ok && (m["name"] == httpProxyVar || m["name"] == httpsProxyVar) {
			if address, ok := m[valueKey].(string); ok {
				ops = append(ops, replaceOp(envs+"/"+strconv.Itoa(i)+"/value", withUserinfo(address, userinfo)))
			}
		}
	}
	return ops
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

// talosProxyOps put machine's credentials into the proxy variables of machine.env and apiServer's,
// if any, into those of the API server's document.
func talosProxyOps(object map[string]any, path, machine, apiServer string) []map[string]any {
	var ops []map[string]any
	for i, p := range listAt(object, path) {
		text, ok := p.(string)
		var doc map[string]any
		if !ok || json.Unmarshal([]byte(text), &doc) != nil {
			continue
		}
		holder, userinfo := doc, apiServer
		if section, found := doc["machine"].(map[string]any); found {
			holder, userinfo = section, machine
		}
		if userinfo == "" {
			continue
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
