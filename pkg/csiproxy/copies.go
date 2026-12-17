// Package csiproxy stands between a workload cluster's Proxmox VE CSI plugin and the Proxmox VE API.
package csiproxy

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"regexp"
	"strconv"
	"strings"

	corev1 "k8s.io/api/core/v1"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
)

const (
	Namespace     = "kubehenge-volume-copies"
	CopyLabel     = "kubehenge.dev/volume-copy"
	copyFinalizer = "kubehenge.dev/volume-copy"

	stateCopying = "copying"
	stateDone    = "done"

	keyStorage = "storage"
	keyVolume  = "volume"
	keySource  = "source"
	keyNode    = "node"
	keyHolder  = "holder"
	keySlot    = "slot"
	keyBefore  = "before"
	keyTask    = "task"
	keyState   = "state"
	keyCopy    = "copy"
)

type Copy struct {
	Name    string
	Storage string
	Volume  string
	Source  string
	Node    string
	Holder  int
	Slot    string
	Before  []string
	Task    string
	State   string
	Real    string
}

func (c *Copy) PluginID() string {
	return c.Storage + ":" + c.Volume
}

func recordName(storage, volume string) string {
	sum := sha256.Sum256([]byte(storage + ":" + volume))
	return "copy-" + hex.EncodeToString(sum[:])[:32]
}

func parseCopy(cm *corev1.ConfigMap) (Copy, error) {
	d := cm.Data
	c := Copy{
		Name: cm.Name, Storage: d[keyStorage], Volume: d[keyVolume], Source: d[keySource], Node: d[keyNode],
		Slot: d[keySlot], Task: d[keyTask], State: d[keyState], Real: d[keyCopy],
	}
	if d[keyBefore] != "" {
		c.Before = strings.Split(d[keyBefore], "\n")
	}
	holder, err := strconv.Atoi(d[keyHolder])
	if err != nil {
		return c, fmt.Errorf("record %s: holder %q: %w", cm.Name, d[keyHolder], err)
	}
	c.Holder = holder
	switch {
	case c.Storage == "" || c.Volume == "" || c.Node == "":
		return c, fmt.Errorf("record %s names no storage, volume or node", cm.Name)
	case c.State != stateCopying && c.State != stateDone:
		return c, fmt.Errorf("record %s is in no known state", cm.Name)
	case c.State == stateDone && c.Real == "":
		return c, fmt.Errorf("record %s is done without a copy", cm.Name)
	}
	return c, nil
}

func (c *Copy) configMap() *corev1.ConfigMap {
	data := map[string]string{
		keyStorage: c.Storage, keyVolume: c.Volume, keySource: c.Source, keyNode: c.Node,
		keyHolder: strconv.Itoa(c.Holder), keySlot: c.Slot, keyState: c.State,
	}
	for k, v := range map[string]string{keyBefore: strings.Join(c.Before, "\n"), keyTask: c.Task, keyCopy: c.Real} {
		if v != "" {
			data[k] = v
		}
	}
	return &corev1.ConfigMap{
		Namespace: Namespace, Name: c.Name,
		Labels:     map[string]string{CopyLabel: ""},
		Finalizers: []string{copyFinalizer},
		Data:       data,
	}
}

func Copies(ctx context.Context, c client.Reader) (map[string]*Copy, error) {
	list := &corev1.ConfigMapList{}
	if err := c.List(ctx, list, client.InNamespace(Namespace), client.HasLabels{CopyLabel}); err != nil {
		return nil, fmt.Errorf("listing the volume copies: %w", err)
	}
	copies := map[string]*Copy{}
	for i := range list.Items {
		cp, err := parseCopy(&list.Items[i])
		if err != nil {
			ctrl.LoggerFrom(ctx).Info("skipping a malformed volume copy record", "record", list.Items[i].Name, "error", err.Error())
			continue
		}
		if cp.State == stateDone {
			copies[cp.PluginID()] = &cp
		}
	}
	return copies, nil
}

var volumeName = regexp.MustCompile(`^(?:(\d+)/)?vm-(\d+)-[A-Za-z0-9_.-]+$`)

func volumeVMID(name string) int {
	m := volumeName.FindStringSubmatch(name)
	if len(m) != 3 || (m[1] != "" && m[1] != m[2]) {
		return 0
	}
	id, err := strconv.Atoi(m[2])
	if err != nil {
		return 0
	}
	return id
}

func splitVolID(volid string) (string, string, bool) {
	return strings.Cut(volid, ":")
}
