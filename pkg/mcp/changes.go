package mcp

import (
	"context"
	"encoding/json"
	"errors"
	"maps"
	"net/http"
	"reflect"
	"slices"
	"strconv"
	"strings"

	sdk "github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/kubehenge/kubehenge/pkg/appliance"
	"github.com/kubehenge/kubehenge/pkg/assist"
	"github.com/kubehenge/kubehenge/pkg/provisioner"
	"github.com/kubehenge/kubehenge/pkg/redact"
)

type change struct {
	path     []string
	body     map[string]any
	optional []string
	need     []string
	unless   string
	inBody   []string
	steps    []string
	undo     string
	either   []string
}

type schema = map[string]any

func typed(kind string) schema { return schema{"type": kind} }

func text() schema { return typed(typeString) }

func boolean() schema { return typed(typeBoolean) }

func oneOf(values ...any) schema { return schema{"type": typeString, keyEnum: values} }

func count(most int) schema { return schema{"type": typeInteger, keyMinimum: 0, "maximum": most} }

func described(s schema, description string) schema {
	s["description"] = description
	return s
}

func list(items schema) schema { return schema{"type": typeArray, keyItems: items} }

func byName(values schema) schema { return schema{"type": typeObject, keyAdditional: values} }

func object(properties schema, required ...string) schema {
	s := schema{"type": typeObject, keyProperties: properties, keyAdditional: false}
	if len(required) > 0 {
		s["required"] = required
	}
	return s
}

func nullable(s schema) schema {
	s["type"] = []string{typeObject, typeNull}
	return s
}

func controlPlanes() schema { return schema{"type": typeInteger, keyEnum: []any{1, 3, 5, 7}} }

func workerCount() schema { return count(int(provisioner.MaxWorkers)) }

func timeouts() schema {
	seconds := func() schema { return schema{"type": typeInteger, keyMinimum: 0} }
	return object(schema{
		"nodeDrainTimeoutSeconds": seconds(), "nodeVolumeDetachTimeoutSeconds": seconds(),
		"nodeDeletionTimeoutSeconds": seconds(),
	})
}

func bounds() schema {
	return object(schema{"min": workerCount(), "max": workerCount()}, "min", "max")
}

func machineSize() schema {
	number := func() schema { return typed(typeInteger) }
	return object(schema{"cores": number(), "memoryMiB": number(), "diskGiB": number()})
}

func nodeMarks() schema {
	return object(schema{
		"labels": list(object(schema{"key": text(), "value": text()}, "key")),
		"taints": list(object(schema{
			"key": text(), "value": text(), "effect": oneOf("NoSchedule", "PreferNoSchedule", "NoExecute"),
		}, "key", "effect")),
	})
}

func pool() schema {
	return object(schema{
		"add": boolean(), "replicas": workerCount(), "machine": nullable(machineSize()),
		"timeouts": timeouts(), "nodes": nullable(nodeMarks()),
	})
}

func variables() schema {
	return described(typed(typeObject), "The class's variables, as get_setting_options view class gives them")
}

func settings(poolSchema schema) change {
	return change{
		path: clusterArguments(),
		body: schema{
			"pools": byName(poolSchema), argVariables: variables(), "autoscaling": byName(nullable(bounds())),
			"controlPlaneTimeouts": timeouts(),
		},
	}
}

func sizes() schema {
	return schema{
		argControlPlanes: controlPlanes(), argWorkerPools: byName(workerCount()), "autoscaling": byName(bounds()),
		argPool: text(), argCount: workerCount(),
	}
}

func clusterArguments() []string { return []string{argNamespace, argCluster} }

func machineArguments() []string { return []string{argNamespace, argCluster, argMachine} }

func onCluster() change { return change{path: clusterArguments()} }

func changes() map[string]change {
	all := clusterChanges()
	maps.Copy(all, machineChanges())
	maps.Copy(all, backupChanges())
	maps.Copy(all, applianceChanges())
	return all
}

func clusterChanges() map[string]change {
	lossy := settings(nullable(pool()))
	lossy.optional, lossy.need, lossy.unless = clusterArguments(), clusterArguments(), argUndo
	lossy.undo = "Switch the management cluster's backups off, naming no cluster"
	remove := change{path: machineArguments(), optional: []string{argMachine}, body: sizes()}
	return map[string]change{
		assist.ActionPause:  {path: clusterArguments(), undo: "Resume"},
		assist.ActionAdd:    {path: clusterArguments(), body: sizes()},
		assist.ActionRemove: remove,
		assist.ActionCreate: {
			body: schema{
				"namespace": text(), "name": text(), argClass: text(), argVersion: text(),
				argControlPlanes: controlPlanes(), argWorkers: workerCount(), "workerAutoscaling": bounds(),
				argVariables: variables(), "controlPlaneTimeouts": timeouts(), "workerTimeouts": timeouts(),
				"pods": list(text()), "services": list(text()),
				argSpec: described(text(), "An exported cluster spec, the whole YAML, in place of every other setting. "+
					"Its metadata.name names the cluster. A person enters the offline key where one is needed"),
				"withoutSecrets": described(boolean(), "With spec: leave out the Secrets that cannot be restored, once the person agrees"),
			},
			need: []string{"name", argClass, argVersion, argControlPlanes}, unless: argSpec,
		},
		assist.ActionUpgrade: {path: []string{argNamespace, argCluster, argVersion}, optional: []string{argVersion}},
		assist.ActionContinue: {
			path: clusterArguments(), steps: []string{"talos-upgrade", "addon-changes", "accept"},
			body: schema{argVersion: described(text(), "With accept: the version whose findings are accepted")},
		},
		assist.ActionSettings: settings(pool()),
		assist.ActionLossy:    lossy,
		assist.ActionTrust:    settings(pool()),
		assist.ActionDelete:   {path: clusterArguments(), body: schema{"deleteEtcdSnapshots": boolean()}},
		assist.ActionAbandon:  onCluster(),
		"rotate_deploy_key":   onCluster(),
		toolChangeAccess:      access(),
	}
}

func access() change {
	name := schema{"type": typeString, "description": "A tool or a category, such as delete_cluster or Data loss"}
	return change{
		path: clusterArguments(), optional: clusterArguments(), either: []string{argRight, argReadOnly, argAPIToken},
		body: schema{
			argRight: object(schema{
				"name": name, keyState: oneOf(string(assist.Off), string(assist.On), string(assist.Approval), string(assist.Allowed)),
				"loss": oneOf(string(assist.LossNow), string(assist.LossWait), string(assist.LossAsk)),
			}, "name"),
			argReadOnly: described(boolean(), "With cluster: whether assistants only read it"),
			argAPIToken: object(schema{"create": text(), "delete": text(), "privsep": described(boolean(),
				"With create: true makes a token without your person's rights. Otherwise it has all of them. When they said nothing about rights, ask them")}),
		},
	}
}

func machineChanges() map[string]change {
	return map[string]change{
		"cordon_machine": {path: machineArguments(), optional: []string{argMachine}, undo: "Uncordon"},
		assist.ActionSilence: {
			path: machineArguments(), optional: []string{argMachine}, undo: "Lift the silence",
			body: schema{
				"until":   schema{"type": typeString, "format": "date-time"},
				argChange: described(boolean(), "Silence until the running change ends, in place of until"),
			},
		},
		"reboot_machine":        {path: machineArguments(), optional: []string{argMachine}},
		assist.ActionReplace:    {path: machineArguments(), optional: []string{argMachine}, undo: "Keep the machine"},
		"recover_control_plane": {path: machineArguments(), optional: []string{argMachine}},
		"forget_machine":        {path: machineArguments(), optional: []string{argMachine}},
	}
}

func backupChanges() map[string]change {
	return map[string]change{
		"back_up_cluster":     onCluster(),
		assist.ActionSnapshot: onCluster(),
		assist.ActionDefrag:   onCluster(),
		assist.ActionDeleteBackup: {
			path: []string{argNamespace, argCluster, argBackup}, optional: []string{argBackup},
			need: []string{argBackup}, unless: argStep, steps: []string{"removed-snapshots"},
		},
		"restore_backup": {
			path: clusterArguments(),
			body: schema{
				argBackup: text(), "namespaces": list(text()), "excludedNamespaces": list(text()),
				"resources": list(text()), "excludedResources": list(text()), "volumeData": boolean(),
			},
			need: []string{argBackup},
		},
		assist.ActionRestoreEtcd: {path: []string{argNamespace, argCluster, argSnapshot}, optional: []string{argSnapshot}},
	}
}

func applianceChanges() map[string]change {
	return map[string]change{
		"test_notifications":          {},
		"snapshot_management_cluster": {},
		"set_release_pin": {
			path: []string{argVersion}, optional: []string{argVersion}, inBody: []string{argVersion}, undo: "Remove the pin",
			body: schema{argFile: described(text(), "Digest, read from the release when left out"), argScript: text()},
		},
		"change_plugin": {
			path: []string{argPlugin}, optional: []string{argPlugin}, steps: []string{"hold", "unhold", "update", "retry", "rollback", "updates", "install", "remove", "add_index", "remove_index"}, need: []string{argStep},
			inBody: []string{argVersion},
			body: schema{
				argVersion:  described(text(), "With hold: the version to keep, the one it runs when left out"),
				"updates":   described(oneOf("ask", "all", "never"), "With updates: how an outside plugin takes patch versions. ask waits when rights or the publisher's key change"),
				"index":     described(text(), "With install: the added index that lists the plugin"),
				"file":      described(text(), "With install instead of index: the signed plugin file's text"),
				"signature": described(text(), "With file: the text of its .sig file"),
				"publicKey": described(text(), "With file or add_index: the Ed25519 public key in base64"),
				"url":       described(text(), "With add_index: the index's https address. plugin is then the index's name"),
			},
		},
		"upgrade_appliance": {path: []string{argVersion}, optional: []string{argVersion}},
		toolManagement: {
			body: schema{
				argSettings:      described(typed(typeObject), `Only the settings to change, such as {"timeServers":["ntp.example.com"]}. With backups: target, everyHours, keep, useTargetKey of the etcd backups. useTargetKey false: a person enters a key`),
				argSettingsStamp: described(text(), "With settings: the settingsStamp of the get_appliance view setup you read them from"),
				"required":       described(boolean(), "With state_passphrase: whether changes ask for it"),
				"bundle":         described(text(), "With import: the export file, in base64"),
			},
			need: []string{argSettings}, unless: argStep,
			steps: []string{"take_over", "cancel", "state_passphrase", "spec_key", "import", stepBackups},
		},
		"recover_management_cluster": {
			path: []string{argSnapshot}, optional: []string{argSnapshot}, need: []string{argStep},
			body:  schema{"nodes": list(text())},
			steps: []string{"restore", "recreate", "recover"},
		},
		"remove_management_cluster": {body: schema{"removeBackups": boolean()}},
		"change_certificate": {
			steps: []string{"self_signed", "appliance_ca", "installer", "address", "acme", "order", "upload"},
			need:  []string{argStep},
			body: schema{
				"name":         described(text(), "With address: the DNS name or IP address"),
				keyCertificate: described(text(), "With upload: the PEM chain. A person enters the key"),
				"encrypted":    described(boolean(), "With upload: whether the key has a passphrase"),
				"directory":    described(text(), "With acme: letsencrypt, letsencrypt-staging or an https address"),
				"email":        text(), "directoryCA": text(), "proof": oneOf("tls-alpn-01", "http-01", "dns-01"),
				"profile": text(), "dnsProvider": text(), "resolvers": list(text()),
				"dnsCredentials":         described(byName(text()), "Variable names with empty values. A person enters them"),
				"externalAccountBinding": object(schema{"keyID": text()}, "keyID"),
			},
		},
		assist.ActionCredential: {
			path: []string{argNamespace, argCluster, argPurpose, argTarget}, optional: []string{argNamespace, argCluster, argPurpose, argTarget}, undo: "Remove it",
			body: schema{"keys": described(list(text()), "The keys to set. A person enters their values")},
		},
		"set_appliance_upgrades": {
			undo:  "Switch the management cluster's automatic upgrades off",
			steps: []string{viewManagement, "management_token"},
			body:  schema{"policy": oneOf("off", "keep-machines", "patch"), "hour": count(lastHour), argTimeZone: text()},
			need:  []string{"policy", "hour", argTimeZone}, unless: argUndo,
		},
		"build_template": {
			steps: []string{"refresh"},
			body: schema{
				argDistribution: oneOf("rke2", "k3s", "kubeadm", "talos"), "kubernetesVersion": text(),
				"talosVersion": text(), "nodeOS": text(), argNode: text(), "storage": text(), "importStorage": text(),
				"isoStorage": text(), "cpuType": text(), "ssd": boolean(), "discard": boolean(), "ioThread": boolean(), "numa": boolean(),
			},
			need: []string{argDistribution, argNode, "storage", "importStorage"}, unless: argStep,
		},
		assist.ActionRollOut:   {path: []string{argVMID}, optional: []string{argVMID}},
		"delete_template":      {path: []string{argVMID}, optional: []string{argVMID}},
		"add_appliance_backup": {},
	}
}

const (
	keyCertificate   = "certificate"
	argReason        = "reason"
	argNamespace     = "namespace"
	argCluster       = "cluster"
	argMachine       = "machine"
	argBackup        = "backup"
	argSnapshot      = "snapshot"
	argVersion       = "version"
	argVariables     = "variables"
	argSince         = "since"
	argSearch        = "search"
	argVMID          = "vmid"
	argUndo          = "undo"
	argStep          = "step"
	keyEnum          = "enum"
	keyMinimum       = "minimum"
	keyItems         = "items"
	keyAdditional    = "additionalProperties"
	keyProperties    = "properties"
	argControlPlanes = "controlPlaneReplicas"
	argClass         = "class"
	argWorkers       = "workerReplicas"
	argChange        = "change"
	argTimeZone      = "timeZone"
	argDistribution  = "distribution"
	argPurpose       = "purpose"
	argTarget        = "target"
	argPlugin        = "plugin"
	argNode          = "node"
	keyClasses       = "classes"
	lastHour         = 23
	keyClusters      = "clusters"
	keyDays          = "days"
	toolAppliance    = "get_appliance"
	toolHistory      = "get_history"
	toolBackups      = "list_backups"
	keyStorages      = "storages"
	keyDNS           = "dns"
	keyCode          = "code"
	keyState         = "state"
	keyLink          = "link"
	routeNodes       = "/api/proxmox/nodes"
	keyRequests      = "requests"
	argAnswers       = "answers"
	argWorkerPools   = "workerPools"
	argPool          = "pool"
	argCount         = "count"
	argRight         = "right"
	argReadOnly      = "read_only"
	argAPIToken      = "api_token"
	argFile          = "file"
	argScript        = "script"
	argSettings      = "settings"
	argSettingsStamp = "settingsStamp"
	argSpec          = "spec"

	toolChangeAccess = "change_access"
	toolManagement   = "change_management_cluster"
	toolReleasePin   = "set_release_pin"
	stepBackups      = "backups"

	maxReason = 500
)

func (c *change) input() schema {
	properties := schema{
		argReason: schema{
			"type": typeString, "maxLength": maxReason,
			"description": "Shown to the person who decides",
		},
		argAnswers: byName(text()),
	}
	required := []string{}
	for _, name := range c.path {
		properties[name] = text()
		if name == argVMID {
			properties[name] = schema{"type": typeInteger, keyMinimum: 1}
		}
		if !slices.Contains(c.optional, name) {
			required = append(required, name)
		}
	}
	maps.Copy(properties, c.body)
	if c.undo != "" {
		properties[argUndo] = described(boolean(), c.undo)
	}
	if len(c.steps) > 0 {
		steps := make([]any, len(c.steps))
		for i, s := range c.steps {
			steps[i] = s
		}
		properties[argStep] = oneOf(steps...)
	}
	return object(properties, required...)
}

func (c *change) missing(args arguments) string {
	lacks := func(name string) bool { _, given := args[name]; return !given }
	if len(c.either) > 0 && !slices.ContainsFunc(c.either, func(name string) bool { return !lacks(name) }) {
		return c.either[0]
	}
	on, isBool := args[c.unless].(bool)
	if c.unless != "" && !lacks(c.unless) && (!isBool || on) {
		return ""
	}
	if c.unless == argUndo && len(c.steps) > 0 && !lacks(argStep) {
		return ""
	}
	for _, name := range slices.Concat(c.need, c.path) {
		if name != argNamespace && name != argCluster && (name != argMachine || c.body == nil) && lacks(name) {
			return name
		}
	}
	return ""
}

func (c *change) call(action string, args arguments) (*assist.Args, error) {
	a := &assist.Args{
		Cluster: args.text(argCluster), Machine: args.text(argMachine),
		Snapshot: args.text(argSnapshot), Version: args.text(argVersion), Step: args.text(argStep),
		Undo: asType[bool](args[argUndo]), Purpose: args.text(argPurpose),
		Target: args.text(argTarget), Plugin: args.text(argPlugin),
	}
	for name, value := range asType[map[string]any](args[argAnswers]) {
		if a.Answers == nil {
			a.Answers = map[string]string{}
		}
		a.Answers[name] = asType[string](value)
	}
	if slices.Contains(c.path, argNamespace) {
		a.Namespace = args.text(argNamespace)
	}
	if slices.Contains(c.path, argBackup) {
		a.Backup = args.text(argBackup)
	}
	if vmid := args.text(argVMID); vmid != "" {
		n, err := strconv.Atoi(vmid)
		if err != nil {
			return nil, errors.New("vmid is not a number")
		}
		a.VMID = n
	}
	raw, err := c.settings(action, args, a)
	if err != nil {
		return nil, err
	}
	a.Body = raw
	return a, replayable(action, a)
}

func (c *change) settings(action string, args arguments, a *assist.Args) ([]byte, error) {
	body := schema{}
	for name := range c.body {
		if value, given := args[name]; given && (name != argVersion || action == assist.ActionCreate) && (name != argSettingsStamp || a.Step == "") {
			body[name] = value
		}
	}
	if version := a.Answers[argVersion]; action == assist.ActionCreate && body[argVersion] == nil && version != "" {
		body[argVersion] = version
	}
	for _, name := range c.inBody {
		if value, given := args[name]; given && !a.Undo {
			body[name] = value
		}
	}
	if len(body) == 0 {
		return nil, nil
	}
	raw, err := json.Marshal(body)
	if err != nil {
		return nil, errors.New("the settings cannot be written")
	}
	return raw, nil
}

func replayable(action string, a *assist.Args) error {
	replay, err := assist.ReplayOf(action, a)
	if err != nil {
		return nil //nolint:nilerr // only an argument nothing reads is caught here
	}
	for name, drop := range map[string]func(*assist.Args){
		argNamespace: func(b *assist.Args) { b.Namespace = "" },
		argCluster:   func(b *assist.Args) { b.Cluster = "" },
		argBackup:    func(b *assist.Args) { b.Backup = "" },
	} {
		b := *a
		drop(&b)
		if reflect.DeepEqual(*a, b) {
			continue
		}
		if without, err := assist.ReplayOf(action, &b); err == nil && reflect.DeepEqual(without, replay) {
			return errors.New(name + " is not used here. Leave it out")
		}
	}
	return nil
}

func (s *server) ask(a *assist.Action, c *change) call {
	return func(ctx context.Context, g *assist.Grant, args arguments) *sdk.CallToolResult {
		reason := strings.TrimSpace(args.text(argReason))
		of, err := c.call(a.Name, args)
		if err != nil {
			return failed(codeBadInput, err.Error(), nextInput)
		}
		if stopped := s.complete(ctx, g, a.Name, of); stopped != nil {
			return stopped
		}
		r, err := s.Requests.Ask(ctx, g, a.Name, of, reason)
		if q, ok := errors.AsType[*assist.Question](err); ok {
			return question(q)
		}
		if err != nil {
			if name := c.missing(args); name != "" && errors.Is(err, assist.ErrNoReplay) {
				return question(&assist.Question{Argument: name, Question: "Which " + name + "?"})
			}
			return notAsked(err)
		}
		out := requestFields(g, &r)
		if _, done := out["next"]; !done {
			out["next"] = "Give the person the link, then wait with get_request"
		}
		return fitted(out, &view{})
	}
}

func (s *server) complete(ctx context.Context, g *assist.Grant, action string, a *assist.Args) *sdk.CallToolResult {
	body := schema{}
	if len(a.Body) > 0 && decode(a.Body, &body) != nil {
		return failed(codeBadInput, "the settings cannot be read", nextInput)
	}
	var stopped *sdk.CallToolResult
	switch action {
	case assist.ActionSettings, assist.ActionLossy, assist.ActionTrust:
		if len(a.Body) == 0 {
			return nil
		}
		stopped = s.unhide(ctx, g, a.Namespace, a.Cluster, body)
	case assist.ActionCreate:
		return stillHidden(body)
	case toolManagement:
		if a.Step == stepBackups {
			body, stopped = s.wholeBackups(ctx, g, asType[map[string]any](body[argSettings]))
			break
		}
		if _, ok := body[argSettings].(map[string]any); !ok {
			return nil
		}
		body, stopped = s.wholeSettings(ctx, g, asType[map[string]any](body[argSettings]), asType[string](body[argSettingsStamp]))
	case toolReleasePin:
		if a.Undo || a.Version == "" || body[argFile] != nil && body[argScript] != nil {
			return nil
		}
		stopped = s.pinDigests(ctx, g, a.Version, body)
	default:
		return nil
	}
	if stopped != nil {
		return stopped
	}
	raw, err := json.Marshal(body)
	if err != nil {
		return failed(codeFailed, "The settings cannot be written", nextInput)
	}
	a.Body = raw
	return nil
}

func (s *server) wholeSettings(ctx context.Context, g *assist.Grant, change map[string]any, read string) (schema, *sdk.CallToolResult) {
	var saved struct {
		Settings      map[string]any `json:"settings"`
		SettingsStamp string         `json:"settingsStamp"`
	}
	if stopped := s.fetch(ctx, g, http.MethodGet, "/api/setup", nil, &saved); stopped != nil {
		return nil, stopped
	}
	change = restoreObject(change, saved.Settings)
	if stopped := stillHidden(map[string]any{argSettings: change}); stopped != nil {
		return nil, stopped
	}
	if read != "" && read != saved.SettingsStamp {
		return nil, settingsMoved(change, saved.Settings)
	}
	body := schema{}
	maps.Copy(body, saved.Settings)
	maps.Copy(body, change)
	return body, nil
}

func settingsMoved(change, saved map[string]any) *sdk.CallToolResult {
	var differ []string
	for _, name := range slices.Sorted(maps.Keys(change)) {
		if !reflect.DeepEqual(change[name], saved[name]) {
			differ = append(differ, name)
		}
	}
	why := "the management settings changed since you read them"
	if len(differ) > 0 {
		why += ". What you sent differs from what is saved now in " + strings.Join(differ, ", ")
	}
	return failed(codeConflict, why, "Read get_appliance view setup again and ask again")
}

func (s *server) wholeBackups(ctx context.Context, g *assist.Grant, change map[string]any) (schema, *sdk.CallToolResult) {
	var now struct {
		Targets  []string       `json:"targets"`
		Settings map[string]any `json:"settings"`
	}
	if stopped := s.fetch(ctx, g, http.MethodGet, "/api/appliance/etcd-backups", nil, &now); stopped != nil {
		return nil, stopped
	}
	body := schema{"everyHours": appliance.DefaultEtcdBackupHours, "keep": appliance.DefaultEtcdBackupKeep}
	if len(now.Targets) == 1 {
		body["target"] = now.Targets[0]
	}
	maps.Copy(body, now.Settings)
	delete(body, "by")
	delete(body, "since")
	maps.Copy(body, change)
	return body, nil
}

func (s *server) pinDigests(ctx context.Context, g *assist.Grant, version string, body schema) *sdk.CallToolResult {
	var pin struct {
		File   string `json:"file"`
		Script string `json:"script"`
	}
	ask, err := json.Marshal(map[string]string{argVersion: version})
	if err != nil {
		return failed(codeFailed, "The version cannot be written", nextInput)
	}
	if stopped := s.fetch(ctx, g, http.MethodPost, "/api/release-pins/check", ask, &pin); stopped != nil {
		return stopped
	}
	body[argFile], body[argScript] = pin.File, pin.Script
	return nil
}

func (s *server) fetch(ctx context.Context, g *assist.Grant, method, path string, body []byte, into any) *sdk.CallToolResult {
	status, raw, err := s.Reader.Read(ctx, g, method, path, body)
	switch {
	case err != nil:
		return failed(codeUnavailable, "The appliance cannot answer", nextRetry)
	case status >= http.StatusMultipleChoices:
		return interfaceError(g, status, raw)
	case decode(raw, into) != nil:
		return failed(codeFailed, "The answer is unreadable", nextRetry)
	}
	return nil
}

func notAsked(err error) *sdk.CallToolResult {
	code, next := codeFailed, nextTell
	switch {
	case errors.Is(err, assist.ErrTooManyWaiting):
		code, next = codeConflict, "Wait, or take one back with withdraw_request"
	case errors.Is(err, assist.ErrRefusedBefore):
		code, next = codeForbidden, "Ask the person. Do not ask again"
	case errors.Is(err, assist.ErrLongReason), errors.Is(err, assist.ErrNoReplay):
		code, next = codeBadInput, nextInput
	}
	why := strings.TrimPrefix(err.Error(), assist.ErrNoReplay.Error()+": ")
	why = strings.Replace(why, "name is missing", "cluster is missing", 1)
	return failed(code, short(redact.Line(plain(why))), next)
}
