package provisioner

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"reflect"
	"slices"
	"strings"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apiextensions-apiserver/pkg/apis/apiextensions"
	apiextensionsv1 "k8s.io/apiextensions-apiserver/pkg/apis/apiextensions/v1"
	structuralschema "k8s.io/apiextensions-apiserver/pkg/apiserver/schema"
	"k8s.io/apiextensions-apiserver/pkg/apiserver/schema/pruning"
	"k8s.io/apiextensions-apiserver/pkg/apiserver/validation"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/types"
	k8svalidation "k8s.io/apimachinery/pkg/util/validation"
	"k8s.io/apimachinery/pkg/util/validation/field"
	clusterv1 "sigs.k8s.io/cluster-api/api/core/v1beta2"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/kubehenge/kubehenge/pkg/plugin"
)

const (
	PluginsVariable    = "plugins"
	pluginLabel        = "kubehenge.dev/plugin"
	pluginSecretPrefix = "plugin-"
	// pluginSecretsAnnotation names the plugins whose secrets were copied into the cluster.
	pluginSecretsAnnotation = "kubehenge.dev/plugin-secrets" //nolint:gosec // an annotation key, not a credential
	storedKeyword           = plugin.SecretKeyword
	globalValues            = "global"
	maxObjectName           = 63
	nameHashLength          = 8
)

// PluginChoice is what a cluster says about one plugin it has switched on.
type PluginChoice struct {
	Settings map[string]any `json:"settings,omitempty"`
}

// PluginChoices are the plugins a cluster has switched on, by name.
func PluginChoices(cluster *clusterv1.Cluster) (map[string]PluginChoice, error) {
	choices, _, err := optionalVariable[map[string]PluginChoice](cluster, PluginsVariable)
	return choices, err
}

// PluginSecrets are the stored credentials that the settings name.
func PluginSecrets(schema, settings map[string]any) []string {
	var names []string
	properties, ok := schema["properties"].(map[string]any)
	if !ok {
		return nil
	}
	for _, key := range slices.Sorted(maps.Keys(properties)) {
		property, ok := properties[key].(map[string]any)
		if !ok {
			continue
		}
		if stored, marked := property[storedKeyword].(bool); marked && stored {
			if name, named := settings[key].(string); named && name != "" {
				names = append(names, name)
			}
			continue
		}
		if below, nested := settings[key].(map[string]any); nested {
			names = append(names, PluginSecrets(property, below)...)
		}
	}
	return names
}

// PluginSettingFaults names the settings that do not fit the plugin's schema.
func PluginSettingFaults(at *field.Path, schema, settings map[string]any) field.ErrorList {
	if len(settings) == 0 && schema == nil {
		return nil
	}
	if schema == nil {
		return field.ErrorList{field.Forbidden(at, "the plugin has no settings")}
	}
	var errs field.ErrorList
	compiled, err := compileSchema(schema)
	if err != nil {
		return field.ErrorList{field.Forbidden(at, "the plugin's schema cannot be read: "+err.Error())}
	}
	var object any = map[string]any{}
	raw, err := json.Marshal(settings)
	if err == nil && settings != nil {
		err = json.Unmarshal(raw, &object)
	}
	if err != nil {
		return field.ErrorList{field.Forbidden(at, err.Error())}
	}
	errs = validation.ValidateCustomResource(at, object, compiled.validator)
	unknown := pruning.PruneWithOptions(object, compiled.structural, false, structuralschema.UnknownFieldPathOptions{TrackUnknownFieldPaths: true})
	for _, path := range unknown {
		errs = append(errs, field.Forbidden(at.Child(path), "the plugin has no such setting"))
	}
	for _, name := range PluginSecrets(schema, settings) {
		if _, ok := CredentialPurposeNamed(pluginSecretPrefix + name); !ok {
			errs = append(errs, field.Invalid(at, name, "is not the name of a credential: lowercase letters, digits and dashes"))
		}
	}
	return errs
}

type compiledSchema struct {
	validator  validation.SchemaValidator
	structural *structuralschema.Structural
}

func compileSchema(schema map[string]any) (compiledSchema, error) {
	var none compiledSchema
	raw, err := json.Marshal(schema)
	if err != nil {
		return none, fmt.Errorf("encoding: %w", err)
	}
	var versioned apiextensionsv1.JSONSchemaProps
	if err = json.Unmarshal(raw, &versioned); err != nil {
		return none, fmt.Errorf("decoding: %w", err)
	}
	internal := &apiextensions.JSONSchemaProps{}
	if err = apiextensionsv1.Convert_v1_JSONSchemaProps_To_apiextensions_JSONSchemaProps(&versioned, internal, nil); err != nil {
		return none, fmt.Errorf("converting: %w", err)
	}
	validator, _, err := validation.NewSchemaValidator(internal)
	if err != nil {
		return none, fmt.Errorf("compiling: %w", err)
	}
	structural, err := structuralschema.NewStructural(internal)
	if err != nil {
		return none, fmt.Errorf("reading: %w", err)
	}
	return compiledSchema{validator, structural}, nil
}

// pluginPurpose is the credential a plugin setting names.
func pluginPurpose(name string) (CredentialPurpose, bool) {
	rest, ok := strings.CutPrefix(name, pluginSecretPrefix)
	if !ok || len(k8svalidation.IsDNS1123Label(rest)) > 0 || len(name) > k8svalidation.DNS1123LabelMaxLength {
		return CredentialPurpose{}, false
	}
	return CredentialPurpose{Name: name, Optional: []string{secretKey, usernameKey, passwordKey, tokenKey}}, true
}

// chosenPlugin is an add-on plugin as one cluster installs it.
type chosenPlugin struct {
	name     string
	addon    *plugin.Addon
	settings map[string]any
	raw      []byte
	version  string
	trial    bool
}

// resolve is the one set of rules for a cluster's plugins, for the webhook and the controller alike.
// releases holds which plugin took each release name.
func (p *Plugins) resolve(ctx context.Context, cluster *clusterv1.Cluster, name string, choice PluginChoice, releases map[string]string) (chosenPlugin, field.ErrorList) {
	at := field.NewPath("spec", "topology", "variables").Key(PluginsVariable).Key(name)
	chosen := chosenPlugin{name: name, settings: choice.Settings}
	if _, official := pluginAddons[strings.TrimPrefix(name, plugin.ReservedPrefix)]; official && strings.HasPrefix(name, plugin.ReservedPrefix) {
		return chosen, field.ErrorList{field.Forbidden(at, "is switched on with its own variable")}
	}
	v, trial, err := p.selected(ctx, cluster, name)
	if err == nil && v.file.Addon == nil {
		err = errors.New("it is not an add-on")
	}
	if err != nil {
		return chosen, field.ErrorList{field.Forbidden(at, "cannot be installed: "+err.Error())}
	}
	chosen.addon, chosen.raw, chosen.version, chosen.trial = v.file.Addon, v.raw, v.file.Version, trial
	var errs field.ErrorList
	for i := range chosen.addon.Charts {
		release := chosen.addon.Charts[i].Release
		if other, taken := releases[release]; taken {
			errs = append(errs, field.Forbidden(at, "has the release name "+release+", which "+other+" has too"))
		}
		releases[release] = name
	}
	return chosen, append(errs, PluginSettingFaults(at.Child("settings"), chosen.addon.Settings, choice.Settings)...)
}

// validatePlugins refuses only an entry that is new or changed: a plugin whose file is gone or
// that no longer fits never holds up another change to its cluster.
func (v *ClusterValidator) validatePlugins(ctx context.Context, old, c *clusterv1.Cluster) field.ErrorList {
	choices, err := PluginChoices(c)
	if err != nil {
		return field.ErrorList{field.Invalid(field.NewPath("spec", "topology", "variables").Key(PluginsVariable), "", err.Error())}
	}
	if v.Hooks.Plugins == nil || len(choices) == 0 {
		return nil
	}
	var before map[string]PluginChoice
	if old != nil {
		// An old value that cannot be read leaves every entry new.
		before, _ = PluginChoices(old)
	}
	kept := func(name string) bool {
		was, ok := before[name]
		return ok && reflect.DeepEqual(was, choices[name])
	}
	var errs field.ErrorList
	var dashboards, addedDashboards []string
	releases := map[string]string{}
	names := slices.Sorted(maps.Keys(choices))
	slices.SortStableFunc(names, func(a, b string) int {
		switch {
		case kept(a) == kept(b):
			return 0
		case kept(a):
			return -1
		}
		return 1
	})
	for _, name := range names {
		chosen, faults := v.Hooks.Plugins.resolve(ctx, c, name, choices[name], releases)
		if !kept(name) {
			errs = append(errs, faults...)
		}
		if chosen.addon != nil && chosen.addon.Slot == dashboardSlot {
			dashboards = append(dashboards, name)
			if !kept(name) {
				addedDashboards = append(addedDashboards, name)
			}
		}
	}
	return append(errs, oneDashboard(old, c, dashboards, addedDashboards)...)
}

func pluginProxyName(cluster, release string) string {
	name := cluster + "." + release
	if len(name) <= maxObjectName {
		return name
	}
	return strings.TrimRight(name[:maxObjectName-nameHashLength-1], ".-") + "-" + sha256Of([]byte(name))[:nameHashLength]
}

// globalKubehenge is what every plugin chart is told about its cluster.
func globalKubehenge(cluster *clusterv1.Cluster, addons *Addons) map[string]any {
	proxy := map[string]any{}
	if env := addons.viaProxy; env.url != "" {
		proxy = map[string]any{"httpProxy": env.url, "httpsProxy": env.https(), "noProxy": strings.Join(env.noProxy, ",")}
	}
	return plugin.Globals{
		ClusterName:  cluster.Name,
		Distribution: string(distributionOf(cluster)),
		Domain:       addons.Certificates.Domain,
		StorageClass: defaultStorageClass,
		Proxy:        proxy,
	}.Values()
}

func (c *chosenPlugin) proxies(cluster *clusterv1.Cluster, addons *Addons, mirrors ChartMirrors) ([]*unstructured.Unstructured, error) {
	wanted := make([]chartProxy, 0, len(c.addon.Charts))
	values := maps.Clone(c.settings)
	if values == nil {
		values = map[string]any{}
	}
	values = overlay(values, map[string]any{globalValues: globalKubehenge(cluster, addons)})
	for i := range c.addon.Charts {
		pinned := &c.addon.Charts[i]
		chart, err := ParseChart(pinned.Repository + "/" + pinned.Chart + ":" + pinned.Version)
		if err != nil {
			return nil, err
		}
		chart.Values, chart.Trial = pinned.Values, c.trial
		wanted = append(wanted, chartProxy{pinned.Release, pinned.Release, pinned.Namespace, chart, values})
	}
	proxies, err := chartProxyObjects(cluster, wanted, mirrors)
	if err != nil {
		return nil, err
	}
	for i, proxy := range proxies {
		proxy.SetName(pluginProxyName(cluster.Name, wanted[i].release))
		proxy.SetLabels(map[string]string{pluginLabel: c.name, clusterv1.ClusterNameLabel: cluster.Name})
	}
	return proxies, nil
}

// pluginProxies are the releases of the cluster's plugins. One that cannot be installed now waits
// with a reason, and what it already runs is left alone. One plugin's failure leaves the others'.
func (r *Reconciler) pluginProxies(ctx context.Context, cluster *clusterv1.Cluster, addons *Addons) ([]*unstructured.Unstructured, error) {
	if r.Plugins == nil {
		return nil, nil
	}
	var all []*unstructured.Unstructured
	var failed []error
	releases := map[string]string{}
	for _, name := range slices.Sorted(maps.Keys(addons.Outside)) {
		chosen, faults := r.Plugins.resolve(ctx, cluster, name, addons.Outside[name], releases)
		if len(faults) > 0 {
			addons.pluginWaits = append(addons.pluginWaits, chartWait(name, "the plugin "+name+": "+faults.ToAggregate().Error()))
			continue
		}
		proxies, waits, err := r.pluginReleases(ctx, cluster, addons, &chosen)
		if err != nil {
			failed = append(failed, fmt.Errorf("the plugin %s: %w", name, err))
			continue
		}
		if waits != "" {
			addons.pluginWaits = append(addons.pluginWaits, chartWait(name, waits))
			continue
		}
		for _, proxy := range proxies {
			addons.plugins[addonOf(cluster, proxy.GetName())] = pluginRelease{stamp: string(chosen.raw), version: chosen.version}
		}
		all = append(all, proxies...)
	}
	return all, errors.Join(failed...)
}

// pluginReleases are one plugin's releases, or what they wait for.
func (r *Reconciler) pluginReleases(ctx context.Context, cluster *clusterv1.Cluster, addons *Addons, chosen *chosenPlugin) ([]*unstructured.Unstructured, string, error) {
	taken, err := r.releaseTaken(ctx, cluster, chosen)
	if err != nil || taken != "" {
		return nil, taken, err
	}
	waits, err := r.copyPluginSecrets(ctx, cluster, chosen)
	if err != nil || waits != "" {
		return nil, waits, err
	}
	proxies, err := chosen.proxies(cluster, addons, r.Charts.Mirrors)
	if err != nil {
		return nil, "the plugin " + chosen.name + ": " + err.Error(), nil //nolint:nilerr // this plugin waits, the others go on
	}
	return proxies, "", nil
}

// releaseTaken says which other plugin a release of this one belongs to. That plugin may be
// switched on with a file that cannot be used now, which keeps its releases.
func (r *Reconciler) releaseTaken(ctx context.Context, cluster *clusterv1.Cluster, chosen *chosenPlugin) (string, error) {
	for i := range chosen.addon.Charts {
		release := chosen.addon.Charts[i].Release
		proxy := &unstructured.Unstructured{}
		proxy.SetGroupVersionKind(helmChartProxyGVK)
		err := r.Client.Get(ctx, client.ObjectKey{Namespace: cluster.Namespace, Name: pluginProxyName(cluster.Name, release)}, proxy)
		if apierrors.IsNotFound(err) {
			continue
		}
		if err != nil {
			return "", fmt.Errorf("reading the release %s: %w", release, err)
		}
		if owner := proxy.GetLabels()[pluginLabel]; owner != "" && owner != chosen.name {
			return "the plugin " + chosen.name + ": the release name " + release + " belongs to the plugin " + owner, nil
		}
	}
	return "", nil
}

// copyPluginSecrets puts each stored credential the settings name into the plugin's namespaces,
// as a Secret of that name. It says what is missing.
func (r *Reconciler) copyPluginSecrets(ctx context.Context, cluster *clusterv1.Cluster, chosen *chosenPlugin) (string, error) {
	data := map[string]map[string][]byte{}
	for _, name := range PluginSecrets(chosen.addon.Settings, chosen.settings) {
		stored, ok, err := r.credential(ctx, cluster, pluginSecretPrefix+name)
		if err != nil {
			return "", err
		}
		if !ok {
			return "the stored credential " + pluginSecretPrefix + name, nil
		}
		data[name] = stored
	}
	if len(data) == 0 {
		return "", nil
	}
	workload, found, err := r.Remotes.get(ctx, cluster)
	if err != nil || !found {
		return "the cluster's API server", err
	}
	if copied := copiedSecretsOf(cluster); !slices.Contains(copied, chosen.name) {
		if err := r.recordCopiedSecrets(ctx, cluster, append(copied, chosen.name)); err != nil {
			return "", err
		}
	}
	namespaces := map[string]bool{}
	for i := range chosen.addon.Charts {
		namespaces[chosen.addon.Charts[i].Namespace] = true
	}
	for _, namespace := range slices.Sorted(maps.Keys(namespaces)) {
		if err := putSecrets(ctx, workload.client, namespace, data, map[string]string{pluginLabel: chosen.name}); err != nil {
			r.Remotes.forget(cluster)
			return "", err
		}
	}
	return "", nil
}

func copiedSecretsOf(cluster *clusterv1.Cluster) []string {
	return strings.FieldsFunc(cluster.Annotations[pluginSecretsAnnotation], func(c rune) bool { return c == ',' })
}

func (r *Reconciler) recordCopiedSecrets(ctx context.Context, cluster *clusterv1.Cluster, names []string) error {
	slices.Sort(names)
	var value any
	if len(names) > 0 {
		value = strings.Join(names, ",")
	}
	patch, err := json.Marshal(map[string]any{"metadata": map[string]any{annotationsKey: map[string]any{pluginSecretsAnnotation: value}}})
	if err == nil {
		err = r.Client.Patch(ctx, cluster.DeepCopy(), client.RawPatch(types.MergePatchType, patch))
	}
	if err != nil {
		return fmt.Errorf("recording whose secrets the cluster holds: %w", err)
	}
	if cluster.Annotations == nil {
		cluster.Annotations = map[string]string{}
	}
	cluster.Annotations[pluginSecretsAnnotation] = strings.Join(names, ",")
	return nil
}

// removePlugins removes what a plugin installed once a person took it out of the cluster's
// plugins. Nothing else removes it: not a missing, withdrawn, damaged or unfitting file.
// It says whether copied secrets still wait for a release to be gone.
func (r *Reconciler) removePlugins(ctx context.Context, cluster *clusterv1.Cluster, chosen map[string]PluginChoice) (bool, error) {
	list := &unstructured.UnstructuredList{}
	list.SetGroupVersionKind(helmChartProxyGVK.GroupVersion().WithKind("HelmChartProxyList"))
	err := r.Client.List(ctx, list, client.InNamespace(cluster.Namespace),
		client.MatchingLabels{clusterv1.ClusterNameLabel: cluster.Name}, client.HasLabels{pluginLabel})
	if err != nil {
		return false, fmt.Errorf("listing the plugin releases: %w", err)
	}
	store := PluginStore{Kube: r.Client, Namespace: r.ClassNamespace}
	gone := client.ObjectKeyFromObject(cluster)
	var failed []error
	installed := map[string]bool{}
	for i := range list.Items {
		name := list.Items[i].GetLabels()[pluginLabel]
		installed[name] = true
		if _, on := chosen[name]; on {
			continue
		}
		if err := dropTries(ctx, r.Reader, store, gone, func(tried string) bool { return tried == name }); err != nil {
			failed = append(failed, err)
			continue
		}
		if err := client.IgnoreNotFound(r.Client.Delete(ctx, &list.Items[i])); err != nil {
			failed = append(failed, fmt.Errorf("removing add-on %s: %w", list.Items[i].GetName(), err))
		}
	}
	waiting := false
	for _, name := range copiedSecretsOf(cluster) {
		if _, on := chosen[name]; on {
			continue
		}
		if installed[name] {
			waiting = true
			continue
		}
		if err := r.deleteCopiedSecrets(ctx, cluster, name); err != nil {
			failed = append(failed, err)
		}
	}
	return waiting, errors.Join(failed...)
}

// deleteCopiedSecrets deletes the secrets Kubehenge created for a plugin that is gone.
func (r *Reconciler) deleteCopiedSecrets(ctx context.Context, cluster *clusterv1.Cluster, name string) error {
	workload, found, err := r.Remotes.get(ctx, cluster)
	if err != nil || !found {
		return err
	}
	list := &corev1.SecretList{}
	if err := workload.client.List(ctx, list, client.MatchingLabels{pluginLabel: name}); err != nil {
		r.Remotes.forget(cluster)
		return fmt.Errorf("listing the secrets of the plugin %s: %w", name, err)
	}
	for i := range list.Items {
		if err := client.IgnoreNotFound(workload.client.Delete(ctx, &list.Items[i])); err != nil {
			return fmt.Errorf("deleting Secret %s/%s: %w", list.Items[i].Namespace, list.Items[i].Name, err)
		}
	}
	return r.recordCopiedSecrets(ctx, cluster, slices.DeleteFunc(copiedSecretsOf(cluster), func(n string) bool { return n == name }))
}
