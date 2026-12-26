package mcp

import (
	"context"
	"encoding/json"
	"errors"
	"maps"
	"reflect"
	"slices"
	"strconv"
	"strings"

	sdk "github.com/modelcontextprotocol/go-sdk/mcp"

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
}

// The setup route takes the passphrase beside the settings, and no tool takes a secret.
var notOffered = []string{"change_management_cluster"}

type schema = map[string]any

func typed(kind string) schema { return schema{"type": kind} }

func text() schema { return typed(typeString) }

func boolean() schema { return typed(typeBoolean) }

func oneOf(values ...any) schema { return schema{"type": typeString, "enum": values} }

func count(most int) schema { return schema{"type": typeInteger, "minimum": 0, "maximum": most} }

func described(s schema, description string) schema {
	s["description"] = description
	return s
}

func list(items schema) schema { return schema{"type": typeArray, "items": items} }

func byName(values schema) schema { return schema{"type": typeObject, "additionalProperties": values} }

func object(properties schema, required ...string) schema {
	s := schema{"type": typeObject, "properties": properties, "additionalProperties": false}
	if len(required) > 0 {
		s["required"] = required
	}
	return s
}

func nullable(s schema) schema {
	s["type"] = []string{typeObject, typeNull}
	return s
}

func controlPlanes() schema { return schema{"type": typeInteger, "enum": []any{1, 3, 5, 7}} }

func workerCount() schema { return count(int(provisioner.MaxWorkers)) }

func timeouts() schema {
	seconds := func() schema { return schema{"type": typeInteger, "minimum": 0} }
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
	value := schema{"type": []string{typeString, typeInteger, typeBoolean, typeObject, typeArray, typeNull}}
	return described(byName(value), "The class's variables by name, as get_setting_options view class gives them")
}

func settings(poolSchema schema) change {
	return change{
		path: clusterArguments(),
		body: schema{
			"pools": byName(poolSchema), "variables": variables(), "autoscaling": byName(nullable(bounds())),
			"controlPlaneTimeouts": timeouts(),
		},
	}
}

func sizes() schema {
	return schema{
		"controlPlaneReplicas": controlPlanes(), "workerPools": byName(workerCount()), "autoscaling": byName(bounds()),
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
		"pause_or_resume_cluster": {path: clusterArguments(), undo: "Resume"},
		"add_nodes":               {path: clusterArguments(), body: sizes()},
		"remove_nodes":            remove,
		"create_cluster": {
			body: schema{
				"namespace": text(), "name": text(), "class": text(), "version": text(),
				"controlPlaneReplicas": controlPlanes(), "workerReplicas": workerCount(), "workerAutoscaling": bounds(),
				"variables": variables(), "controlPlaneTimeouts": timeouts(), "workerTimeouts": timeouts(),
				"pods": list(text()), "services": list(text()),
			},
			need: []string{"name", "class", "version", "controlPlaneReplicas"},
		},
		"upgrade_cluster":         {path: []string{argNamespace, argCluster, argVersion}},
		"continue_upgrade":        {path: clusterArguments(), steps: []string{"addon-changes"}},
		"change_settings":         settings(pool()),
		"change_lossy_settings":   lossy,
		"change_trusted_settings": settings(pool()),
		"delete_cluster":          {path: clusterArguments(), body: schema{"deleteEtcdSnapshots": boolean()}},
		"abandon_deletion":        onCluster(),
		"rotate_deploy_key":       onCluster(),
	}
}

func machineChanges() map[string]change {
	return map[string]change{
		"cordon_machine": {path: machineArguments(), undo: "Uncordon"},
		"silence_alerts": {
			path: machineArguments(), optional: []string{argMachine}, undo: "Lift the silence",
			body: schema{
				"until":  schema{"type": typeString, "format": "date-time"},
				"change": described(boolean(), "Silence until the running change ends, in place of until"),
			},
		},
		"reboot_machine":        {path: machineArguments()},
		"replace_machine":       {path: machineArguments(), undo: "Keep the machine"},
		"recover_control_plane": {path: machineArguments()},
		"forget_machine":        {path: machineArguments()},
	}
}

func backupChanges() map[string]change {
	return map[string]change{
		"back_up_cluster":    onCluster(),
		"take_etcd_snapshot": onCluster(),
		"defragment_etcd":    onCluster(),
		"delete_backup": {
			path: []string{argNamespace, argCluster, argBackup}, optional: []string{argBackup},
			need: []string{argBackup}, unless: argStep, steps: []string{"removed-snapshots"},
		},
		"restore_backup": {
			path: clusterArguments(),
			body: schema{
				"backup": text(), "namespaces": list(text()), "excludedNamespaces": list(text()),
				"resources": list(text()), "excludedResources": list(text()), "volumeData": boolean(),
			},
			need: []string{"backup"},
		},
		"restore_etcd": {path: []string{argNamespace, argCluster, argSnapshot}},
	}
}

func applianceChanges() map[string]change {
	return map[string]change{
		"test_notifications":          {},
		"snapshot_management_cluster": {},
		"set_release_pin": {
			path: []string{argVersion}, inBody: []string{argVersion}, undo: "Remove the pin",
			body: schema{"file": text(), "script": text()},
			need: []string{"file", "script"}, unless: argUndo,
		},
		"upgrade_appliance": {path: []string{argVersion}},
		"set_appliance_upgrades": {
			undo: "Switch the management cluster's automatic upgrades off",
			body: schema{"policy": oneOf("off", "patch", "minor"), "hour": count(23), "timeZone": text()},
			need: []string{"policy", "hour", "timeZone"}, unless: argUndo,
		},
		"build_template": {
			steps: []string{"refresh"},
			body: schema{
				"distribution": oneOf("rke2", "k3s", "kubeadm", "talos"), "kubernetesVersion": text(),
				"talosVersion": text(), "nodeOS": text(), "node": text(), "storage": text(), "importStorage": text(),
				"isoStorage": text(), "cpuType": text(), "ssd": boolean(), "discard": boolean(), "ioThread": boolean(), "numa": boolean(),
			},
			need: []string{"distribution", "node", "storage", "importStorage"}, unless: argStep,
		},
		"roll_out_template":    {path: []string{argVMID}},
		"delete_template":      {path: []string{argVMID}},
		"add_appliance_backup": {},
	}
}

const (
	argReason    = "reason"
	argNamespace = "namespace"
	argCluster   = "cluster"
	argMachine   = "machine"
	argBackup    = "backup"
	argSnapshot  = "snapshot"
	argVersion   = "version"
	argVMID      = "vmid"
	argUndo      = "undo"
	argStep      = "step"

	maxReason = 500
)

func (c *change) input() schema {
	properties := schema{
		argReason: schema{
			"type": typeString, "maxLength": maxReason,
			"description": "One short sentence shown to the person who decides",
		},
	}
	required := []string{argReason}
	for _, name := range c.path {
		properties[name] = text()
		if name == argVMID {
			properties[name] = schema{"type": typeInteger, "minimum": 1}
		}
		if !slices.Contains(c.optional, name) {
			required = append(required, name)
		}
	}
	for name, s := range c.body {
		properties[name] = s
	}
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
	if c.unless == "" {
		required = append(required, c.need...)
	}
	return object(properties, required...)
}

func (c *change) call(action string, args arguments) (*assist.Args, error) {
	if _, given := args[c.unless]; c.unless != "" && (!given || args[c.unless] == false) {
		for _, name := range c.need {
			if _, ok := args[name]; !ok {
				return nil, errors.New(name + " is required")
			}
		}
	}
	a := &assist.Args{
		Cluster: args.text(argCluster), Machine: args.text(argMachine),
		Snapshot: args.text(argSnapshot), Version: args.text(argVersion), Step: args.text(argStep),
		Undo: args[argUndo] == true,
	}
	// A new cluster's namespace is one of its settings, not the request's path.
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
	body := schema{}
	for name := range c.body {
		if value, given := args[name]; given {
			body[name] = value
		}
	}
	for _, name := range c.inBody {
		if value, given := args[name]; given && !a.Undo {
			body[name] = value
		}
	}
	if len(body) > 0 {
		raw, err := json.Marshal(body)
		if err != nil {
			return nil, errors.New("the settings cannot be written")
		}
		a.Body = raw
	}
	return a, replayable(action, a)
}

func replayable(action string, a *assist.Args) error {
	replay, err := assist.ReplayOf(action, a)
	if err != nil {
		why := strings.TrimPrefix(err.Error(), assist.ErrNoReplay.Error()+": ")
		return errors.New(strings.Replace(why, "name is missing", "cluster is missing", 1))
	}
	for name, clear := range map[string]func(*assist.Args){
		argNamespace: func(b *assist.Args) { b.Namespace = "" },
		argCluster:   func(b *assist.Args) { b.Cluster = "" },
		argBackup:    func(b *assist.Args) { b.Backup = "" },
	} {
		b := *a
		clear(&b)
		if reflect.DeepEqual(*a, b) {
			continue
		}
		if without, err := assist.ReplayOf(action, &b); err == nil && reflect.DeepEqual(without, replay) {
			return errors.New(name + " is not used here. Leave it out")
		}
	}
	return nil
}

func (s *server) ask(a *assist.Action, c change) call {
	return func(ctx context.Context, g *assist.Grant, args arguments) *sdk.CallToolResult {
		reason := strings.TrimSpace(args.text(argReason))
		if reason == "" {
			return failed(codeBadInput, "reason is required", nextInput)
		}
		of, err := c.call(a.Name, args)
		if err != nil {
			return failed(codeBadInput, err.Error(), nextInput)
		}
		r, err := s.Requests.Ask(ctx, g, a.Name, of, reason)
		if err != nil {
			return notAsked(err)
		}
		out := requestFields(g, &r)
		out["next"] = "Wait with get_request. Do not ask again"
		return fitted(out, &view{})
	}
}

func notAsked(err error) *sdk.CallToolResult {
	code, next := codeFailed, "Read the state before asking again"
	waiting, isWaiting := errors.AsType[*assist.OneWaitingError](err)
	losing, isLosing := errors.AsType[*assist.OneLosingError](err)
	switch {
	case isWaiting:
		code, next = codeConflict, "Wait with get_request for "+waiting.ID
	case isLosing:
		code, next = codeConflict, "Wait with get_request for "+losing.ID
	case errors.Is(err, assist.ErrTooManyWaiting):
		code, next = codeConflict, "Wait, or take one back with withdraw_request"
	case errors.Is(err, assist.ErrRefusedBefore):
		code, next = codeForbidden, "Ask the person. Do not ask again"
	case errors.Is(err, assist.ErrLongReason), errors.Is(err, assist.ErrNoReplay):
		code, next = codeBadInput, nextInput
	}
	return failed(code, short(redact.Line(plain(err.Error()))), next)
}
