// Package redact takes secrets out of what Kubehenge hands out for someone to read: log lines, a
// node's boot log, and the objects of a support bundle.
package redact

import (
	"regexp"
	"strings"
)

// Mark stands where a secret was.
const Mark = "[REDACTED]"

var (
	// A key that names a secret, followed by its value: in JSON, YAML, a flag or key=value.
	keyed = regexp.MustCompile(`(?i)("?[a-z0-9_.-]*(?:password|passwd|secret|token|apikey|api_key|privatekey|private_key|certificatekey|certificate_key|certificate-key)[a-z0-9_.-]*"?\s*[:=]\s*)("(?:[^"\\]|\\.)*"|[^\s,;}&"]+)`)
	// A flag that takes a secret as its next argument, as kubeadm join and k3s print theirs.
	flagged = regexp.MustCompile(`(?i)(--(?:token|password|certificate-key|agent-token)\s+)(\S+)`)
	bearer  = regexp.MustCompile(`(?i)(bearer\s+)[a-z0-9._~+/=-]+`)
	// A kubeadm bootstrap token, wherever it stands.
	bootstrapToken = regexp.MustCompile(`\b[a-z0-9]{6}\.[a-z0-9]{16}\b`)
	privateKey     = regexp.MustCompile(`-{5}BEGIN [A-Z ]*PRIVATE KEY(?: BLOCK)?-{5}`)
	privateKeyEnd  = regexp.MustCompile(`-{5}END [A-Z ]*PRIVATE KEY(?: BLOCK)?-{5}`)
	// The last line of a key's body, which can be short, and the ones before it.
	keyLast = regexp.MustCompile(`(?:^|\s)[A-Za-z0-9+/]+={0,2}\s*$`)
	keyBody = regexp.MustCompile(`(?:^|\s)[A-Za-z0-9+/]{16,}={0,2}\s*$`)
	// A PEM block in base64, as kubeconfigs and Secrets hold them.
	encodedPEM = regexp.MustCompile(`LS0tLS1CRUdJTi[A-Za-z0-9+/]*={0,2}`)
	// An image's tag, which follows a name such as external-secrets as a value would.
	imageTag = regexp.MustCompile(`^(?:latest|v?\d+\.\d+[\w.-]*(?:@sha256:[0-9a-f]{64})?)[:.)'\]\\]*$`)
)

// How base64 starts for a PEM block that holds a certificate, which is no secret.
const encodedCertificate = "LS0tLS1CRUdJTiBDRVJUSUZJQ0FU"

// Secrets that no key above names. These run first, as keyed would cut a quoted value short.
var shaped = []struct {
	pattern *regexp.Regexp
	with    string
}{
	{regexp.MustCompile(`(?i)((?:password|passwd|secret|token|apikey)[a-z0-9_.-]*\s*[:=]\s*)'[^']*'`), "${1}" + Mark},
	// A quoted value inside a quoted message.
	{regexp.MustCompile(`(?i)((?:password|passwd|secret|token|apikey)[a-z0-9_.-]*(?:\\")?\s*[:=]\s*\\")(?:[^"\\]|\\[^"])+`), "${1}" + Mark},
	{regexp.MustCompile(`(?i)((?:client-key-data|client-key|key-data|tls\.key|ssh-privatekey|api-key|access-key|account_?key|sharedaccesskey)"?\s*[:=]\s*"?)[^\s"',;}/\[][^\s"',;}]*`), "${1}" + Mark},
	{regexp.MustCompile(`(?i)\b((?:requirepass|masterauth)\s+)\S+`), "${1}" + Mark},
	{regexp.MustCompile(`(?i)(;\s*pwd=)[^;"'\s]+`), "${1}" + Mark},
	{regexp.MustCompile(`(?i)(authorization"?\s*[:=]\s*\[?"?(?:basic|token)\s+)[^\s"\]]+`), "${1}" + Mark},
	{regexp.MustCompile(`(PVEAuthCookie=)[^\s;"]+`), "${1}" + Mark},
	// The password, or a token alone, before the host of an address.
	{regexp.MustCompile(`([a-zA-Z][a-zA-Z0-9+.-]*://[^\s/:@"']*:)[^\s/"']+@`), "${1}" + Mark + "@"},
	{regexp.MustCompile(`(://)[A-Za-z0-9_-]{20,}@`), "${1}" + Mark + "@"},
	{regexp.MustCompile(`(\b[\w.-]+:)[^\s@"']+(@tcp\()`), "${1}" + Mark + "${2}"},
	// Tokens known by their shape: JWTs, GitHub, GitLab, AWS, Slack, API keys, k3s and age.
	{regexp.MustCompile(`\beyJ[\w-]+\.eyJ[\w-]+\.[\w-]*`), Mark},
	{regexp.MustCompile(`\b(?:gh[pousr]_[A-Za-z0-9]{36,}|github_pat_\w{22,}|glpat-[\w-]{20,}|AKIA[0-9A-Z]{16}|xox[abprs]-[\w-]{10,}|sk-[\w-]{20,})`), Mark},
	{regexp.MustCompile(`\bK10[0-9a-f]{64}::[\w.:-]+|\bAGE-SECRET-KEY-1[0-9A-Z]{58}`), Mark},
}

// Line takes the secrets out of one line of a log.
func Line(s string) string {
	if privateKey.MatchString(s) {
		return Mark
	}
	for _, p := range shaped {
		s = p.pattern.ReplaceAllString(s, p.with)
	}
	s = encodedPEM.ReplaceAllStringFunc(s, func(m string) string {
		if strings.HasPrefix(m, encodedCertificate) {
			return m
		}
		return Mark
	})
	s = keyed.ReplaceAllStringFunc(s, func(m string) string {
		parts := keyed.FindStringSubmatch(m)
		if strings.HasSuffix(parts[1], ":") && imageTag.MatchString(parts[2]) {
			return m
		}
		if strings.HasPrefix(parts[2], `"`) {
			return parts[1] + `"` + Mark + `"`
		}
		return parts[1] + Mark
	})
	s = flagged.ReplaceAllString(s, "${1}"+Mark)
	s = bearer.ReplaceAllString(s, "${1}"+Mark)
	return bootstrapToken.ReplaceAllString(s, Mark)
}

// maxKeyLines is how far a private key without an end is taken out. A PEM key is shorter.
const maxKeyLines = 256

// Lines redacts a log one line after another, and takes a private key's lines out with them.
type Lines struct {
	Out []string
	// left is how many more lines the open key may take.
	left int
}

// Add redacts the next line.
func (k *Lines) Add(line string) {
	switch {
	case k.left > 0:
		switch {
		case privateKeyEnd.MatchString(line):
			k.left = 0
		case privateKey.MatchString(line):
			k.left = maxKeyLines
		default:
			k.left--
		}
	case privateKey.MatchString(line):
		if !privateKeyEnd.MatchString(line) {
			k.left = maxKeyLines
		}
		k.Out = append(k.Out, Mark)
	case privateKeyEnd.MatchString(line):
		// The key's start was cut off, so what stands before its end is taken back.
		kept := len(k.Out)
		for body := keyLast; kept > 0 && body.MatchString(k.Out[kept-1]); body = keyBody {
			kept--
		}
		k.Out = append(k.Out[:kept], Mark)
	default:
		k.Out = append(k.Out, Line(line))
	}
}

// Text takes the secrets out of every line of a text, and a private key's lines with them.
func Text(s string) string {
	var k Lines
	for l := range strings.SplitSeq(s, "\n") {
		k.Add(l)
	}
	return strings.Join(k.Out, "\n")
}

// What names a secret in an object's field: such a key's text is taken out whole.
var secretKeys = []string{
	"password", "passwd", "secret", "token", "privatekey", "apikey", "credential", "talosconfig",
	"kubeconfig", "certificatekey", "encryptionkey",
}

// What a key that names a secret ends in when its value only refers to one, such as secretName.
var referenceSuffixes = []string{"name", "names", "ref", "refs", "namespace", "kind", "path", "file"}

// secretKey tells whether an object's field holds a secret, rather than naming or referring to one.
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

// Object takes the secrets out of an object decoded from JSON, in place: the text of every field
// whose key names a secret, and secrets within any other text, such as a Helm chart's values.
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
