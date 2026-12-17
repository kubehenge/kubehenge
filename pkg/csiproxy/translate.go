package csiproxy

import (
	"bytes"
	"encoding/json"
	"maps"
	"net/url"
	"slices"
	"strings"
)

type names struct {
	toReal, toPlugin map[string]string
}

func newNames(copies map[string]*Copy) names {
	n := names{toReal: map[string]string{}, toPlugin: map[string]string{}}
	for id, c := range copies {
		n.toReal[id] = c.Real
		n.toPlugin[c.Real] = id
	}
	return n
}

func (n names) empty() bool {
	return len(n.toReal) == 0
}

func volumeIDChar(c byte) bool {
	return c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || strings.IndexByte("._-:/", c) >= 0
}

func replace(s string, m map[string]string) string {
	if len(m) == 0 || !strings.Contains(s, ":") {
		return s
	}
	keys := slices.SortedFunc(maps.Keys(m), func(a, b string) int { return len(b) - len(a) })
	var out strings.Builder
	for i := 0; i < len(s); {
		if i > 0 && volumeIDChar(s[i-1]) {
			out.WriteByte(s[i])
			i++
			continue
		}
		replaced := false
		for _, k := range keys {
			end := i + len(k)
			if strings.HasPrefix(s[i:], k) && (end == len(s) || !volumeIDChar(s[end])) {
				out.WriteString(m[k])
				i = end
				replaced = true
				break
			}
		}
		if !replaced {
			out.WriteByte(s[i])
			i++
		}
	}
	return out.String()
}

func values(v url.Values, m map[string]string) url.Values {
	out := make(url.Values, len(v))
	for k, vs := range v {
		for _, s := range vs {
			out[k] = append(out[k], replace(s, m))
		}
	}
	return out
}

func (n names) volumePath(storage, volume string) string {
	if realID, ok := n.toReal[volume]; ok {
		return realID
	}
	if realID, ok := n.toReal[storage+":"+volume]; ok {
		_, name, _ := splitVolID(realID)
		return name
	}
	return volume
}

func translateJSON(body []byte, m map[string]string) []byte {
	if len(m) == 0 {
		return body
	}
	dec := json.NewDecoder(bytes.NewReader(body))
	dec.UseNumber()
	var v any
	if err := dec.Decode(&v); err != nil {
		return body
	}
	out, err := json.Marshal(walk(v, m))
	if err != nil {
		return body
	}
	return append(out, '\n')
}

func walk(v any, m map[string]string) any {
	switch t := v.(type) {
	case string:
		return replace(t, m)
	case []any:
		for i := range t {
			t[i] = walk(t[i], m)
		}
	case map[string]any:
		for k, e := range t {
			t[k] = walk(e, m)
		}
	}
	return v
}
