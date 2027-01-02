package provisioner

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/url"
	"slices"
	"strconv"
	"strings"

	"github.com/cosi-project/runtime/pkg/safe"
	"github.com/siderolabs/talos/pkg/machinery/api/machine"
	"github.com/siderolabs/talos/pkg/machinery/config/configpatcher"
	"github.com/siderolabs/talos/pkg/machinery/resources/config"
	"k8s.io/apimachinery/pkg/util/yaml"
)

const (
	talosMirrorKind  = "RegistryMirrorConfig"
	talosTLSKind     = "RegistryTLSConfig"
	yamlBufferLength = 4096
)

type TalosMirrorNode interface {
	SetMirrors(ctx context.Context, want []RegistryMirror) error
	Close() error
}

type TalosMirrorDialer func(ctx context.Context, clientConfig []byte, address string) (TalosMirrorNode, error)

func DialTalosMirrors(ctx context.Context, raw []byte, address string) (TalosMirrorNode, error) { //nolint:ireturn // a TalosMirrorDialer, which tests stand in for with nodes of their own
	n, err := connectTalos(ctx, raw, address)
	if err != nil {
		return nil, err
	}
	return n, nil
}

func (n *talosNode) SetMirrors(ctx context.Context, want []RegistryMirror) error {
	current, err := safe.StateGetByID[*config.MachineConfig](ctx, n.c.COSI, config.ActiveID)
	if err != nil {
		return fmt.Errorf("%s: reading the machine configuration: %w", n.address, notReady(err))
	}
	raw, err := current.Provider().Bytes()
	if err != nil {
		return fmt.Errorf("%s: reading the machine configuration: %w", n.address, err)
	}
	next, changed, err := talosWithMirrors(raw, want)
	if err != nil || !changed {
		return err
	}
	if _, err := n.c.ApplyConfiguration(ctx, &machine.ApplyConfigurationRequest{Data: next, Mode: machine.ApplyConfigurationRequest_NO_REBOOT}); err != nil {
		return fmt.Errorf("%s: applying the mirror: %w", n.address, notReady(err))
	}
	return nil
}

type talosDoc map[string]any

func (d talosDoc) text(key string) string {
	s, ok := d[key].(string)
	if !ok {
		return ""
	}
	return strings.TrimSpace(s)
}

func (d talosDoc) id() string { return d.text("kind") + "/" + d.text("name") }

func (d talosDoc) same(other talosDoc) bool {
	canonical := func(doc talosDoc) []byte {
		copied := talosDoc{}
		maps.Copy(copied, doc)
		if ca := doc.text("ca"); ca != "" {
			copied["ca"] = ca
		}
		raw, err := json.Marshal(copied)
		if err != nil {
			return nil
		}
		return raw
	}
	return bytes.Equal(canonical(d), canonical(other))
}

// ourEndpoints gives the hosts a mirror document names, if all of them are the shared registry's.
func (d talosDoc) ourEndpoints() []string {
	list, ok := d["endpoints"].([]any)
	if !ok {
		return nil
	}
	var hosts []string
	for _, e := range list {
		endpoint, ok := e.(map[string]any)
		if !ok {
			return nil
		}
		u, err := url.Parse(talosDoc(endpoint).text("url"))
		if err != nil || u.Port() != strconv.Itoa(RegistryPort) || u.Path != "/v2/"+d.text("name") {
			return nil
		}
		hosts = append(hosts, u.Host)
	}
	return hosts
}

func talosDocs(raw []byte) ([]talosDoc, error) {
	dec := yaml.NewYAMLOrJSONDecoder(bytes.NewReader(raw), yamlBufferLength)
	var docs []talosDoc
	for {
		var d talosDoc
		if err := dec.Decode(&d); errors.Is(err, io.EOF) {
			return docs, nil
		} else if err != nil {
			return nil, fmt.Errorf("reading the machine configuration: %w", err)
		}
		docs = append(docs, d)
	}
}

func talosMirrorDocs(want []RegistryMirror) ([]talosDoc, error) {
	var docs []talosDoc
	var hosts []string
	for _, m := range want {
		var endpoints []any
		for _, e := range m.Endpoints {
			u, err := url.Parse(e)
			if err != nil {
				return nil, fmt.Errorf("the mirror of %s: %w", m.Registry, err)
			}
			endpoints = append(endpoints, map[string]any{urlKey: e, "overridePath": true})
			if !slices.Contains(hosts, u.Host) {
				hosts = append(hosts, u.Host)
				docs = append(docs, talosDoc{apiVersionKey: v1alpha1, "kind": talosTLSKind, "name": u.Host, "ca": m.CABundle})
			}
		}
		docs = append(docs, talosDoc{apiVersionKey: v1alpha1, "kind": talosMirrorKind, "name": m.Registry, "endpoints": endpoints})
	}
	return docs, nil
}

// sharedMirrorDocs gives the documents that are the shared registry's, and the mirrors that are not.
func sharedMirrorDocs(have []talosDoc) (map[string]talosDoc, map[string]bool) {
	ours, theirs := map[string]talosDoc{}, map[string]bool{}
	var hosts []string
	for _, d := range have {
		switch {
		case d.text("kind") != talosMirrorKind:
		case d.ourEndpoints() != nil:
			ours[d.id()] = d
			hosts = append(hosts, d.ourEndpoints()...)
		default:
			theirs[d.id()] = true
		}
	}
	for _, d := range have {
		// The cluster's own mirror on the same host needs the authority too.
		theirOwn := func(o talosDoc) bool {
			return o.text("kind") == talosMirrorKind && o.ourEndpoints() == nil && strings.Contains(fmt.Sprint(o["endpoints"]), "//"+d.text("name"))
		}
		if d.text("kind") == talosTLSKind && slices.Contains(hosts, d.text("name")) && !slices.ContainsFunc(have, theirOwn) {
			ours[d.id()] = d
		}
	}
	return ours, theirs
}

func talosPatchText(d talosDoc) (string, error) {
	text, err := json.Marshal(d)
	if err != nil {
		return "", fmt.Errorf("writing the mirror: %w", err)
	}
	return string(text), nil
}

// talosWithMirrors adds, renews and removes the shared registry's documents, and touches no other.
func talosWithMirrors(raw []byte, want []RegistryMirror) ([]byte, bool, error) {
	have, err := talosDocs(raw)
	if err != nil {
		return nil, false, err
	}
	wanted, err := talosMirrorDocs(want)
	if err != nil {
		return nil, false, err
	}
	ours, theirs := sharedMirrorDocs(have)
	var add []string
	for _, w := range wanted {
		if old, ok := ours[w.id()]; (ok && old.same(w)) || theirs[w.id()] {
			delete(ours, w.id())
			continue
		}
		text, textErr := talosPatchText(w)
		if textErr != nil {
			return nil, false, textErr
		}
		add = append(add, text)
	}
	var changes []string
	for _, d := range ours {
		text, textErr := talosPatchText(talosDoc{apiVersionKey: v1alpha1, "kind": d.text("kind"), "name": d.text("name"), "$patch": "delete"})
		if textErr != nil {
			return nil, false, textErr
		}
		changes = append(changes, text)
	}
	slices.Sort(changes)
	if len(add) > 0 {
		changes = append(changes, strings.Join(add, "\n---\n"))
	}
	if len(changes) == 0 {
		return raw, false, nil
	}
	patches, err := configpatcher.LoadPatches(changes)
	if err != nil {
		return nil, false, fmt.Errorf("writing the mirror: %w", err)
	}
	patched, err := configpatcher.Apply(configpatcher.WithBytes(raw), patches)
	if err != nil {
		return nil, false, fmt.Errorf("adding the mirror to the machine configuration: %w", err)
	}
	next, err := patched.Bytes()
	if err != nil {
		return nil, false, fmt.Errorf("adding the mirror to the machine configuration: %w", err)
	}
	return next, true, nil
}
