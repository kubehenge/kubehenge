// Package redact takes secrets out of what Kubehenge hands out for someone to read.
package redact

import (
	"regexp"
	"strings"
)

const Mark = "[REDACTED]"

var (
	keyed          = regexp.MustCompile(`(?i)("?[a-z0-9_.-]*(?:password|passwd|secret|token|apikey|api_key|privatekey|private_key|certificatekey|certificate_key|certificate-key)[a-z0-9_.-]*"?\s*[:=]\s*)("(?:[^"\\]|\\.)*"|[^\s,;}&"]+)`)
	flagged        = regexp.MustCompile(`(?i)(--(?:token|password|certificate-key|agent-token)\s+)(\S+)`)
	bearer         = regexp.MustCompile(`(?i)(bearer\s+)[a-z0-9._~+/=-]+`)
	bootstrapToken = regexp.MustCompile(`\b[a-z0-9]{6}\.[a-z0-9]{16}\b`)
	privateKey     = regexp.MustCompile(`-{5}BEGIN [A-Z ]*PRIVATE KEY-{5}`)
)

func Line(s string) string {
	if privateKey.MatchString(s) {
		return Mark
	}
	s = keyed.ReplaceAllStringFunc(s, func(m string) string {
		parts := keyed.FindStringSubmatch(m)
		if strings.HasPrefix(parts[2], `"`) {
			return parts[1] + `"` + Mark + `"`
		}
		return parts[1] + Mark
	})
	s = flagged.ReplaceAllString(s, "${1}"+Mark)
	s = bearer.ReplaceAllString(s, "${1}"+Mark)
	return bootstrapToken.ReplaceAllString(s, Mark)
}

func Text(s string) string {
	lines := strings.Split(s, "\n")
	for i, l := range lines {
		lines[i] = Line(l)
	}
	return strings.Join(lines, "\n")
}

var secretKeys = []string{
	"password", "passwd", "secret", "token", "privatekey", "apikey", "credential", "talosconfig",
	"kubeconfig", "certificatekey", "encryptionkey",
}

var referenceSuffixes = []string{"name", "names", "ref", "refs", "namespace", "kind", "path", "file"}

func secretKey(key string) bool {
	k := strings.ToLower(strings.NewReplacer("_", "", "-", "").Replace(key))
	for _, suffix := range referenceSuffixes {
		if strings.HasSuffix(k, suffix) {
			return false
		}
	}
	for _, s := range secretKeys {
		if strings.Contains(k, s) {
			return true
		}
	}
	return false
}

func Object(v any) any {
	switch t := v.(type) {
	case map[string]any:
		for k, val := range t {
			if s, ok := val.(string); ok && secretKey(k) && s != "" {
				t[k] = Mark
				continue
			}
			t[k] = Object(val)
		}
		return t
	case []any:
		for i := range t {
			t[i] = Object(t[i])
		}
		return t
	case string:
		return Text(t)
	default:
		return v
	}
}
