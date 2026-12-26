package mcp

import (
	"context"
	"encoding/json"
	"net/http"
	"net/netip"
	"net/url"
	"regexp"
	"slices"
	"strings"

	sdk "github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/kubehenge/kubehenge/pkg/assist"
	"github.com/kubehenge/kubehenge/pkg/diagnose"
	"github.com/kubehenge/kubehenge/pkg/redact"
)

const (
	securityURL = "https://github.com/kubehenge/kubehenge/security/advisories/new"
	reportHint  = "Give the person the link. They check it and file it. A security fault goes to security_url."
	privateHint = "Give the person the link and the text. It is private: never a public issue."
	unknown     = "unknown"

	kindBug      = "bug"
	kindIdea     = "idea"
	kindSecurity = "security"
	// maxLink is what a link to the issue form stays under.
	maxLink = 8000

	removedName    = "<name>"
	removedAddress = "<address>"
)

var (
	codeShape    = regexp.MustCompile(`^[a-z][a-z0-9_]{0,39}$`)
	versionShape = regexp.MustCompile(`^(?:dev|v?\d[\w.+~-]{0,30})$`)

	linkShape    = regexp.MustCompile(`\b[a-zA-Z][\w+.-]*://[^\s"'<>]+`)
	userShape    = regexp.MustCompile(`[\w.+-]+@[\w.-]+\w`)
	macShape     = regexp.MustCompile(`\b(?:[0-9a-fA-F]{2}[:-]){5}[0-9a-fA-F]{2}\b`)
	addressShape = regexp.MustCompile(`[0-9a-fA-F]*[:.][0-9a-fA-F:.]+`)
	hostShape    = regexp.MustCompile(`\b(?:[a-zA-Z0-9-]+\.)+[a-zA-Z]{2,}\b`)
	fileEndings  = []string{"yaml", "yml", "json", "toml", "log", "conf", "md", "sh", "go", "service"}
)

// Problem is what a report link is made from. Text is taken as it is, so it comes scrubbed.
type Problem struct {
	Kind, Text, Code, Kubehenge, Proxmox, Action, Distribution string
}

// BugReport is what an assistant is given to report a fault in Kubehenge or an idea.
type BugReport struct {
	URL         string `json:"url"`
	SecurityURL string `json:"security_url"`
	Text        string `json:"text,omitempty"`
	Hint        string `json:"hint"`
}

// Report is the form prefilled. A value of another shape than its own is not passed on.
func (p *Problem) Report() BugReport {
	if p.Kind == kindSecurity {
		return BugReport{URL: securityURL, SecurityURL: securityURL, Text: p.Text, Hint: privateHint}
	}
	text := []rune(p.Text)
	for {
		link := p.link(string(text))
		if len(link) < maxLink || len(text) == 0 {
			return BugReport{URL: link, SecurityURL: securityURL, Text: string(text), Hint: reportHint}
		}
		text = text[:len(text)*9/10]
	}
}

func (p *Problem) link(text string) string {
	q := url.Values{}
	if p.Kind == kindIdea {
		q.Set("template", "feature.yml")
		q.Set("need", text)
		return diagnose.IssueURL + "?" + q.Encode()
	}
	action := unknown
	if slices.ContainsFunc(assist.Actions, func(a assist.Action) bool { return a.Name == p.Action }) {
		action = p.Action
	}
	what := "Code: " + only(codeShape, p.Code) + "\nAction: " + action
	if text != "" {
		what = text + "\n\n" + what
	}
	q.Set("template", "bug.yml")
	q.Set("what", what)
	q.Set("kubehenge", only(versionShape, p.Kubehenge))
	q.Set("proxmox", only(versionShape, p.Proxmox))
	q.Set(argDistribution, diagnose.DistributionOption(p.Distribution))
	return diagnose.IssueURL + "?" + q.Encode()
}

func only(shape *regexp.Regexp, value string) string {
	if shape.MatchString(value) {
		return value
	}
	return unknown
}

// scrubbed takes secrets, addresses and names out of a text.
func scrubbed(text string, names []string) string {
	text = redact.Text(text)
	text = linkShape.ReplaceAllString(text, removedAddress)
	text = userShape.ReplaceAllString(text, removedName)
	text = macShape.ReplaceAllString(text, removedAddress)
	text = addressShape.ReplaceAllStringFunc(text, func(found string) string {
		address := strings.TrimRight(found, ".:")
		if _, err := netip.ParseAddr(address); err != nil {
			return found
		}
		return removedAddress + found[len(address):]
	})
	text = hostShape.ReplaceAllStringFunc(text, func(found string) string {
		if slices.Contains(fileEndings, found[strings.LastIndex(found, ".")+1:]) {
			return found
		}
		return removedAddress
	})
	slices.SortFunc(names, func(a, b string) int { return len(b) - len(a) })
	for _, name := range names {
		if len(name) > 1 && name != "default" {
			text = regexp.MustCompile(`\b`+regexp.QuoteMeta(name)+`\b`).ReplaceAllString(text, removedName)
		}
	}
	return text
}

// names are those of the clusters, their namespaces and the Proxmox VE nodes, as far as the person
// may see them.
func (s *server) names(ctx context.Context, g *assist.Grant) []string {
	var names []string
	for path, keys := range map[string][]string{"/api/clusters": {"name", "namespace"}, "/api/proxmox/nodes": {"node"}} {
		var list []map[string]any
		if s.fetch(ctx, g, http.MethodGet, path, nil, &list) != nil {
			continue
		}
		for _, item := range list {
			for _, key := range keys {
				names = append(names, asType[string](item[key]))
			}
		}
	}
	return names
}

func reportInput() map[string]any {
	in := inputSchema([]string{"kind", "text", keyCode, "action", argDistribution, "proxmox"})
	if properties, ok := in[keyProperties].(map[string]any); ok {
		properties["kind"] = schema{"type": typeString, keyEnum: []any{kindBug, kindIdea, kindSecurity}}
		properties["text"] = described(text(), "What happened, or what is wanted")
	}
	return in
}

func (s *server) reportProblem(ctx context.Context, g *assist.Grant, args arguments) *sdk.CallToolResult {
	problem := Problem{
		Kind: args.text("kind"), Code: args.text(keyCode), Kubehenge: s.Version, Proxmox: args.text("proxmox"),
		Action: args.text("action"), Distribution: args.text(argDistribution),
	}
	if said := args.text("text"); said != "" {
		problem.Text = scrubbed(said, s.names(ctx, g))
	}
	raw, err := json.Marshal(problem.Report())
	if err != nil {
		return failed(codeFailed, "The link cannot be made", nextRetry)
	}
	return answered(raw)
}
