package mcp

import (
	"context"
	"crypto/x509"
	"encoding/pem"
	"maps"
	"net/http"
	"net/url"
	"reflect"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	sdk "github.com/modelcontextprotocol/go-sdk/mcp"
	"sigs.k8s.io/yaml"

	"github.com/kubehenge/kubehenge/pkg/assist"
	"github.com/kubehenge/kubehenge/pkg/redact"
)

var certificateBlocks = regexp.MustCompile(`(?:-{5}BEGIN CERTIFICATE-{5}[\s\S]*?-{5}END CERTIFICATE-{5}\s*)+`)

// namedCertificates is how many certificates of a bundle are named.
const namedCertificates = 5

// certificates shows each run of PEM certificates as whose they are and when they end.
func certificates(s string) string {
	return certificateBlocks.ReplaceAllStringFunc(s, func(run string) string {
		var named []string
		total := 0
		for block, rest := pem.Decode([]byte(run)); block != nil; block, rest = pem.Decode(rest) {
			total++
			if total > namedCertificates {
				continue
			}
			if c, err := x509.ParseCertificate(block.Bytes); err == nil {
				named = append(named, c.Subject.String()+", ends "+c.NotAfter.UTC().Format(time.DateOnly))
			} else {
				named = append(named, "unreadable")
			}
		}
		if total > namedCertificates {
			named = append(named, "and "+strconv.Itoa(total-namedCertificates)+" more")
		}
		what := "certificate"
		if total != 1 {
			what = strconv.Itoa(total) + " certificates"
		}
		return "[" + what + ", not shown: " + strings.Join(named, "; ") + "]"
	})
}

// What stands in a shown value for what is not in it.
var markers = []string{notShown, redact.Mark, redact.KeyLeftOut, "certificate, not shown", "certificates, not shown", cutNote}

// hidden names the first setting that holds a marker, or nothing.
func hidden(value any, at string) string {
	switch v := value.(type) {
	case map[string]any:
		for _, key := range slices.Sorted(maps.Keys(v)) {
			if found := hidden(v[key], at+"."+key); found != "" {
				return found
			}
		}
	case []any:
		for i, element := range v {
			object, _ := element.(map[string]any)
			if found := hidden(element, at+"["+elementName(object, i)+"]"); found != "" {
				return found
			}
		}
	case string:
		// An address carries its mark escaped where a client has rewritten it.
		plainText, err := url.PathUnescape(v)
		if err != nil {
			plainText = v
		}
		if slices.ContainsFunc(markers, func(m string) bool { return strings.Contains(plainText, m) }) {
			return at
		}
	}
	return ""
}

// restore puts the current value back wherever what was sent is its shown form.
func restore(key string, sent, current any) any {
	if current != nil && reflect.DeepEqual(sent, shown(key, current)) {
		return current
	}
	switch v := sent.(type) {
	case map[string]any:
		return restoreObject(v, asType[map[string]any](current))
	case []any:
		return restoreList(key, v, asType[[]any](current))
	}
	return sent
}

func restoreObject(sent, current map[string]any) map[string]any {
	out := map[string]any{}
	for k, v := range sent {
		if k == "password" && v == notShown && asType[bool](current["passwordSet"]) {
			out["passwordSet"] = true
			continue
		}
		key := k
		if name, ok := sent["name"].(string); ok && k == "value" {
			key = name
		}
		out[k] = restore(key, v, current[k])
	}
	return out
}

// restoreList takes each entry for the current one it shows, and an edited one by its name.
func restoreList(key string, sent, current []any) []any {
	out := make([]any, len(sent))
	used := make([]bool, len(current))
	for i, element := range sent {
		is := func(j int) bool { return !used[j] && reflect.DeepEqual(element, shown(key, current[j])) }
		found := -1
		if i < len(current) && is(i) {
			found = i
		}
		for j := 0; found < 0 && j < len(current); j++ {
			if is(j) {
				found = j
			}
		}
		if found >= 0 {
			used[found], out[i] = true, current[found]
			continue
		}
		out[i] = restore(key, element, namesake(current, element))
	}
	return out
}

func namesake(current []any, element any) any {
	sent := asType[map[string]any](element)
	for _, field := range []string{"name", "path", "registry"} {
		name, ok := sent[field].(string)
		if !ok {
			continue
		}
		for _, c := range current {
			if asType[map[string]any](c)[field] == name {
				return c
			}
		}
	}
	return nil
}

func stillHidden(body map[string]any) *sdk.CallToolResult {
	if at := hiddenInSpec(asType[string](body[argSpec])); at != "" {
		return failed(codeBadInput, at+" holds a hidden value, which cannot be sent back",
			"Ask the person for that value and call again with it, or ask them to copy the cluster in Kubehenge")
	}
	for _, part := range []string{argVariables, "pools", argSettings} {
		if at := hidden(body[part], part); at != "" {
			return failed(codeBadInput, at+" holds a hidden value, which cannot be sent back. The person must enter it in Kubehenge",
				"Call again without that change, and ask the person to enter it in Kubehenge")
		}
	}
	return nil
}

// hiddenInSpec names the first part of a spec that holds a marker, or nothing.
func hiddenInSpec(spec string) string {
	_, documents := specDocuments(spec)
	for _, document := range documents {
		var object map[string]any
		if err := yaml.Unmarshal([]byte(document), &object); err == nil {
			if found := hidden(object, asType[string](object["kind"])); found != "" {
				return "spec: " + found
			}
		}
	}
	// A spec that was cut or broken on the way may not parse.
	return hidden(strings.Join(documents, "\n"), argSpec)
}

// unhide gives a cluster's changed settings their current values back where they were sent as shown.
func (s *server) unhide(ctx context.Context, g *assist.Grant, namespace, cluster string, body map[string]any) *sdk.CallToolResult {
	if stillHidden(body) == nil {
		return nil
	}
	var now struct {
		Variables   map[string]any   `json:"variables"`
		WorkerPools []map[string]any `json:"workerPools"`
	}
	path := "/api/clusters/" + url.PathEscape(namespace) + "/" + url.PathEscape(cluster)
	if stopped := s.fetch(ctx, g, http.MethodGet, path, nil, &now); stopped != nil {
		return stopped
	}
	if variables, ok := body[argVariables].(map[string]any); ok {
		body[argVariables] = restoreObject(variables, now.Variables)
	}
	pools := asType[map[string]any](body["pools"])
	for _, p := range now.WorkerPools {
		if sent, ok := pools[asType[string](p["name"])].(map[string]any); ok {
			pools[asType[string](p["name"])] = restoreObject(sent, p)
		}
	}
	return stillHidden(body)
}
