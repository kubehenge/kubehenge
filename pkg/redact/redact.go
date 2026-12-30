// Package redact takes secrets out of what Kubehenge hands out for someone to read.
package redact

import (
	"encoding/base64"
	"regexp"
	"slices"
	"strings"
)

const Mark = "[REDACTED]"

const secretWords = `password|passwd|passphrase|_pass\b|secret|token|apikey|api_key|privatekey|private_key|certificatekey|certificate_key|certificate-key`

const (
	privateKeyMarker = `-{5}BEGIN [A-Z ]*PRIVATE KEY(?: BLOCK)?-{5}`
	keyFollows       = `(?:\s*$|\\r|\\n|\s*[A-Za-z0-9+/=]{16,})`
)

var (
	keyed              = regexp.MustCompile(`(?i)("?[a-z0-9_.-]*(?:` + secretWords + `)[a-z0-9_.-]*(?:\\?")?\s*[:=]\s*)("(?:[^"\\]|\\.)*"|'[^']*'|\\"(?:[^"\\]|\\[^"])*|[^\s"]+)`)
	flagged            = regexp.MustCompile(`(?i)(--[a-z0-9-]*(?:token|password|passphrase|secret-key|certificate-key)\s+|\b(?:k3s|rke2)\s+(?:agent|server)\b.*?\s-t\s+)(\S+)`)
	bearer             = regexp.MustCompile(`(?i)(bearer\s+)([a-z0-9._~+/=:-]+)`)
	bootstrapToken     = regexp.MustCompile(`\b[a-z0-9]{6}\.[a-z0-9]{16}\b`)
	privateKey         = regexp.MustCompile(privateKeyMarker)
	privateKeyEnd      = regexp.MustCompile(`-{5}END [A-Z ]*PRIVATE KEY(?: BLOCK)?-{5}`)
	keyOpens           = regexp.MustCompile(privateKeyMarker + `(?:\s*$|\\r|\\n)`)
	keyHeld            = regexp.MustCompile(privateKeyMarker + keyFollows)
	keyAfter           = regexp.MustCompile(`^` + keyFollows)
	keyLast            = regexp.MustCompile(`(?:^|\s)[A-Za-z0-9+/]+={0,2}\s*$`)
	keyBody            = regexp.MustCompile(`(?:^|\s)[A-Za-z0-9+/]{16,}={0,2}\s*$`)
	keyWrapped         = regexp.MustCompile(`(?:^|[\s"'|:=>\]])[A-Za-z0-9+/]{16,}={0,2}(?:\\[rn])*["',]*\s*$`)
	keyAlone           = regexp.MustCompile(`^\s*["']?[A-Za-z0-9+/]+={0,2}(?:\\[rn])*["',]*\s*$`)
	keyShort           = regexp.MustCompile(`[\s"'|:>\]](?:[A-Za-z0-9+/]*[0-9+/][A-Za-z0-9+/]*={0,2}|[A-Za-z0-9+/]+={1,2})(?:\\[rn])*["',]*\s*$`)
	keyHeader          = regexp.MustCompile(`^\s*$|(?:^|\s)(?:Proc-Type|DEK-Info|Version|Comment|Charset|Hash|MessageID): |(?:^|\s)=[A-Za-z0-9+/]{4}\s*$`)
	certificateKeyNext = regexp.MustCompile(`(?i)certificate key:\s*$`)
	hexKey             = regexp.MustCompile(`\b[0-9a-f]{64}\b`)
	encodedPEM         = regexp.MustCompile(`LS0tLS1CRUdJTi[A-Za-z0-9+/]*={0,2}`)
	base64Run          = regexp.MustCompile(`[A-Za-z0-9+/]{16,}={0,2}`)
	wrapStart          = regexp.MustCompile(`^(\s*)((?:.*?[^A-Za-z0-9+/])?)([A-Za-z0-9+/]{16,})\s*$`)
	wrapNext           = regexp.MustCompile(`^(\s*)([A-Za-z0-9+/]+={0,2})\s*$`)
	wrapBehind         = regexp.MustCompile(`\s([A-Za-z0-9+/]+={0,2})\s*$`)
	encodedKeys        = slices.Concat(inBase64("PRIVATE KEY-----"), inBase64("client-key-data: "))
	imageTag           = regexp.MustCompile(`^(?:latest|v?\d+\.\d+[\w.-]*(?:@sha256:[0-9a-f]{64})?)[:.]*$`)
	namespacedName     = regexp.MustCompile(`^[a-z0-9][a-z0-9.-]*/[a-z0-9][a-z0-9.-]*$`)
)

func inBase64(text string) []string {
	const perByte, perChar = 8, 6
	found := make([]string, 0, len("abc"))
	for off := range cap(found) {
		whole := base64.RawStdEncoding.EncodeToString(append(make([]byte, off), text...))
		found = append(found, whole[(off*perByte+perChar-1)/perChar:(off+len(text))*perByte/perChar])
	}
	return found
}

const encodedCertificate = "LS0tLS1CRUdJTiBDRVJUSUZJQ0FU"

var errorWords = []string{"cannot", "context", "failed", "get", "no", "not", "post", "secrets"}

var shaped = []struct {
	pattern *regexp.Regexp
	with    string
	needs   []string
}{
	{regexp.MustCompile(`(?i)((?:client-key-data|client-key|key-data|tls\.key|ssh-privatekey|api-key|access-key|account_?key|sharedaccesskey)"?\s*[:=]\s*"?)[^\s"',;}/\[][^\s"',;}]*`), "${1}" + Mark, []string{"client-key", "key-data", "tls.key", "ssh-privatekey", "api-key", "access-key", "accountkey", "account_key", "sharedaccesskey"}},
	{regexp.MustCompile(`(?i)\b((?:requirepass|masterauth)\s+)\S+`), "${1}" + Mark, []string{"requirepass", "masterauth"}},
	{regexp.MustCompile(`(?i)(;\s*pwd=)[^;"'\s]+`), "${1}" + Mark, []string{"pwd="}},
	{regexp.MustCompile(`(?i)(authorization"?\s*[:=]\s*\[?"?(?:basic|token)\s+)[^\s"\]]+`), "${1}" + Mark, []string{"authorization"}},
	{regexp.MustCompile(`(?i)(authorization"?\s*[:=]\s*\[?"?bearer\s+)[a-z0-9._~+/=:-]+`), "${1}" + Mark, []string{"authorization"}},
	{regexp.MustCompile(`(\\?"auth\\?"\s*:\s*\\?")[A-Za-z0-9+/=]{8,}`), "${1}" + Mark, []string{"auth"}},
	{regexp.MustCompile(`(PVEAuthCookie=)[^\s;"]+`), "${1}" + Mark, []string{"pveauthcookie="}},
	{regexp.MustCompile(`([a-zA-Z][a-zA-Z0-9+.-]*://[^\s/:@"']*:)[^\s/"']+@`), "${1}" + Mark + "@", []string{scheme}},
	{regexp.MustCompile(`(://)[A-Za-z0-9_-]{20,}@`), "${1}" + Mark + "@", []string{scheme}},
	{regexp.MustCompile(`((?i:https?)://)[^\s/:@"'?#\[\\]+@`), "${1}" + Mark + "@", []string{scheme}},
	{regexp.MustCompile(`(\b[\w.-]+:)[^\s@"']+(@tcp\()`), "${1}" + Mark + "${2}", []string{"@tcp("}},
	{regexp.MustCompile(`((?:hooks\.slack\.com/services|discord(?:app)?\.com/api/webhooks)/|api\.telegram\.org/bot)[^\s"'?\\]+`), "${1}" + Mark, []string{"hooks.slack.com/services", "discord", "api.telegram.org/bot"}},
	{regexp.MustCompile(`(?i)((?:[?&]|\\[u]0026)(?:[\w.-]*[_.-])?(?:sig|signature|key|apikey|token|secret|password|passwd|pwd|auth|credential)=)[^&\s"'\\]+`), "${1}" + Mark, []string{"sig=", "signature=", "key=", "token=", "secret=", "password=", "passwd=", "pwd=", "auth=", "credential="}},
	{regexp.MustCompile(`(\bcurl\b.*?\s(?:-u\s*|--user[=\s]+)["']?[^\s:"']+:)[^\s"']+`), "${1}" + Mark, []string{"curl"}},
	{regexp.MustCompile(`(\b(?:echo|printf)\s+(?:-[neE]+\s+|'%s'\s+|"%s"\s+)?)(?:"[^"]*"|'[^']*'|[^\s|"']+)(\s*\|.*--password-stdin)`), "${1}" + Mark + "${2}", []string{"--password-stdin"}},
	{regexp.MustCompile(`(\b(?:login|machine)\s+\S+\s+password\s+)\S+`), "${1}" + Mark, []string{password}},
	{regexp.MustCompile(`^(\s*password\s+)[^\s:=]+\s*$`), "${1}" + Mark, []string{password}},
	{regexp.MustCompile(`(\bauth\s*=\s*\\?["'])[A-Za-z0-9+/=]{8,}`), "${1}" + Mark, []string{"auth"}},
	{regexp.MustCompile(`(?i)((?:^|[\s"'{,;])pwd\s*:\s*["']?)[^\s"'/$,}\[][^\s"',}]*`), "${1}" + Mark, []string{"pwd"}},
	{regexp.MustCompile(`\beyJ[\w-]+\.eyJ[\w-]+\.[\w-]*`), Mark, []string{"eyj"}},
	{regexp.MustCompile(`\b(?:gh[pousr]_[A-Za-z0-9]{36,}|github_pat_\w{22,}|glpat-[\w-]{20,}|AKIA[0-9A-Z]{16}|xox[abprs]-[\w-]{10,}|sk-[\w-]{20,})`), Mark, []string{"ghp_", "gho_", "ghu_", "ghs_", "ghr_", "github_pat_", "glpat-", "akia", "xox", "sk-"}},
	{regexp.MustCompile(`\bK10[0-9a-f]{64}::[\w.:-]+|\bAGE-SECRET-KEY-1[0-9A-Z]{58}`), Mark, []string{"k10", "age-secret-key-1"}},
}

const scheme, password = "://", "password"

var (
	keyedNeeds   = strings.Split(strings.ReplaceAll(secretWords, `\b`, ""), "|")
	flaggedNeeds = []string{"token", password, "passphrase", "secret-key", "certificate-key", "k3s", "rke2"}
)

const keyName = "PRIVATE KEY"

func fold(s string) string { return strings.ReplaceAll(strings.ToLower(s), "ſ", "s") }

func holds(s string, texts []string) bool {
	return slices.ContainsFunc(texts, func(text string) bool { return strings.Contains(s, text) })
}

var harmless = regexp.MustCompile(`(?i)^(?:true|false|enabled|disabled|none|(?:\d+(?:\.\d+)?(?:ms|s|m|h|d))+)$`)

var digits = regexp.MustCompile(`^\d+$`)

func counted(name, value string) bool {
	return digits.MatchString(value) && slices.ContainsFunc([]string{"tokens", "secrets", "seconds", "length", "count"},
		func(s string) bool { return strings.HasSuffix(name, s) })
}

var userOnly = regexp.MustCompile(`([a-zA-Z][a-zA-Z0-9+.-]*://)([^\s/:@"'?#\[]+)@`)

func Field(key, value string) string {
	name := strings.ToLower(key)
	if value != "" && secretKey(key) && !harmless.MatchString(value) && !counted(name, value) && !strings.HasSuffix(name, "ttl") && !strings.HasSuffix(name, "expiration") {
		return Mark
	}
	return Text(userOnly.ReplaceAllStringFunc(value, func(m string) string {
		parts := userOnly.FindStringSubmatch(m)
		if parts[2] == "git" {
			return m
		}
		return parts[1] + Mark + "@"
	}))
}

func Line(s string) string {
	if strings.Contains(s, keyName) && (keyHeld.MatchString(s) || privateKey.MatchString(s) && privateKeyEnd.MatchString(s)) {
		return Mark
	}
	folded := fold(s)
	for _, p := range shaped {
		if holds(folded, p.needs) {
			s = p.pattern.ReplaceAllString(s, p.with)
		}
	}
	s = encodedPEM.ReplaceAllStringFunc(s, encodedValue)
	if holdsKey(s) {
		s = base64Run.ReplaceAllStringFunc(s, func(run string) string {
			if holdsKey(run) {
				return Mark
			}
			return run
		})
	}
	if holds(folded, keyedNeeds) {
		s = keyed.ReplaceAllStringFunc(s, keyedValue)
	}
	if holds(folded, flaggedNeeds) {
		s = flagged.ReplaceAllStringFunc(s, flaggedValue)
	}
	if strings.Contains(folded, "bearer") {
		s = bearer.ReplaceAllStringFunc(s, bearerValue)
	}
	if strings.Contains(s, ".") {
		s = bootstrapToken.ReplaceAllString(s, Mark)
	}
	return s
}

func encodedValue(m string) string {
	if !strings.HasPrefix(m, encodedCertificate) {
		return Mark
	}
	raw, _ := base64.RawStdEncoding.DecodeString(strings.TrimRight(m, "="))
	if strings.Contains(string(raw), "PRIVATE KEY") {
		return Mark
	}
	return m
}

func keyedValue(m string) string {
	parts := keyed.FindStringSubmatch(m)
	before, value := parts[1], parts[2]
	quote := ""
	for _, q := range []string{`\"`, `"`, "'"} {
		if strings.HasPrefix(value, q) {
			quote, value = q, value[len(q):]
			break
		}
	}
	core := strings.TrimRight(value, `,;}&)]'"\`)
	if core == "" || readable(before, quote, core) {
		return m
	}
	switch quote {
	case "":
		return before + Mark + value[len(core):]
	case `\"`:
		return before + quote + Mark
	default:
		return before + quote + Mark + quote
	}
}

func readable(before, quote, value string) bool {
	name := strings.ToLower(strings.NewReplacer("_", "", "-", "").Replace(strings.Trim(before, `"'\=: `+"\t")))
	word := strings.ToLower(strings.TrimRight(value, ":."))
	switch {
	case strings.Trim(value, "[{&") == "", strings.HasPrefix(value, strings.TrimSuffix(Mark, "]")):
		return true
	case counted(name, value):
		return true
	case word == "true", word == "false", word == "null", strings.HasSuffix(name, ".go"):
		return true
	case slices.ContainsFunc(referenceSuffixes, func(s string) bool { return strings.HasSuffix(name, s) }),
		strings.HasSuffix(name, "ttl"), strings.HasSuffix(name, "expiration"):
		return true
	case name == "secret" && namespacedName.MatchString(value):
		return true
	}
	if quote != "" {
		return false
	}
	colon := strings.HasSuffix(before, ": ")
	return colon && slices.Contains(errorWords, word) || strings.HasSuffix(before, ":") && imageTag.MatchString(value)
}

func flaggedValue(m string) string {
	parts := flagged.FindStringSubmatch(m)
	if parts[2] == "true" || parts[2] == "false" || strings.HasPrefix(parts[2], "-") {
		return m
	}
	return parts[1] + Mark
}

func bearerValue(m string) string {
	parts := bearer.FindStringSubmatch(m)
	token := strings.TrimRight(parts[2], ".:")
	if len(token) < shortestToken && !strings.ContainsAny(token, ".0123456789") {
		return m
	}
	return parts[1] + Mark
}

const shortestToken = 20

const maxKeyLines = 256

const KeyLeftOut = "[private key left out]"

type Lines struct {
	Out           []string
	left          int
	full          bool
	grace, strict bool
	cut           string
	hexNext       bool
	width         int
	indent        string
	anyIndent     bool
	behind        bool
}

func (k *Lines) Add(line string) {
	cut := k.cut
	k.cut = ""
	if k.width > 0 && k.wrapped(line) {
		return
	}
	if k.left > 0 && k.takes(line) {
		return
	}
	k.left = 0
	named := strings.Contains(line, keyName)
	switch {
	case named && keyOpens.MatchString(line), joinsMarker(cut, line):
		if !named || !privateKeyEnd.MatchString(line) {
			k.left, k.full, k.grace = maxKeyLines, false, true
		}
		k.Out = append(k.Out, KeyLeftOut)
	case named && privateKeyEnd.MatchString(line) && !privateKey.MatchString(line):
		k.takeBack()
	default:
		redacted := Line(line)
		if k.hexNext {
			redacted = hexKey.ReplaceAllString(redacted, Mark)
		}
		k.hexNext = strings.Contains(fold(line), "certificate key:") && certificateKeyNext.MatchString(line)
		k.Out = append(k.Out, redacted)
		k.cut = markerStart(line)
		if !holdsKey(line) {
			return
		}
		if m := wrapStart.FindStringSubmatch(line); len(m) > 0 && holdsKey(m[3]) {
			k.width, k.indent, k.anyIndent = len(m[3]), m[1], m[2] != ""
			k.behind = m[2] != ""
		}
	}
}

func (k *Lines) wrapped(line string) bool {
	m := wrapNext.FindStringSubmatch(line)
	if len(m) == 0 || !k.anyIndent && m[1] != k.indent {
		return k.wrappedBehind(line)
	}
	k.indent, k.anyIndent = m[1], false
	if len(m[2]) < k.width || strings.HasSuffix(m[2], "=") {
		k.width = 0
	}
	return true
}

func (k *Lines) wrappedBehind(line string) bool {
	m := wrapBehind.FindStringSubmatch(line)
	full := k.behind && len(m) > 0 && len(m[1]) == k.width
	last := k.behind && !full && len(m) > 0 && len(m[1]) < k.width && keyShort.MatchString(line)
	if !full {
		k.width = 0
	}
	return full || last
}

func markerStart(line string) string {
	line = strings.TrimSuffix(line, "\r")
	run := line[len(strings.TrimRight(line, "ABCDEFGHIJKLMNOPQRSTUVWXYZ -")):]
	if i := strings.IndexByte(run, '-'); i >= 0 {
		return run[i:]
	}
	return ""
}

const prefixReach, markerReach = 256, 64

func joinsMarker(cut, line string) bool {
	if cut == "" || !strings.Contains(line, "-") {
		return false
	}
	cut = cut[max(0, len(cut)-markerReach):]
	for i := range min(len(line), prefixReach) {
		m := privateKey.FindStringIndex(cut + line[i:min(len(line), i+markerReach)])
		if len(m) > 0 && m[0] < len(cut) && keyAfter.MatchString(line[i+m[1]-len(cut):]) {
			return true
		}
	}
	return false
}

func holdsKey(run string) bool { return holds(run, encodedKeys) }

func (k *Lines) takes(line string) bool {
	full := keyWrapped.MatchString(line)
	strict := k.strict
	k.strict = false
	switch {
	case privateKeyEnd.MatchString(line):
		k.left = 0
	case keyOpens.MatchString(line):
		k.left, k.full, k.grace = maxKeyLines, false, true
	case strict && !full && !keyHeader.MatchString(line):
		return false
	case full, keyAlone.MatchString(line), keyHeader.MatchString(line), k.full && keyShort.MatchString(line):
		k.left, k.full, k.grace = k.left-1, full, keyHeader.MatchString(line)
	case k.grace:
		k.left, k.grace, k.strict = k.left-1, false, true
		k.Out = append(k.Out, Line(line))
	default:
		return false
	}
	return true
}

func (k *Lines) takeBack() {
	kept := len(k.Out)
	for body := keyLast; kept > 0 && body.MatchString(k.Out[kept-1]); body = keyBody {
		kept--
	}
	k.Out = append(k.Out[:kept], KeyLeftOut)
}

func Text(s string) string {
	var k Lines
	for l := range strings.SplitSeq(s, "\n") {
		k.Add(l)
	}
	return strings.Join(k.Out, "\n")
}

var secretKeys = []string{
	password, "passwd", "passphrase", "secret", "token", "privatekey", "apikey", "credential", "talosconfig",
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
			if s, ok := val.(string); ok && secretKey(k) && s != "" && !counted(strings.ToLower(k), s) {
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
