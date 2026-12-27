package mcp

import (
	"context"
	"encoding/json"
	"net/http"
	"net/netip"
	"net/url"
	"regexp"
	"slices"
	"sort"
	"strconv"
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

	namesKeptHint = "Names of clusters, namespaces and nodes could not all be removed. " +
		"The person checks the text and the link for them before filing."

	kindBug      = "bug"
	kindIdea     = "idea"
	kindSecurity = "security"
	// maxLink is what a link to the issue form stays under.
	maxLink = 8000

	linesLeftOut   = "[older lines left out]"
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
	// Domains of public projects, which say nothing about whose cluster it is.
	publicDomains = []string{"k8s.io", "kubernetes.io", "x-k8s.io", "talos.dev", "cilium.io", "cattle.io", "kubehenge.dev", "ghcr.io", "docker.io", "quay.io"}
	// A Kubernetes type in an error, such as v1beta1.Machine or corev1.Secret.
	typeShape = regexp.MustCompile(`^(?:[a-z]*v\d+(?:(?:alpha|beta)\d+)?)\.[A-Z]\w*$`)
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
	cut := sort.Search(len(text), func(cut int) bool { return len(p.link(shortened(text, len(text)-cut))) < maxLink })
	fitted := shortened(text, len(text)-cut)
	return BugReport{URL: p.link(fitted), SecurityURL: securityURL, Text: fitted, Hint: reportHint}
}

// shortened keeps about so many characters of a text: its start, which says what failed, and its
// end, where the last log lines usually hold the cause. Whole lines go from between them.
func shortened(text []rune, keep int) string {
	if keep >= len(text) {
		return string(text)
	}
	start, end := string(text[:keep/4]), string(text[len(text)-(keep-keep/4):])
	if i := strings.LastIndexByte(start, '\n'); i > 0 {
		start = start[:i]
	}
	if _, whole, found := strings.Cut(end, "\n"); found && whole != "" {
		end = whole
	}
	return start + "\n" + linesLeftOut + "\n" + end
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
	text = linkShape.ReplaceAllStringFunc(text, scrubbedLink)
	text = userShape.ReplaceAllStringFunc(text, func(found string) string {
		// An image's digest.
		if strings.HasSuffix(found, "@sha256") {
			return found
		}
		return removedName
	})
	text = macShape.ReplaceAllString(text, removedAddress)
	text = addressShape.ReplaceAllStringFunc(text, func(found string) string {
		address := strings.TrimRight(found, ".:")
		if _, err := netip.ParseAddr(address); err == nil {
			return removedAddress + found[len(address):]
		}
		if ap, err := netip.ParseAddrPort(address); err == nil {
			return removedAddress + ":" + strconv.Itoa(int(ap.Port())) + found[len(address):]
		}
		return found
	})
	text = hostShape.ReplaceAllStringFunc(text, func(found string) string {
		public := slices.ContainsFunc(publicDomains, func(domain string) bool {
			return found == domain || strings.HasSuffix(found, "."+domain)
		})
		if public || typeShape.MatchString(found) || slices.Contains(fileEndings, found[strings.LastIndex(found, ".")+1:]) {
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

// scrubbedLink takes a link out, but keeps which call of the Proxmox VE API it was.
func scrubbedLink(link string) string {
	if _, path, found := strings.Cut(link, "/api2/"); found {
		path, _, _ = strings.Cut(path, "?")
		return removedAddress + "/api2/" + path
	}
	return removedAddress
}

// names are those of the clusters, their namespaces and the Proxmox VE nodes, as far as the person
// may see them, and whether all could be read.
func (s *server) names(ctx context.Context, g *assist.Grant) ([]string, bool) {
	var names []string
	all := true
	for path, keys := range map[string][]string{"/api/clusters": {"name", "namespace"}, routeNodes: {"node"}} {
		var list []map[string]any
		if s.fetch(ctx, g, http.MethodGet, path, nil, &list) != nil {
			all = false
			continue
		}
		for _, item := range list {
			for _, key := range keys {
				names = append(names, asType[string](item[key]))
			}
		}
	}
	return names, all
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
	all := true
	if said := args.text("text"); said != "" {
		var names []string
		names, all = s.names(ctx, g)
		problem.Text = scrubbed(said, names)
	}
	report := problem.Report()
	if !all {
		report.Hint += " " + namesKeptHint
	}
	raw, err := json.Marshal(report)
	if err != nil {
		return failed(codeFailed, "The link cannot be made", nextRetry)
	}
	return answered(raw)
}
