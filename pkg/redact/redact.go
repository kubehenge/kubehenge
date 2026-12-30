// Package redact takes secrets out of what Kubehenge hands out for someone to read: log lines, a
// node's boot log, and the objects of a support bundle.
package redact

import (
	"encoding/base64"
	"regexp"
	"slices"
	"strings"
)

// Mark stands where a secret was.
const Mark = "[REDACTED]"

// What names a secret in a key of a line.
const secretWords = `password|passwd|passphrase|_pass\b|secret|token|apikey|api_key|privatekey|private_key|certificatekey|certificate_key|certificate-key`

const (
	privateKeyMarker = `-{5}BEGIN [A-Z ]*PRIVATE KEY(?: BLOCK)?-{5}`
	// What follows a marker that has a key with it.
	keyFollows = `(?:\s*$|\\r|\\n|\s*[A-Za-z0-9+/=]{16,})`
)

var (
	// A key that names a secret, followed by its value: in JSON, YAML, a flag or key=value. The value
	// may be quoted, or quoted inside a quoted message.
	keyed = regexp.MustCompile(`(?i)("?[a-z0-9_.-]*(?:` + secretWords + `)[a-z0-9_.-]*(?:\\?")?\s*[:=]\s*)("(?:[^"\\]|\\.)*"|'[^']*'|\\"(?:[^"\\]|\\[^"])*|[^\s"]+)`)
	// A flag that takes a secret as its next argument, as kubeadm join and k3s print theirs.
	flagged = regexp.MustCompile(`(?i)(--[a-z0-9-]*(?:token|password|passphrase|secret-key|certificate-key)\s+|\b(?:k3s|rke2)\s+(?:agent|server)\b.*?\s-t\s+)(\S+)`)
	bearer  = regexp.MustCompile(`(?i)(bearer\s+)([a-z0-9._~+/=:-]+)`)
	// A kubeadm bootstrap token, wherever it stands.
	bootstrapToken = regexp.MustCompile(`\b[a-z0-9]{6}\.[a-z0-9]{16}\b`)
	privateKey     = regexp.MustCompile(privateKeyMarker)
	privateKeyEnd  = regexp.MustCompile(`-{5}END [A-Z ]*PRIVATE KEY(?: BLOCK)?-{5}`)
	// A marker that ends its line, or an escaped one, has the key's lines after it.
	keyOpens = regexp.MustCompile(privateKeyMarker + `(?:\s*$|\\r|\\n)`)
	// A marker with a key's text after it, which a sentence that quotes the marker has not.
	keyHeld = regexp.MustCompile(privateKeyMarker + keyFollows)
	// The same, right after a marker found by itself.
	keyAfter = regexp.MustCompile(`^` + keyFollows)
	// The last line of a key's body, which can be short, and the ones before it.
	keyLast = regexp.MustCompile(`(?:^|\s)[A-Za-z0-9+/]+={0,2}\s*$`)
	keyBody = regexp.MustCompile(`(?:^|\s)[A-Za-z0-9+/]{16,}={0,2}\s*$`)
	// What else an open key's line can be: a body line, also as a list or a quoted text holds it,
	// the short last one, a header, a blank line or PGP's checksum.
	keyWrapped = regexp.MustCompile(`(?:^|[\s"'|:=>\]])[A-Za-z0-9+/]{16,}={0,2}(?:\\[rn])*["',]*\s*$`)
	keyAlone   = regexp.MustCompile(`^\s*["']?[A-Za-z0-9+/]+={0,2}(?:\\[rn])*["',]*\s*$`)
	keyShort   = regexp.MustCompile(`[\s"'|:>\]](?:[A-Za-z0-9+/]*[0-9+/][A-Za-z0-9+/]*={0,2}|[A-Za-z0-9+/]+={1,2})(?:\\[rn])*["',]*\s*$`)
	keyHeader  = regexp.MustCompile(`^\s*$|(?:^|\s)(?:Proc-Type|DEK-Info|Version|Comment|Charset|Hash|MessageID): |(?:^|\s)=[A-Za-z0-9+/]{4}\s*$`)
	// kubeadm prints its certificate key on the line after the one that says so.
	certificateKeyNext = regexp.MustCompile(`(?i)certificate key:\s*$`)
	hexKey             = regexp.MustCompile(`\b[0-9a-f]{64}\b`)
	// A PEM block in base64, as kubeconfigs and Secrets hold them.
	encodedPEM = regexp.MustCompile(`LS0tLS1CRUdJTi[A-Za-z0-9+/]*={0,2}`)
	base64Run  = regexp.MustCompile(`[A-Za-z0-9+/]{16,}={0,2}`)
	// The first line of base64 that wraps, and a line that carries it on.
	wrapStart = regexp.MustCompile(`^(\s*)((?:.*?[^A-Za-z0-9+/])?)([A-Za-z0-9+/]{16,})\s*$`)
	wrapNext  = regexp.MustCompile(`^(\s*)([A-Za-z0-9+/]+={0,2})\s*$`)
	// One that carries it on behind what a log puts before every line.
	wrapBehind = regexp.MustCompile(`\s([A-Za-z0-9+/]+={0,2})\s*$`)
	// A private key, or a kubeconfig's key, inside a larger text in base64.
	encodedKeys = slices.Concat(inBase64("PRIVATE KEY-----"), inBase64("client-key-data: "))
	// An image's tag, which follows a name such as external-secrets as a value would.
	imageTag = regexp.MustCompile(`^(?:latest|v?\d+\.\d+[\w.-]*(?:@sha256:[0-9a-f]{64})?)[:.]*$`)
	// A Secret's namespace and name.
	namespacedName = regexp.MustCompile(`^[a-z0-9][a-z0-9.-]*/[a-z0-9][a-z0-9.-]*$`)
)

// inBase64 is what a text reads as within base64, wherever in a group of three bytes it starts.
func inBase64(text string) []string {
	// A byte is 8 bits and a character of base64 is 6.
	const perByte, perChar = 8, 6
	found := make([]string, 0, len("abc"))
	for off := range cap(found) {
		whole := base64.RawStdEncoding.EncodeToString(append(make([]byte, off), text...))
		found = append(found, whole[(off*perByte+perChar-1)/perChar:(off+len(text))*perByte/perChar])
	}
	return found
}

// How base64 starts for a PEM block that begins with a certificate.
const encodedCertificate = "LS0tLS1CRUdJTiBDRVJUSUZJQ0FU"

// Words an error message goes on with after "token: " and its like.
var errorWords = []string{"cannot", "context", "failed", "get", "no", "not", "post", "secrets"}

// Secrets that no key above names.
// needs holds the fixed texts, folded, of which a line has one wherever its pattern matches.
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
	// A registry's user and password, in base64.
	{regexp.MustCompile(`(\\?"auth\\?"\s*:\s*\\?")[A-Za-z0-9+/=]{8,}`), "${1}" + Mark, []string{"auth"}},
	{regexp.MustCompile(`(PVEAuthCookie=)[^\s;"]+`), "${1}" + Mark, []string{"pveauthcookie="}},
	// The password, or a token alone, before the host of an address.
	{regexp.MustCompile(`([a-zA-Z][a-zA-Z0-9+.-]*://[^\s/:@"']*:)[^\s/"']+@`), "${1}" + Mark + "@", []string{scheme}},
	{regexp.MustCompile(`(://)[A-Za-z0-9_-]{20,}@`), "${1}" + Mark + "@", []string{scheme}},
	{regexp.MustCompile(`((?i:https?)://)[^\s/:@"'?#\[\\]+@`), "${1}" + Mark + "@", []string{scheme}},
	{regexp.MustCompile(`(\b[\w.-]+:)[^\s@"']+(@tcp\()`), "${1}" + Mark + "${2}", []string{"@tcp("}},
	// A webhook's address is its secret.
	{regexp.MustCompile(`((?:hooks\.slack\.com/services|discord(?:app)?\.com/api/webhooks)/|api\.telegram\.org/bot)[^\s"'?\\]+`), "${1}" + Mark, []string{"hooks.slack.com/services", "discord", "api.telegram.org/bot"}},
	// A signature, key or token in a query, also where JSON escapes the ampersand.
	{regexp.MustCompile(`(?i)((?:[?&]|\\[u]0026)(?:[\w.-]*[_.-])?(?:sig|signature|key|apikey|token|secret|password|passwd|pwd|auth|credential)=)[^&\s"'\\]+`), "${1}" + Mark, []string{"sig=", "signature=", "key=", "token=", "secret=", "password=", "passwd=", "pwd=", "auth=", "credential="}},
	// curl's user and password.
	{regexp.MustCompile(`(\bcurl\b.*?\s(?:-u\s*|--user[=\s]+)["']?[^\s:"']+:)[^\s"']+`), "${1}" + Mark, []string{"curl"}},
	// A password piped into a login.
	{regexp.MustCompile(`(\b(?:echo|printf)\s+(?:-[neE]+\s+|'%s'\s+|"%s"\s+)?)(?:"[^"]*"|'[^']*'|[^\s|"']+)(\s*\|.*--password-stdin)`), "${1}" + Mark + "${2}", []string{"--password-stdin"}},
	// netrc's password, on its entry's line or on its own.
	{regexp.MustCompile(`(\b(?:login|machine)\s+\S+\s+password\s+)\S+`), "${1}" + Mark, []string{password}},
	{regexp.MustCompile(`^(\s*password\s+)[^\s:=]+\s*$`), "${1}" + Mark, []string{password}},
	// containerd's registry login, in base64.
	{regexp.MustCompile(`(\bauth\s*=\s*\\?["'])[A-Za-z0-9+/=]{8,}`), "${1}" + Mark, []string{"auth"}},
	// A leading slash is a shell's working directory.
	{regexp.MustCompile(`(?i)((?:^|[\s"'{,;])pwd\s*:\s*["']?)[^\s"'/$,}\[][^\s"',}]*`), "${1}" + Mark, []string{"pwd"}},
	// Tokens known by their shape: JWTs, GitHub, GitLab, AWS, Slack, API keys, k3s and age.
	{regexp.MustCompile(`\beyJ[\w-]+\.eyJ[\w-]+\.[\w-]*`), Mark, []string{"eyj"}},
	{regexp.MustCompile(`\b(?:gh[pousr]_[A-Za-z0-9]{36,}|github_pat_\w{22,}|glpat-[\w-]{20,}|AKIA[0-9A-Z]{16}|xox[abprs]-[\w-]{10,}|sk-[\w-]{20,})`), Mark, []string{"ghp_", "gho_", "ghu_", "ghs_", "ghr_", "github_pat_", "glpat-", "akia", "xox", "sk-"}},
	{regexp.MustCompile(`\bK10[0-9a-f]{64}::[\w.:-]+|\bAGE-SECRET-KEY-1[0-9A-Z]{58}`), Mark, []string{"k10", "age-secret-key-1"}},
}

// Fixed texts that several patterns need.
const scheme, password = "://", "password"

// The fixed texts the patterns for a key and for a flag need.
var (
	keyedNeeds   = strings.Split(strings.ReplaceAll(secretWords, `\b`, ""), "|")
	flaggedNeeds = []string{"token", password, "passphrase", "secret-key", "certificate-key", "k3s", "rke2"}
)

// Every private key's marker holds it.
const keyName = "PRIVATE KEY"

// fold is s as a pattern that ignores case reads it.
func fold(s string) string { return strings.ReplaceAll(strings.ToLower(s), "ſ", "s") }

func holds(s string, texts []string) bool {
	return slices.ContainsFunc(texts, func(text string) bool { return strings.Contains(s, text) })
}

// What a setting under a secret's key holds that is no secret: a switch or a duration.
var harmless = regexp.MustCompile(`(?i)^(?:true|false|enabled|disabled|none|(?:\d+(?:\.\d+)?(?:ms|s|m|h|d))+)$`)

var digits = regexp.MustCompile(`^\d+$`)

// counted tells whether a number under a key is an amount, such as maxTokens or expirationSeconds.
func counted(name, value string) bool {
	return digits.MatchString(value) && slices.ContainsFunc([]string{"tokens", "secrets", "seconds", "length", "count"},
		func(s string) bool { return strings.HasSuffix(name, s) })
}

// The user part of an address, where no password follows it.
var userOnly = regexp.MustCompile(`([a-zA-Z][a-zA-Z0-9+.-]*://)([^\s/:@"'?#\[]+)@`)

// Field is a setting's value as it may be shown, by the key it stands under.
func Field(key, value string) string {
	name := strings.ToLower(key)
	if value != "" && secretKey(key) && !harmless.MatchString(value) && !counted(name, value) && !strings.HasSuffix(name, "ttl") && !strings.HasSuffix(name, "expiration") {
		return Mark
	}
	return Text(userOnly.ReplaceAllStringFunc(value, func(m string) string {
		parts := userOnly.FindStringSubmatch(m)
		// git's fixed user is no token.
		if parts[2] == "git" {
			return m
		}
		return parts[1] + Mark + "@"
	}))
}

// Line takes the secrets out of one line of a log.
func Line(s string) string {
	if strings.Contains(s, keyName) && (keyHeld.MatchString(s) || privateKey.MatchString(s) && privateKeyEnd.MatchString(s)) {
		return Mark
	}
	// A replacement only puts Mark between parts of the line, so it adds none of the texts.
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

// encodedValue keeps a certificate, unless a private key follows it in the same text.
func encodedValue(m string) string {
	if !strings.HasPrefix(m, encodedCertificate) {
		return Mark
	}
	// What decodes before an error is still looked through.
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

// readable tells whether what follows a key is no secret: a reference, a setting, a source
// position, the next word of an error, or a value already taken out.
func readable(before, quote, value string) bool {
	name := strings.ToLower(strings.NewReplacer("_", "", "-", "").Replace(strings.Trim(before, `"'\=: `+"\t")))
	word := strings.ToLower(strings.TrimRight(value, ":."))
	switch {
	// Brackets open an object or a list.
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

// bearerValue leaves a word, as in "invalid bearer token".
func bearerValue(m string) string {
	parts := bearer.FindStringSubmatch(m)
	token := strings.TrimRight(parts[2], ".:")
	if len(token) < shortestToken && !strings.ContainsAny(token, ".0123456789") {
		return m
	}
	return parts[1] + Mark
}

// shortestToken is the length from which letters alone are taken for a token.
const shortestToken = 20

// maxKeyLines is how far a private key without an end is taken out. A PEM key is shorter.
const maxKeyLines = 256

// KeyLeftOut stands where a private key's lines were.
const KeyLeftOut = "[private key left out]"

// Lines redacts a log one line after another, and takes a private key's lines out with them.
type Lines struct {
	Out []string
	// left is how many more lines the open key may take.
	left int
	// full is set when the line before was a full line of the key's body.
	full bool
	// grace is set after a key's marker or header: the line after may be an empty one behind a log's
	// prefix, so it does not close the key.
	grace, strict bool
	// cut is the end of the line before, where it may hold the start of a marker.
	cut string
	// hexNext is set when the line before announced a certificate key.
	hexNext bool
	// width is the length of a line of the wrapped base64 that holds a key, zero outside one.
	width int
	// indent is what its lines start with, not yet known while anyIndent is set.
	indent    string
	anyIndent bool
	// behind is set when the block started behind a prefix.
	behind bool
}

// Add redacts the next line.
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

// wrapped tells whether the line carries on the base64 that holds a key.
func (k *Lines) wrapped(line string) bool {
	m := wrapNext.FindStringSubmatch(line)
	if len(m) == 0 || !k.anyIndent && m[1] != k.indent {
		return k.wrappedBehind(line)
	}
	k.indent, k.anyIndent = m[1], false
	// A shorter line, or padding, ends the block.
	if len(m[2]) < k.width || strings.HasSuffix(m[2], "=") {
		k.width = 0
	}
	return true
}

// wrappedBehind is wrapped for a log that puts a prefix before every line. Only a full line, or a
// last one that no word looks like, is taken, so the line after the block stays.
func (k *Lines) wrappedBehind(line string) bool {
	m := wrapBehind.FindStringSubmatch(line)
	full := k.behind && len(m) > 0 && len(m[1]) == k.width
	last := k.behind && !full && len(m) > 0 && len(m[1]) < k.width && keyShort.MatchString(line)
	if !full {
		k.width = 0
	}
	return full || last
}

// markerStart is the end of a line that a marker may be cut off in: from the first dash of its last
// run of capitals, spaces and dashes.
func markerStart(line string) string {
	line = strings.TrimSuffix(line, "\r")
	run := line[len(strings.TrimRight(line, "ABCDEFGHIJKLMNOPQRSTUVWXYZ -")):]
	if i := strings.IndexByte(run, '-'); i >= 0 {
		return run[i:]
	}
	return ""
}

// How far into a line a log's prefix may end, and more than a marker's length.
const prefixReach, markerReach = 256, 64

// joinsMarker tells whether the line finishes a key's marker that the line before started, with or
// without a log's prefix before the rest.
func joinsMarker(cut, line string) bool {
	if cut == "" || !strings.Contains(line, "-") {
		return false
	}
	// Both ends are bounded, so a long line costs no more than its length.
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

// takes tells whether the line belongs to the open key.
func (k *Lines) takes(line string) bool {
	full := keyWrapped.MatchString(line)
	strict := k.strict
	k.strict = false
	switch {
	case privateKeyEnd.MatchString(line):
		k.left = 0
	case keyOpens.MatchString(line):
		k.left, k.full, k.grace = maxKeyLines, false, true
	// Past the line grace let through, only what is surely the key's goes.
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

// takeBack handles a key whose start was cut off: what stands before its end goes too.
func (k *Lines) takeBack() {
	kept := len(k.Out)
	for body := keyLast; kept > 0 && body.MatchString(k.Out[kept-1]); body = keyBody {
		kept--
	}
	k.Out = append(k.Out[:kept], KeyLeftOut)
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
	password, "passwd", "passphrase", "secret", "token", "privatekey", "apikey", "credential", "talosconfig",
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
