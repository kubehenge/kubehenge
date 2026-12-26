// Package mcp is what AI assistants are given of Kubehenge.
package mcp

import (
	"regexp"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/kubehenge/kubehenge/pkg/redact"
)

const (
	// maxRead is how much of a text is read, its newest end.
	maxRead   = 1 << 20
	maxLine   = 2000
	maxOutput = 16 << 10
)

// ClusterOutput is text a workload can write. The field's name marks it in every answer.
type ClusterOutput struct {
	Text         string `json:"cluster_output,omitempty"`
	LinesLeftOut int    `json:"lines_left_out,omitempty"`
}

var ansi = regexp.MustCompile(`\x1b\[[\x30-\x3f]*[\x20-\x2f]*[\x40-\x7e]`)

// Untrusted redacts and caps text a workload can write. The newest lines are kept.
func Untrusted(text string) ClusterOutput {
	var out ClusterOutput
	if cut := len(text) - maxRead; cut > 0 {
		// Only whole lines: half a line can hold a value without the key that names it.
		next := strings.IndexByte(text[cut-1:], '\n')
		if next < 0 {
			return ClusterOutput{LinesLeftOut: strings.Count(text, "\n") + 1}
		}
		out.LinesLeftOut = strings.Count(text[:cut+next], "\n")
		text = text[cut+next:]
	}
	if text = strings.TrimSuffix(text, "\n"); text == "" {
		return out
	}
	text = plain(text)
	redacted := redact.Text(text)
	lines := strings.Split(redacted, "\n")
	first, size := len(lines), 0
	for first > 0 {
		line := short(lines[first-1])
		if size+len(line)+1 > maxOutput {
			break
		}
		first--
		lines[first] = line
		size += len(line) + 1
	}
	// A private key's lines are gone from the redacted text, and count as left out.
	out.LinesLeftOut += strings.Count(text, "\n") - strings.Count(redacted, "\n") + first
	out.Text = strings.Join(lines[first:], "\n")
	return out
}

// plain is a text as valid UTF-8 without what hides text: escape sequences and invisible characters.
func plain(text string) string {
	text = ansi.ReplaceAllString(strings.ToValidUTF8(text, string(utf8.RuneError)), "")
	return strings.Map(func(r rune) rune {
		if r != '\n' && r != '\t' && (unicode.IsControl(r) || unicode.Is(unicode.Cf, r)) {
			return -1
		}
		return r
	}, text)
}

func short(line string) string {
	if len(line) <= maxLine {
		return line
	}
	return strings.ToValidUTF8(line[:maxLine], "") + "…"
}
