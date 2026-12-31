package mcp

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"net/url"
	"reflect"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	sdk "github.com/modelcontextprotocol/go-sdk/mcp"
	"sigs.k8s.io/yaml"

	"github.com/kubehenge/kubehenge/pkg/assist"
	"github.com/kubehenge/kubehenge/pkg/redact"
)

// view is one call of the interface and the fields of its answer an assistant is shown.
type view struct {
	name, method, path string
	// need, query and body are arguments. need are those required beside the path's.
	need, query, body []string
	// bodyArg is the argument that is the whole body.
	bodyArg string
	// wrap is the name a list is answered under.
	wrap string
	// spec names the fields: a{b} an object, a[b] a list, ~a text a workload can write, a! as it is,
	// a* all of it, its secrets named and not shown.
	spec string
	// pick is the argument that names the one element of the list to answer with.
	pick string
	// prepare reshapes the whole answer before its fields are picked.
	prepare func(map[string]any)
	// oldestFirst lists lose their start when they do not fit.
	oldestFirst bool
	// paged is the name of a text too long for one answer, which is read in parts.
	paged string
	// plainText is an answer that is not JSON.
	plainText bool
	// link answers with the address of path, where a person gets a file, and reads nothing.
	link bool
}

const (
	clusterPath = "/api/clusters/{namespace}/{cluster}"

	summarySpec = "namespace name class distribution version running phase available paused deleting createdBy " +
		"assistantsReadOnly=readOnly " +
		"~stalled ~controllerError controlPlane{desired ready available upToDate} workers{desired ready available upToDate}"

	// Each variable a class has, and * for all of one.
	variablesSpec = "variables{controlPlaneEndpoint* network* storage storageClasses* vmIDRange* nodeNamePrefix allowedNodes " +
		"hostOutageGraceMinutes proxmoxHA* csi* ccm* controlPlaneMachine* workerMachine* headlamp{enabled access hostname tlsSecret} " +
		"monitoring{enabled hostname tlsSecret alertReceivers[type smarthost from to username requireTLS channel] " +
		"remoteWrite{url auth username} externalAlertmanagers{urls auth username}} " +
		"logs{enabled collector retentionDays sizeGiB outputs[name kind endpoint caBundle streams auth*]} " +
		"backups* etcdSnapshots* podSecurity* namespaceLabels* istio* clusterMesh* loadBalancer* rancher* certificates* " +
		"gitops{enabled engine repository* auth existingSecret knownHosts hostname tlsSecret admins signIn* ui*} " +
		"securityGroups* firewall* egressProxy* registryMirrors* trustedCAs* siteCAs* releaseMirror* oidc* cis* etcd* workerNodes* " +
		"nodeCustomisation* nodeCustomisationRevision* nodeOS upgrades* autoscaler* cni talosVersion}"

	clusterSpec = summarySpec + " created autoUpgraded conditions[type status reason ~message since expected] endpoint pods services " +
		"workerPools[name label class replicas autoscaling{min max} machine* timeouts* nodes*] " + variablesSpec + " pool allowed! blocked! " +
		"machines[state name blocked silenced node proxmoxNode vm vmid role pool version talos phase ready ~waiting replacing " +
		"held heldUntil addresses created ~stalled forgetRefused] silenced{until change auto} changing nodeOS " +
		"talos{version image upgrading upgraded failed ~waiting held} gitops{deployKey deployKeyFingerprint deployKeyUrl keyState} " +
		"deletedAt generation"

	attentionSpec = "attention[severity section ~what ~message since pod{namespace name node} machine accept docs command silenced]"

	conditionsSpec = "conditions[type status reason ~message since]"

	eventSpec = "source type ~reason ~message ~object count first last action"

	healthSpec = "read verdict " + attentionSpec + " ~workload " +
		"nodes{items[name machine role pool joined ready down silent since ~message pressure unschedulable ~taints kubelet " +
		"cpu{requested allocatable} memory{requested allocatable} pods vm{id node status cpu cores memory maxMemory uptime load} " +
		"memoryUse{used max source} leaving silenced] ~error truncated} " +
		"pods{items[namespace name node severity ~reason ~message restarts since] ~error truncated} " +
		"volumes{items[namespace name storageClass since] ~error truncated} " +
		"addons{items[name release namespace chart version status revision ready ~message since] ~error truncated} " +
		"pools{items[name desired ready available upToDate rollingOut ~message autoscaling autoscalerDown] ~error truncated} " +
		"healthChecks{items[name expected healthy allowed ~message remediating] ~error truncated} " +
		"events{items[" + eventSpec + "] ~error truncated} " +
		"alerts{items[~name ~title severity namespace ~summary since silenced] ~error truncated} " +
		"controlPlane{kind " + conditionsSpec + " ~error} clusterConditions[type status reason ~message since]"

	runSpec = "runs[id kind namespace cluster ~what state phase by started finished ~error " +
		"steps[name at state ~detail how machines[name role pool proxmoxNode vmid state]] from to settings action restore " +
		"snapshot release eventsSince]"

	activitySpec = "since entries[at user ~what cluster failed ~details] ~error events{items[" + eventSpec + "] ~error truncated}"

	snapshotSpec = "snapshots[name time kubernetesVersion distribution revision etcdVersion sha256 size storedSize]"

	storagesSpec = "storages[storage node shared content active type backing sparse preallocation avail total usable]"

	nodesSpec = "nodes[node online fault memory maxMemory]"

	resultsSpec = "{~velero ~cluster namespaces[namespace ~messages] more}"
)

const toolGetCluster = "get_cluster"

var reads = map[string][]view{
	"list_clusters": {{name: keyClusters, path: "/api/clusters", wrap: keyClusters, spec: "clusters[" + summarySpec + "]"}},
	toolGetCluster: {
		{name: "cluster", path: clusterPath, spec: clusterSpec},
		{name: "gitops_key", path: clusterPath + "/gitops/key", spec: "deployKey deployKeyFingerprint state ~problem"},
		{name: "ingress_ca", path: clusterPath + "/certificates/ca", spec: keyCertificate + "!", plainText: true},
		{name: "spec", path: clusterPath + "/spec", spec: "spec!", plainText: true, prepare: shownSpec, paged: argSpec},
	},
	"check_cluster_health": {
		{name: "cluster", path: clusterPath + "/health", spec: healthSpec},
		{
			name: "fleet", path: "/api/fleet/health", wrap: keyClusters,
			spec:    "clusters[namespace name read verdict ~workload " + attentionSpec + " more silenced problems failingPods morePods]",
			prepare: podsInAttention,
		},
	},
	"check_upgrade": {{
		name: "upgrade", path: clusterPath + "/upgrade-checks", need: []string{argVersion}, query: []string{argVersion},
		spec:    "next blockers removedAPIs[api removedIn requests seen] webhooks[kind name service ~why] ~unchecked basis ~lines",
		prepare: upgradeNext,
	}},
	"get_history": {
		{
			name: "events", path: clusterPath + "/events", need: []string{argSince}, query: []string{argSince},
			wrap: "events", spec: "events[" + eventSpec + "]", oldestFirst: true,
		},
		{name: "cluster_activity", path: clusterPath + "/activity", query: []string{keyDays}, spec: activitySpec},
		{name: "runs", path: "/api/runs", wrap: "runs", spec: runSpec},
		{name: "activity", path: "/api/activity", query: []string{keyDays}, spec: activitySpec},
	},
	"list_backups": {
		{
			name: "backups", path: clusterPath + "/backups",
			spec: "enabled target reachable ~message location ~locationMessage lastBackup " +
				"backups[name phase scheduled by started completed expires items total warnings errors ~failure ~refused from deleting " +
				"~deleteErrors] restores[name backup phase by namespaces excludedNamespaces resources excludedResources " +
				"volumeData from started completed items total warnings errors ~failure ~refused volumes volumesDone bytesDone " +
				"bytesTotal] sources[cluster phase ~message volumeData] ~attention canBackUp canDelete canRestore blocked",
		},
		{
			name: "etcd", path: clusterPath + "/etcd-snapshots",
			spec: "enabled target schedule timeZone keep distributionUpload last condition{type status reason ~message since} requested " +
				snapshotSpec + " ~message " +
				"restore{snapshot phase by requestedAt failedIn machine node ~message started finished} restoring automatic " +
				"canSnapshot canRestore",
		},
		{
			name: "removed", path: "/api/removed-etcd-snapshots/{namespace}", wrap: keyClusters,
			spec: "clusters[namespace name keys " + snapshotSpec + "]",
		},
		{name: viewManagement, path: "/api/appliance/etcd-backups/snapshots", spec: snapshotSpec + " ~error"},
	},
	toolAppliance: {
		{
			name: "setup", path: "/api/setup",
			spec: "appliance ready allowed blocked! job{user automatic kind started finished state ~error stale stages} backup " +
				"certificateExpires applianceVMID addressMoved{from to} diskFull{usedPercent freeMiB backupCopy} " +
				"credentialsExpire proxmoxInsecure resumes upgrade{applied carried behind changes[component from to]} " +
				"busyClusters activityFollows siteCAPlaces siteFault managementMembers[name node removed] timeServers " +
				"sessionIdleSeconds sessionMaxSeconds settings*",
		},
		{
			name: "health", path: "/api/setup/health",
			spec: "answers ~error nodes[name ready ~message kubelet os] controllers[namespace name ready wanted] " +
				"proxmox{ok ~error blind tokens[name problem ~message] unreachable[node reason] noQuorum checked} " +
				"etcd{healthy members} unowned{checked vms[vmid name node pool]} backupWarning " +
				"backups{where last ~error sameHost} specsUnstored{clusters ~reason since} slowStorage proxmoxNote verdict",
		},
		{
			name: "upgrades", path: "/api/appliance/upgrades",
			spec: "appliance version available checking rebuilds ~error checked steps settings{policy hour timeZone} settingsError " +
				"status{state from to time ~error rolledBack step} management{possible on by since user keyLost refused failed " +
				"waiting imageStorage tokenBlocked}",
		},
		{
			name: "reboot_ready", path: "/api/appliance/reboot-ready", query: []string{argNode},
			spec: "checked ready blocker nodes[node ready blocker note unknown]",
		},
		{
			name: "backups", path: "/api/appliance/etcd-backups",
			spec: "last next ~error failed taking warning exportDue exportedAt summary{where last ~error sameHost} " +
				"specsUnstored{clusters ~reason since}",
		},
		{name: "notifications", path: "/api/notifications", wrap: "notifications", spec: "notifications[kind at ~title ~error]"},
		{
			name: keyCertificate, path: "/api/appliance/certificate",
			spec: "source subject dnsNames ipAddresses issuer notBefore notAfter fingerprint publicURL publicNameCovered " +
				"notServed changeable acme{directory email proof profile dnsProvider dnsCredentialsSet state ~error}",
		},
		{name: "acme_providers", path: "/api/appliance/certificate/acme/providers", spec: "providers variablesListed"},
		{name: "api_tokens", path: "/api/tokens", spec: "user readOnly tokens[name ~comment expires privsep]"},
	},
	"get_capacity": {
		{name: "nodes", path: routeNodes, wrap: "nodes", spec: nodesSpec},
		{name: keyStorages, path: "/api/proxmox/storages", wrap: keyStorages, spec: storagesSpec},
	},
	"list_templates": {
		{
			name: "templates", path: "/api/templates",
			spec: "templates[vmid node name tags line build built newest older inUse nodeOS unused " +
				"hardware{cpuType ssd discard ioThread numa} rollout{clusters why}] down[vmid node name] unread blocked " +
				"refresh{weekday time timeZone soakHours creatorBuilds next requested last} " +
				"nodeOSes[title cpuType mac default unreleased]",
		},
		{name: "builds", path: "/api/template-builds", spec: "allowed requested building"},
		{name: "pins", path: "/api/release-pins", spec: "pins[version file by at inUse] checks"},
	},
	"get_setting_options": {
		{
			name: argClass, path: "/api/classes", need: []string{argClass}, pick: argClass, wrap: keyClasses,
			spec: "classes[name distribution variables[name required schema{openAPIV3Schema{type description enum default}}] " +
				"versionFormat noTemplate nodeOSes releaseMirror* searchDomains " +
				"registryMirrors* siteCA blocked]",
		},
		{
			name: "free_addresses", method: http.MethodPost, path: "/api/proxmox/nodes/{node}/bridges/{bridge}/free",
			body: []string{"vlan", "nodes", "check", "families", "gateway", "prefix", "gateway6", "prefix6"},
			spec: "network endpoint addresses full network6 endpoint6 addresses6 full6 answering",
		},
		{
			name: "versions", path: "/api/versions/{distribution}", query: []string{"nodeOS"},
			spec: "versions older stable error",
		},
		{
			name: "bridges", path: "/api/proxmox/nodes/{node}/bridges", wrap: "bridges",
			spec: "bridges[bridge node vlanAware comment cidr gateway cidr6 gateway6 mtu zone zoneType alias usable]",
		},
		{
			name: keyClasses, path: "/api/classes", wrap: keyClasses,
			spec: "classes[name distribution versionFormat noTemplate nodeOSes releaseMirror* searchDomains " +
				"registryMirrors* siteCA blocked]",
		},
		{name: "talos_releases", path: "/api/talos/releases", spec: "templates releases default kubernetes! error"},
		{name: "nodes", path: routeNodes, wrap: "nodes", spec: nodesSpec},
		{name: keyStorages, path: "/api/proxmox/storages", wrap: keyStorages, spec: storagesSpec},
		{name: keyDNS, path: "/api/proxmox/nodes/{node}/dns", spec: "search dns1 dns2 dns3"},
		{name: "time_zone", path: "/api/proxmox/nodes/{node}/timezone", spec: argTimeZone},
		{
			name: "ha_rules", path: "/api/proxmox/ha-rules",
			spec: "readable offered rules[rule comment nodes negative strict allowed]",
		},
		{name: "datacenter_firewall", path: "/api/proxmox/datacenter-firewall", spec: keyState},
		{name: "vm_id_range", path: "/api/setup/vm-id-range", spec: "range{start end}"},
	},
	"propose_cluster": {{
		name: "proposal", method: http.MethodPost, path: "/api/clusters/proposal",
		body: []string{
			"name", argDistribution, argVersion, argControlPlanes, argWorkers, "namespace", "bridge", "storage",
			argTimeZone, "endpoint", "addresses", "gateway", keyDNS,
		},
		spec: "cluster{namespace name class version controlPlaneReplicas workerReplicas " + variablesSpec + "} " +
			"choices[field value reason] questions[field question answers]",
	}},
	"plan_change": {
		{
			name: "plan", method: http.MethodPost, path: clusterPath + "/plan", need: []string{argChange}, bodyArg: argChange,
			spec: "cluster{" + clusterSpec + "} changes[setting effect] warnings",
		},
		{
			name: "pod_security", path: clusterPath + "/pod-security-check",
			spec: "checked truncated refused[namespace name ~reasons] skipped",
		},
	},
	"get_logs": {
		{
			name: "pod", path: clusterPath + "/pods/{pod_namespace}/{pod}/logs", query: []string{"container", argSearch, argSince},
			spec: "container previous ~lines more searched",
		},
		{name: "restore", path: clusterPath + "/restores/{restore}/log", query: []string{argSearch, argSince}, spec: "~lines more searched"},
		{
			name: "restore_results", path: clusterPath + "/restores/{restore}/results",
			spec: "warnings" + resultsSpec + " errors" + resultsSpec,
		},
		{name: argBackup, path: clusterPath + "/backups/{backup}/log", query: []string{argSearch, argSince}, spec: "~lines more searched"},
		{name: "support_bundle", path: clusterPath + "/support-bundle", spec: keyLink, link: true},
		{name: "management_bundle", path: "/api/setup/management-bundle", spec: keyLink, link: true},
	},
	"get_kubeconfig": {
		{name: "kubeconfig", path: clusterPath + "/kubeconfig", spec: "kubeconfig!", plainText: true},
		{name: "talosconfig", path: clusterPath + "/talosconfig", spec: "talosconfig!", plainText: true},
		{name: "management_credential", path: "/administration/management", spec: keyLink, link: true},
		{name: "export", path: "/administration", spec: keyLink, link: true},
		{name: "etcd_snapshot", path: "/clusters/{namespace}/{cluster}/backups", spec: keyLink, link: true},
	},
	"get_boot_log": {
		{name: "log", path: clusterPath + "/machines/{machine}/boot-log", spec: "asked log{read ~error ~sections}"},
		{
			name: "ask", method: http.MethodPost, path: clusterPath + "/machines/{machine}/boot-log",
			spec: "asked log{read ~error ~sections}",
		},
	},
}

// The JSON types of the schemas.
const (
	typeObject  = "object"
	typeArray   = "array"
	typeString  = "string"
	typeInteger = "integer"
	typeBoolean = "boolean"
	typeNull    = "null"
)

// argumentTypes are the arguments that are not a string.
var argumentTypes = map[string]string{
	argControlPlanes: typeInteger,
	argWorkers:       typeInteger,
	keyDays:          typeInteger,
	"vlan":           typeInteger,
	"nodes":          typeInteger,
	"prefix":         typeInteger,
	"prefix6":        typeInteger,
	"addresses":      typeArray,
	keyDNS:           typeArray,
	"check":          typeArray,
	"families":       typeArray,
	argChange:        typeObject,
	argPart:          typeInteger,
}

var (
	pathParam = regexp.MustCompile(`\{(\w+)\}`)
	// pathValue keeps an argument from reaching another route.
	pathValue = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]*$`)
)

func (v *view) pathArguments() []string {
	matches := pathParam.FindAllStringSubmatch(v.path, -1)
	names := make([]string, 0, len(matches))
	for _, m := range matches {
		names = append(names, m[1])
	}
	return names
}

func (v *view) required() []string { return append(v.pathArguments(), v.need...) }

func (v *view) arguments() []string {
	names := slices.Concat(v.required(), v.query, v.body)
	if v.pick != "" {
		names = append(names, v.pick)
	}
	if v.paged != "" {
		names = append(names, argPart)
	}
	return names
}

func inputSchema(names []string, required ...string) map[string]any {
	properties := map[string]any{}
	for _, name := range names {
		kind := argumentTypes[name]
		if kind == "" {
			kind = typeString
		}
		property := map[string]any{"type": kind}
		if kind == typeArray {
			property[keyItems] = map[string]any{"type": typeString}
		}
		properties[name] = property
	}
	out := map[string]any{"type": typeObject, keyProperties: properties, keyAdditional: false}
	if len(required) > 0 {
		out["required"] = required
	}
	return out
}

func readInput(views []view) map[string]any {
	var names []string
	viewNames := make([]string, 0, len(views))
	for i := range views {
		names = append(names, views[i].arguments()...)
		viewNames = append(viewNames, views[i].name)
	}
	// What every view requires, the tool requires.
	required := views[0].required()
	for i := range views {
		need := views[i].required()
		required = slices.DeleteFunc(required, func(name string) bool { return !slices.Contains(need, name) })
	}
	out := inputSchema(names, required...)
	if len(views) > 1 {
		if properties, ok := out[keyProperties].(map[string]any); ok {
			properties["view"] = map[string]any{"type": typeString, keyEnum: viewNames}
		}
	}
	return out
}

type arguments map[string]any

func (a arguments) text(name string) string {
	switch v := a[name].(type) {
	case string:
		return v
	case json.Number:
		return v.String()
	}
	return ""
}

func decode(raw []byte, into any) error {
	d := json.NewDecoder(bytes.NewReader(raw))
	d.UseNumber()
	if err := d.Decode(into); err != nil {
		return fmt.Errorf("reading JSON: %w", err)
	}
	return nil
}

// readArguments takes only what the input schema names, each as its schema says.
func readArguments(raw []byte, schema map[string]any) (arguments, error) {
	args := arguments{}
	if len(raw) > 0 {
		if err := decode(raw, &args); err != nil {
			return nil, errors.New("the arguments are not a JSON object")
		}
	}
	return args, checkFields(args, schema, "")
}

func checkFields(fields, schema map[string]any, at string) error {
	properties := asType[map[string]any](schema[keyProperties])
	others, open := schema[keyAdditional].(map[string]any)
	for _, name := range slices.Sorted(maps.Keys(fields)) {
		property, ok := properties[name].(map[string]any)
		if !ok && open {
			property, ok = others, true
		}
		if !ok {
			return errors.New("unknown argument " + strconv.Quote(short(at+name)))
		}
		if err := check(fields[name], property, short(at+name)); err != nil {
			return err
		}
	}
	required := asType[[]string](schema["required"])
	for _, name := range required {
		if _, given := fields[name]; !given {
			return errors.New(at + name + " is required")
		}
	}
	return nil
}

func check(value any, schema map[string]any, at string) error {
	kinds, several := schema["type"].([]string)
	if !several {
		kind := asType[string](schema["type"])
		kinds = []string{kind}
	}
	if !slices.Contains(kinds, typeOf(value)) {
		return fmt.Errorf("%s is not of type %s", at, strings.Join(kinds, " or "))
	}
	if values, ok := schema[keyEnum].([]any); ok && !slices.ContainsFunc(values, func(e any) bool { return fmt.Sprint(e) == fmt.Sprint(value) }) {
		return fmt.Errorf("%s is not one of %v", at, values)
	}
	switch v := value.(type) {
	case json.Number:
		n, err := v.Int64()
		if least, ok := schema[keyMinimum].(int); ok && err == nil && n < int64(least) {
			return fmt.Errorf("%s is under %d", at, least)
		}
		if most, ok := schema["maximum"].(int); ok && err == nil && n > int64(most) {
			return fmt.Errorf("%s is over %d", at, most)
		}
	case []any:
		items := asType[map[string]any](schema[keyItems])
		for i, element := range v {
			if err := check(element, items, at+"["+strconv.Itoa(i)+"]"); err != nil {
				return err
			}
		}
	case map[string]any:
		if schema[keyProperties] != nil || schema[keyAdditional] != nil {
			return checkFields(v, schema, at+".")
		}
	}
	return nil
}

func typeOf(value any) string {
	switch v := value.(type) {
	case nil:
		return typeNull
	case bool:
		return typeBoolean
	case string:
		return typeString
	case json.Number:
		if _, err := v.Int64(); err == nil {
			return typeInteger
		}
	case []any:
		return typeArray
	case map[string]any:
		return typeObject
	}
	return ""
}

// choose is the named view, or the first whose required arguments are all given.
func choose(views []view, args arguments) (*view, error) {
	named := args.text("view")
	var missing []string
	for i := range views {
		v := &views[i]
		// A link is given only when asked for by its view.
		if named != "" && v.name != named || named == "" && v.link {
			continue
		}
		need := slices.DeleteFunc(v.required(), func(name string) bool { _, given := args[name]; return given })
		if len(need) == 0 {
			return v, nil
		}
		if missing == nil {
			missing = need
		}
		if named != "" {
			break
		}
	}
	if len(missing) == 0 {
		return nil, errors.New("unknown view")
	}
	return nil, errors.New("needs " + strings.Join(missing, ", "))
}

// target is the view's path and query with the arguments put in.
func (v *view) target(args arguments) (string, error) {
	path := v.path
	for _, name := range v.pathArguments() {
		value := args.text(name)
		if !pathValue.MatchString(value) {
			return "", errors.New(name + " is not a name")
		}
		path = strings.Replace(path, "{"+name+"}", value, 1)
	}
	query := url.Values{}
	for _, name := range v.query {
		if value := args.text(name); value != "" {
			query.Set(name, value)
		}
	}
	if len(query) > 0 {
		path += "?" + query.Encode()
	}
	return path, nil
}

func (v *view) requestBody(args arguments) ([]byte, error) {
	var body any
	switch {
	case v.bodyArg != "":
		body = args[v.bodyArg]
	case len(v.body) > 0:
		fields := map[string]any{}
		for _, name := range v.body {
			if value, given := args[name]; given {
				fields[name] = value
			}
		}
		body = fields
	default:
		return nil, nil
	}
	raw, err := json.Marshal(body)
	if err != nil {
		return nil, fmt.Errorf("writing the body: %w", err)
	}
	return raw, nil
}

func (v *view) httpMethod() string {
	if v.method == "" {
		return http.MethodGet
	}
	return v.method
}

// chosen is the view a call asks for and the address it reads.
func chosen(views []view, args arguments) (*view, string, error) {
	v, err := choose(views, args)
	if err != nil {
		return nil, "", err
	}
	path, err := v.target(args)
	return v, path, err
}

// viewManagement is the view, and the job step, of the management cluster.
const viewManagement = "management"

func (s *server) read(a *assist.Action, views []view) call {
	return func(ctx context.Context, g *assist.Grant, args arguments) *sdk.CallToolResult {
		s.defaultEvents(a.Name, args)
		if a.Name == toolBackups && args.text(argNamespace) == "" && args.text("view") != viewManagement {
			return s.everyBackup(ctx, g, a, views, args)
		}
		v, path, err := chosen(views, args)
		if err != nil {
			return failed(codeBadInput, err.Error(), nextInput)
		}
		if d := assist.Decide(&assist.Call{Grant: g, Action: a.Name, Now: s.now()}); d.Verdict != assist.Run {
			return refused(d)
		}
		if v.link {
			return fitted(map[string]any{keyLink: strings.TrimSuffix(s.Address(), "/") + path}, v)
		}
		if changed, ok := args[v.bodyArg].(map[string]any); ok {
			if stopped := s.unhide(ctx, g, args.text(argNamespace), args.text(argCluster), changed); stopped != nil {
				return stopped
			}
		}
		body, err := v.requestBody(args)
		if err != nil {
			return failed(codeBadInput, err.Error(), nextInput)
		}
		raw, stopped := s.answerOf(ctx, g, v.httpMethod(), path, body)
		if stopped != nil {
			return stopped
		}
		return s.show(g, a, v, args, raw)
	}
}

func (s *server) answerOf(ctx context.Context, g *assist.Grant, method, path string, body []byte) ([]byte, *sdk.CallToolResult) {
	status, raw, err := s.Reader.Read(ctx, g, method, path, body)
	switch {
	case errors.Is(err, ErrNoCluster):
		return nil, failed(codeUnavailable, "The management cluster does not answer or is not set up",
			"get_appliance and get_capacity still read what the appliance knows. "+
				"Call get_appliance with view health, then tell the person")
	case err != nil:
		return nil, failed(codeUnavailable, "The appliance cannot answer", nextRetry)
	case status >= http.StatusMultipleChoices:
		return nil, interfaceError(g, status, raw)
	}
	return raw, nil
}

// defaultEvents sets the start of the events asked for without one, and reads those of no cluster
// from the activity, the only place the interface lists them.
func (s *server) defaultEvents(tool string, args arguments) {
	if tool != toolHistory || args.text("view") != "events" {
		return
	}
	if args.text(argNamespace) == "" && args.text(argCluster) == "" {
		args["view"] = "activity"
		return
	}
	if args[argSince] != nil {
		return
	}
	days, err := strconv.Atoi(args.text(keyDays))
	if err != nil || days < 1 {
		days = 1
	}
	args[argSince] = s.now().AddDate(0, 0, -days).UTC().Format(time.RFC3339)
}

// everyBackup is one view of the backups for every cluster the person may see, for a call that
// names no namespace.
func (s *server) everyBackup(ctx context.Context, g *assist.Grant, a *assist.Action, views []view, args arguments) *sdk.CallToolResult {
	name := args.text("view")
	if name == "" {
		name = views[0].name
	}
	i := slices.IndexFunc(views, func(v view) bool { return v.name == name })
	if i < 0 {
		return failed(codeBadInput, "unknown view", nextInput)
	}
	v := views[i]
	if d := assist.Decide(&assist.Call{Grant: g, Action: a.Name, Now: s.now()}); d.Verdict != assist.Run {
		return refused(d)
	}
	var clusters []struct {
		Namespace string `json:"namespace"`
		Name      string `json:"name"`
	}
	if stopped := s.fetch(ctx, g, http.MethodGet, "/api/clusters", nil, &clusters); stopped != nil {
		return stopped
	}
	perNamespace := v.wrap == keyClusters
	all, read := []any{}, map[string]bool{}
	for _, c := range clusters {
		of := arguments{argNamespace: c.Namespace, argCluster: c.Name}
		if only := args.text(argCluster); only != "" && only != c.Name && !perNamespace || perNamespace && read[c.Namespace] {
			continue
		}
		read[c.Namespace] = true
		path, err := v.target(of)
		if err != nil {
			return failed(codeBadInput, err.Error(), nextInput)
		}
		raw, stopped := s.answerOf(ctx, g, v.httpMethod(), path, nil)
		if stopped != nil {
			return stopped
		}
		entries, err := v.listEntries(raw, c.Namespace, c.Name)
		if err != nil {
			return failed(codeFailed, "The answer is unreadable", nextRetry)
		}
		all = append(all, entries...)
	}
	raw, err := json.Marshal(all)
	if err != nil {
		return failed(codeFailed, "The answer is unreadable", nextRetry)
	}
	if !perNamespace {
		v.wrap, v.spec = keyClusters, "clusters[namespace name "+v.spec+"]"
	}
	return s.show(g, a, &v, args, raw)
}

// listEntries are one answer's entries in the list over every cluster: a namespace's list as it is,
// a cluster's answer under its name.
func (v *view) listEntries(raw []byte, namespace, name string) ([]any, error) {
	if v.wrap == keyClusters {
		var entries []any
		err := decode(raw, &entries)
		return entries, err
	}
	one := map[string]any{}
	if err := decode(raw, &one); err != nil {
		return nil, err
	}
	one["namespace"], one["name"] = namespace, name
	return []any{one}, nil
}

func upgradeNext(answer map[string]any) {
	if len(asType[[]any](answer["blockers"])) == 0 {
		answer["next"] = "Nothing blocks it. To upgrade, call upgrade_cluster, which asks the person about any finding"
	}
}

// podsInAttention puts each cluster's failing pods where its other faults are, and counts them.
func podsInAttention(answer map[string]any) {
	for _, c := range asType[[]any](answer[keyClusters]) {
		cluster := asType[map[string]any](c)
		failing := asType[[]any](cluster["failing"])
		if len(failing) == 0 {
			continue
		}
		cluster["attention"] = append(asType[[]any](cluster["attention"]), failing...)
		pods, _ := strconv.Atoi(arguments(cluster).text("failingPods"))
		problems, _ := strconv.Atoi(arguments(cluster).text("problems"))
		cluster["problems"] = problems + pods
	}
}

func interfaceError(g *assist.Grant, status int, raw []byte) *sdk.CallToolResult {
	var answer struct {
		Error string `json:"error"`
	}
	if err := json.Unmarshal(raw, &answer); err != nil || answer.Error == "" {
		answer.Error = http.StatusText(status)
	}
	code, next := codeFailed, nextTell
	switch status {
	case http.StatusBadRequest, http.StatusUnprocessableEntity:
		code, next = codeBadInput, nextInput
	case http.StatusUnauthorized, http.StatusForbidden:
		code, next = codeForbidden, "Ask the person. Their Proxmox VE rights decide"
	case http.StatusNotFound:
		code, next = codeNotFound, "Check the names with a list tool"
	case http.StatusConflict:
		code, next = codeConflict, "Do what the message says, then call again"
	case http.StatusBadGateway, http.StatusServiceUnavailable, http.StatusGatewayTimeout:
		code, next = codeUnavailable, nextRetry
	}
	body := map[string]any{keyCode: code, "next": next, "message": short(redact.Line(plain(answer.Error)))}
	// The appliance's own words for what Proxmox VE did are no workload's text.
	if status >= http.StatusInternalServerError && !strings.HasPrefix(answer.Error, "Proxmox VE") {
		// A server fault's text can quote what a workload wrote.
		body["message"] = "The appliance cannot answer"
		addOutput(body, g, []string{answer.Error})
	}
	return failedWith(body)
}

// addOutput puts text a workload can write where its name marks it, unless Logs is off.
func addOutput(body map[string]any, g *assist.Grant, lines []string) {
	if len(lines) == 0 {
		return
	}
	if g.State("get_logs") == assist.Off {
		body["cluster_output_left_out"] = "Logs off. Switch Logs on to see messages from the cluster"
		return
	}
	out := Untrusted(strings.Join(lines, "\n"))
	if out.Text != "" {
		body["cluster_output"] = out.Text
	}
	if out.LinesLeftOut > 0 {
		body["lines_left_out"] = out.LinesLeftOut
	}
}

func (s *server) show(g *assist.Grant, a *assist.Action, v *view, args arguments, raw []byte) *sdk.CallToolResult {
	var decoded any = string(raw)
	if !v.plainText {
		if err := decode(raw, &decoded); err != nil {
			return failed(codeFailed, "The answer is unreadable", nextRetry)
		}
	}
	wrap := v.wrap
	if v.plainText {
		wrap = strings.TrimSuffix(v.spec, "!")
	}
	if wrap != "" {
		decoded = map[string]any{wrap: decoded}
	}
	whole, ok := decoded.(map[string]any)
	if !ok {
		return failed(codeFailed, "The answer is unreadable", nextRetry)
	}
	if v.pick != "" {
		list := asType[[]any](whole[v.wrap])
		list = slices.DeleteFunc(list, func(e any) bool {
			element, ok := e.(map[string]any)
			return !ok || element["name"] != args[v.pick]
		})
		if len(list) == 0 {
			return failed(codeNotFound, "No such "+v.pick, "Call again without it to list them")
		}
		whole[v.wrap] = list
	}
	var texts collected
	if v.prepare != nil {
		v.prepare(whole)
	}
	out := texts.object(parseSpec(v.spec), whole, "")
	placeOwnText(out, out, g)
	if a.Name == toolAppliance {
		out["switched_off"], out["switch_on_page"] = offActions(g), s.page()
	}
	addOutput(out, g, texts)
	if v.paged != "" {
		if stopped := onePart(out, v.paged, args.text(argPart)); stopped != nil {
			return stopped
		}
	}
	return fitted(out, v)
}

// argPart asks for one part of a long text, counted from 1.
const argPart = "part"

// partSize leaves an answer room beside its part.
const partSize = maxAnswer - 1000

// onePart keeps the asked part of a text that does not fit, and says how many there are.
func onePart(out map[string]any, name, asked string) *sdk.CallToolResult {
	parts := partsOf(asType[string](out[name]), partSize)
	n := 1
	if asked != "" {
		var err error
		if n, err = strconv.Atoi(asked); err != nil || n < 1 || n > len(parts) {
			return failed(codeBadInput, fmt.Sprintf("part is 1 to %d", len(parts)), nextInput)
		}
	}
	if len(parts) > 1 {
		out[name], out[argPart], out["parts"] = parts[n-1], n, len(parts)
	}
	return nil
}

// partsOf splits a text between lines, so that each part is at most limit bytes as JSON and the
// parts joined are the text. A line longer than that is split too.
func partsOf(s string, limit int) []string {
	// A byte takes at most 6 as JSON.
	const worst = 6
	var parts []string
	var part strings.Builder
	size := 0
	add := func(piece string) {
		raw, err := json.Marshal(piece)
		n := len(raw) - len(`""`)
		if err != nil {
			n = len(piece) * worst
		}
		if size+n > limit && size > 0 {
			parts, size = append(parts, part.String()), 0
			part.Reset()
		}
		part.WriteString(piece)
		size += n
	}
	for line := range strings.SplitAfterSeq(s, "\n") {
		for len(line) > limit/worst {
			end := limit / worst
			for end > 0 && !utf8.RuneStart(line[end]) {
				end--
			}
			add(line[:end])
			line = line[end:]
		}
		add(line)
	}
	return append(parts, part.String())
}

func offActions(g *assist.Grant) []string {
	off := []string{}
	for i := range assist.Actions {
		if switchedOff(g, &assist.Actions[i]) {
			off = append(off, assist.Actions[i].Name)
		}
	}
	return off
}

// specDocuments are a spec's YAML documents, without the comments that open it.
func specDocuments(spec string) (string, []string) {
	var head strings.Builder
	for strings.HasPrefix(spec, "#") {
		line, rest, _ := strings.Cut(spec, "\n")
		head.WriteString(line)
		head.WriteString("\n")
		spec = rest
	}
	return head.String(), strings.Split(spec, "\n---\n")
}

// shownSpec hides the secrets in a spec. A document without one stays as it was written, so that it
// can be sent back.
func shownSpec(answer map[string]any) {
	head, documents := specDocuments(asType[string](answer[argSpec]))
	for i, document := range documents {
		var object map[string]any
		if err := yaml.Unmarshal([]byte(document), &object); err != nil {
			documents[i] = redact.Text(document)
			continue
		}
		hiddenIn := masked("", object, func(s string) string { return s })
		if reflect.DeepEqual(hiddenIn, any(object)) {
			continue
		}
		raw, err := yaml.Marshal(hiddenIn)
		if err != nil {
			raw = []byte(redact.Text(document))
		}
		documents[i] = string(raw)
	}
	answer[argSpec] = head + strings.Join(documents, "\n---\n")
}

// field is one allow-listed field of a view's spec, answered under as.
type field struct {
	name, as                  string
	fields                    []field
	list, text, asItIs, whole bool
}

var brackets = strings.NewReplacer("{", "{ ", "[", "[ ", "}", " }", "]", " ]")

func parseSpec(spec string) []field {
	fields, _ := parseFields(strings.Fields(brackets.Replace(spec)))
	return fields
}

// parseFields reads up to the closing bracket and returns what follows it.
func parseFields(tokens []string) ([]field, []string) {
	var fields []field
	for len(tokens) > 0 {
		token := tokens[0]
		tokens = tokens[1:]
		if token == "}" || token == "]" {
			break
		}
		var f field
		open := strings.HasSuffix(token, "{") || strings.HasSuffix(token, "[")
		f.list = strings.HasSuffix(token, "[")
		f.text = strings.HasPrefix(token, "~")
		f.asItIs = strings.HasSuffix(token, "!")
		f.whole = strings.HasSuffix(token, "*")
		var renamed bool
		f.name, f.as, renamed = strings.Cut(strings.Trim(token, "~!*{["), "=")
		if !renamed {
			f.as = f.name
		}
		if open {
			f.fields, tokens = parseFields(tokens)
		}
		fields = append(fields, f)
	}
	return fields, tokens
}

// collected is the text a workload can write, taken out of an answer.
type collected []string

func (c *collected) object(fields []field, in map[string]any, at string) map[string]any {
	out := map[string]any{}
	for i := range fields {
		f := &fields[i]
		value := in[f.name]
		switch {
		case value == nil:
		case f.text:
			c.tell(at+f.name, value)
		default:
			if kept, ok := c.value(f, value, at+f.name); ok {
				out[f.as] = kept
			}
		}
	}
	return out
}

// value is what of a value the field allows. A field without its own fields takes no object.
func (c *collected) value(f *field, value any, at string) (any, bool) {
	if f.asItIs {
		return value, true
	}
	if f.whole {
		return shown(f.name, value), true
	}
	if s, ok := value.(string); ok && (strings.Contains(s, "://") || certificateBlocks.MatchString(s)) {
		return shown(f.name, s), f.fields == nil
	}
	switch v := value.(type) {
	case map[string]any:
		if f.fields == nil {
			return nil, false
		}
		return c.object(f.fields, v, at+"."), true
	case []any:
		return c.list(f, v, at), true
	}
	return value, f.fields == nil
}

// notShown stands where a secret is saved.
const notShown = "set, not shown"

func maskedObject(parent string, v map[string]any, told func(string) string) map[string]any {
	out := map[string]any{}
	for k, val := range v {
		switch name, named := v["name"].(string); {
		// The appliance hides a saved password and says only that there is one.
		case k == "passwordSet":
			if set, ok := val.(bool); ok && set {
				out["password"] = notShown
			}
		// A node's argument carries its name beside its value.
		case named && k == "value":
			out[k] = masked(name, val, told)
		// The audit webhook's secret is its Secret's name.
		case parent == "auditWebhook" && k == "secret":
			out[k] = val
		default:
			out[k] = masked(k, val, told)
		}
	}
	return out
}

// shown is all of a setting, each secret in it named and not shown, each certificate by its holder.
func shown(key string, value any) any { return masked(key, value, certificates) }

// masked is a value with each secret in it named and not shown, its other texts as told has them.
func masked(key string, value any, told func(string) string) any {
	switch v := value.(type) {
	case map[string]any:
		return maskedObject(key, v, told)
	case []any:
		list := make([]any, len(v))
		for i := range v {
			list[i] = masked(key, v[i], told)
		}
		return list
	case string:
		text := told(plain(v))
		// These hold Secrets' names.
		if key == "tlsSecret" || key == "existingSecret" || key == "kubehenge.dev/removed-credentials" {
			return redact.Text(text)
		}
		out := redact.Field(key, text)
		if out == redact.Mark {
			return notShown
		}
		return out
	}
	return value
}

func (c *collected) list(f *field, in []any, at string) []any {
	list := []any{}
	for i, element := range in {
		switch v := element.(type) {
		case map[string]any:
			switch {
			case f.fields == nil:
			case f.name == "attention":
				var own collected
				entry := own.object(f.fields, v, "")
				if len(own) > 0 {
					entry[ownText] = own
				}
				list = append(list, entry)
			default:
				list = append(list, c.object(f.fields, v, at+"["+elementName(v, i)+"]."))
			}
		case []any:
		default:
			if kept, ok := c.value(f, v, at); ok {
				list = append(list, kept)
			}
		}
	}
	return list
}

// ownText holds an entry's workload text until it is put into the entry.
const ownText = "own text"

// placeOwnText gives each entry its own cluster_output, or with Logs off says once that it is left out.
func placeOwnText(out map[string]any, value any, g *assist.Grant) {
	switch v := value.(type) {
	case []any:
		for _, element := range v {
			placeOwnText(out, element, g)
		}
	case map[string]any:
		if lines, ok := v[ownText].(collected); ok {
			delete(v, ownText)
			to := v
			if g.State("get_logs") == assist.Off {
				to = out
			}
			addOutput(to, g, lines)
		}
		for _, element := range v {
			placeOwnText(out, element, g)
		}
	}
}

func elementName(object map[string]any, i int) string {
	if name, ok := object["name"].(string); ok && name != "" {
		return name
	}
	return strconv.Itoa(i)
}

// tell writes a value's texts as lines.
func (c *collected) tell(at string, value any) {
	switch v := value.(type) {
	case string:
		if v != "" {
			*c = append(*c, at+": "+v)
		}
	case []any:
		c.tellList(at, v)
	case map[string]any:
		for _, key := range slices.Sorted(maps.Keys(v)) {
			c.tell(at+"."+key, v[key])
		}
	}
}

// tellList puts a list of lines under its name as it is, so that a private key in it is still found.
func (c *collected) tellList(at string, list []any) {
	if len(list) == 0 {
		return
	}
	if _, lines := list[0].(string); !lines {
		for i, element := range list {
			c.tell(at+"["+strconv.Itoa(i)+"]", element)
		}
		return
	}
	*c = append(*c, at+":")
	for _, element := range list {
		if line, ok := element.(string); ok {
			*c = append(*c, line)
		}
	}
}

const (
	// maxAnswer keeps an answer under 10,000 tokens.
	maxAnswer = 30_000
	half      = 2
)

// fitted halves the largest list, then the workload's text, until the answer fits.
func fitted(out map[string]any, v *view) *sdk.CallToolResult {
	leftOut := map[string]int{}
	for {
		raw, err := json.Marshal(out)
		if err != nil {
			return failed(codeFailed, "The answer is unreadable", nextRetry)
		}
		if len(raw) <= maxAnswer {
			return answered(raw)
		}
		if l := largestList(out); l.size > 0 {
			keep := len(l.list) / half
			if v.oldestFirst {
				l.set(l.list[len(l.list)-keep:])
			} else {
				l.set(l.list[:keep])
			}
			leftOut[l.path] += len(l.list) - keep
			out["left_out"] = leftOut
			continue
		}
		if !halveOutput(out) && !cutLongest(out, len(raw)-maxAnswer) {
			return failed(codeFailed, "The answer is too large", "Ask for less")
		}
	}
}

// cutNote ends a text that does not fit.
const cutNote = " [cut: "

// cutRoom is what a cut leaves for its note, and the shortest text worth keeping.
const cutRoom = 200

// cutLongest cuts the end off the longest text, by at least excess.
func cutLongest(out map[string]any, excess int) bool {
	var longest string
	var set func(string)
	var search func(value any, put func(string))
	search = func(value any, put func(string)) {
		switch v := value.(type) {
		case map[string]any:
			for _, key := range slices.Sorted(maps.Keys(v)) {
				search(v[key], func(s string) { v[key] = s })
			}
		case []any:
			for i := range v {
				search(v[i], func(s string) { v[i] = s })
			}
		case string:
			if len(v) > len(longest) {
				longest, set = v, put
			}
		}
	}
	search(out, nil)
	if len(longest) <= cutRoom+cutRoom {
		return false
	}
	keep := max(cutRoom, len(longest)-excess-cutRoom)
	set(strings.ToValidUTF8(longest[:keep], "") + cutNote + strconv.Itoa(len(longest)-keep) + " bytes left out]")
	return true
}

func halveOutput(out map[string]any) bool {
	text, ok := out["cluster_output"].(string)
	if !ok {
		return false
	}
	lines := strings.Split(text, "\n")
	// At least one line goes, so that this ends.
	cut := len(lines) - len(lines)/half
	before := asType[int](out["lines_left_out"])
	out["lines_left_out"] = before + cut
	if cut == len(lines) {
		delete(out, "cluster_output")
	} else {
		out["cluster_output"] = strings.Join(lines[cut:], "\n")
	}
	return true
}

type listAt struct {
	path string
	size int
	list []any
	set  func([]any)
}

// largestList is the list of more than one element that takes the most room.
func largestList(object map[string]any) listAt {
	var found listAt
	found.search(object, "", nil)
	return found
}

func (found *listAt) search(value any, path string, set func([]any)) {
	switch v := value.(type) {
	case map[string]any:
		for _, key := range slices.Sorted(maps.Keys(v)) {
			found.search(v[key], strings.TrimPrefix(path+"."+key, "."), func(list []any) { v[key] = list })
		}
	case []any:
		if len(v) > 1 {
			if raw, err := json.Marshal(v); err == nil && len(raw) > found.size {
				*found = listAt{path: path, size: len(raw), list: v, set: set}
			}
		}
		for i, element := range v {
			found.search(element, path, func(list []any) { v[i] = list })
		}
	}
}

func fieldSchema(f *field) map[string]any {
	switch {
	case f.list:
		return map[string]any{"type": typeArray, keyItems: objectSchema(f.fields)}
	case f.fields != nil:
		return objectSchema(f.fields)
	}
	return map[string]any{}
}

func objectSchema(fields []field) map[string]any {
	properties := map[string]any{}
	for i := range fields {
		if !fields[i].text {
			properties[fields[i].as] = fieldSchema(&fields[i])
		}
	}
	return map[string]any{"type": typeObject, keyProperties: properties}
}

// merged is a schema both values fit. Where their shapes differ, it says nothing.
func merged(a, b map[string]any) map[string]any {
	if a["type"] != b["type"] {
		return map[string]any{}
	}
	switch a["type"] {
	case typeArray:
		x := asType[map[string]any](a[keyItems])
		y := asType[map[string]any](b[keyItems])
		return map[string]any{"type": typeArray, keyItems: merged(x, y)}
	case typeObject:
		x := asType[map[string]any](a[keyProperties])
		y := asType[map[string]any](b[keyProperties])
		properties := maps.Clone(x)
		for name, schema := range y {
			other := asType[map[string]any](schema)
			if have, ok := properties[name].(map[string]any); ok {
				other = merged(have, other)
			}
			properties[name] = other
		}
		return map[string]any{"type": typeObject, keyProperties: properties}
	}
	return a
}

// outputExtras adds the fields every answer may carry.
func outputExtras(schema map[string]any) map[string]any {
	properties, ok := schema[keyProperties].(map[string]any)
	if ok {
		for _, name := range []string{"cluster_output", "cluster_output_left_out"} {
			properties[name] = map[string]any{"type": typeString}
		}
		properties["lines_left_out"] = map[string]any{"type": typeInteger}
		properties["left_out"] = map[string]any{"type": typeObject}
	}
	return schema
}

func readOutput(a *assist.Action, views []view) map[string]any {
	out := objectSchema(parseSpec(views[0].spec))
	for i := range views[1:] {
		out = merged(out, objectSchema(parseSpec(views[i+1].spec)))
	}
	properties, ok := out[keyProperties].(map[string]any)
	if ok && slices.ContainsFunc(views, func(v view) bool { return v.paged != "" }) {
		properties[argPart], properties["parts"] = map[string]any{"type": typeInteger}, map[string]any{"type": typeInteger}
	}
	// The names inside a value are left out, which keeps the tool list within its size.
	for name, value := range properties {
		if kind := asType[map[string]any](value)["type"]; kind != nil {
			properties[name] = map[string]any{"type": kind}
		}
	}
	if ok && a.Name == toolAppliance {
		// Its views' fields are too many to list, and a bare name says nothing.
		maps.DeleteFunc(properties, func(_ string, v any) bool { return len(asType[map[string]any](v)) == 0 })
		properties["switched_off"] = map[string]any{"type": typeArray, keyItems: map[string]any{"type": typeString}}
		properties["switch_on_page"] = map[string]any{"type": typeString}
	}
	return outputExtras(out)
}

// getWait is how long get_request waits for a change of state.
const getWait = 45 * time.Second

func requestSchema() map[string]any {
	return outputExtras(objectSchema(parseSpec("id action state outcome note link")))
}

// whenDone says what a done request leaves to watch: its change may be only asked for.
func whenDone(action string) string {
	var watch string
	switch action {
	case "back_up_cluster", "restore_backup", assist.ActionDeleteBackup:
		watch = "list_backups view backups"
	case assist.ActionSnapshot, assist.ActionRestoreEtcd:
		watch = "list_backups view etcd"
	case "snapshot_management_cluster":
		watch = "get_appliance view backups (error, failed, taking), and list_backups view management for the snapshots"
	case "build_template":
		watch = "get_history view runs and list_templates view builds"
	case "upgrade_appliance":
		watch = "get_appliance view upgrades"
	case assist.ActionCreate, assist.ActionUpgrade, assist.ActionContinue, assist.ActionAdd, assist.ActionRemove, "reboot_machine",
		assist.ActionReplace, assist.ActionDelete, "recover_control_plane", assist.ActionSettings, assist.ActionLossy,
		assist.ActionTrust:
		watch = "get_history view runs"
	case assist.ActionDefrag:
		watch = "get_history view events"
	case assist.ActionAbandon, assist.ActionRollOut, "forget_machine":
		watch = toolGetCluster
	case "change_certificate":
		watch = "get_appliance view certificate"
	// Not get_history, which needs the management cluster these change.
	case toolManagement, "remove_management_cluster", "recover_management_cluster":
		watch = "get_appliance view setup, or view backups for its etcd backups"
	default:
		return "The change is made. Nothing is left to wait for"
	}
	return "Requested, not finished. Nothing is left to wait for on this request. Watch the run with " + watch
}

// requestsSchema is one request, or without an id the open ones.
func requestsSchema() map[string]any {
	out := requestSchema()
	if properties, ok := out[keyProperties].(map[string]any); ok {
		properties[keyRequests] = map[string]any{"type": typeArray, keyItems: objectSchema(parseSpec("id action state note link"))}
	}
	return out
}

func reportSchema() map[string]any {
	return objectSchema(parseSpec("url security_url text hint"))
}

func (s *server) getRequest(ctx context.Context, g *assist.Grant, args arguments) *sdk.CallToolResult {
	id := args.text("id")
	if id == "" {
		return s.openRequests(ctx, g)
	}
	r, err := s.Requests.Get(ctx, g, id, getWait)
	return requestResult(g, &r, err)
}

func (s *server) openRequests(ctx context.Context, g *assist.Grant) *sdk.CallToolResult {
	open, err := s.Requests.Open(ctx, g)
	if err != nil {
		return failed(codeUnavailable, "The appliance cannot answer", nextRetry)
	}
	list := make([]any, len(open))
	for i := range open {
		list[i] = requestFields(g, &open[i])
	}
	return fitted(map[string]any{keyRequests: list}, &view{})
}

func (s *server) withdrawRequest(ctx context.Context, g *assist.Grant, args arguments) *sdk.CallToolResult {
	r, err := s.Requests.Withdraw(ctx, g, args.text("id"))
	return requestResult(g, &r, err)
}

func requestResult(g *assist.Grant, r *Request, err error) *sdk.CallToolResult {
	switch {
	case errors.Is(err, ErrNoRequest):
		return failed(codeNotFound, "No such request", "Check the id")
	case err != nil:
		return failed(codeUnavailable, "The appliance cannot answer", nextRetry)
	}
	return fitted(requestFields(g, r), &view{})
}

func requestFields(g *assist.Grant, r *Request) map[string]any {
	out := map[string]any{"id": r.ID, "action": r.Action, keyState: r.State}
	for name, value := range map[string]string{"outcome": r.Outcome, "note": r.Note, "link": r.Link} {
		if value != "" {
			out[name] = redact.Text(plain(value))
		}
	}
	if r.Detail != "" {
		addOutput(out, g, []string{r.Detail})
	}
	if r.State == string(assist.Done) {
		out["next"] = whenDone(r.Action)
	}
	return out
}
