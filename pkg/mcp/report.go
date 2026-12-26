package mcp

import (
	"net/url"
	"regexp"
	"slices"

	"github.com/kubehenge/kubehenge/pkg/assist"
	"github.com/kubehenge/kubehenge/pkg/diagnose"
)

const (
	securityURL = "https://github.com/kubehenge/kubehenge/security/advisories/new"
	reportHint  = "Ask the person first. Never file it yourself. Report a security fault privately."
	unknown     = "unknown"
)

var (
	codeShape    = regexp.MustCompile(`^[a-z][a-z0-9_]{0,39}$`)
	versionShape = regexp.MustCompile(`^(?:dev|v?\d[\w.+~-]{0,30})$`)
)

// Problem is what a bug report link is made from. It has no free text.
type Problem struct {
	Code, Kubehenge, Proxmox, Action, Distribution string
}

// BugReport is what an assistant is given to report a fault in Kubehenge.
type BugReport struct {
	URL         string `json:"url"`
	SecurityURL string `json:"security_url"`
	Hint        string `json:"hint"`
}

// Report is the bug form prefilled. A value of another shape than its own is not passed on.
func (p *Problem) Report() BugReport {
	action := unknown
	if slices.ContainsFunc(assist.Actions, func(a assist.Action) bool { return a.Name == p.Action }) {
		action = p.Action
	}
	q := url.Values{}
	q.Set("template", "bug.yml")
	q.Set("what", "Code: "+only(codeShape, p.Code)+"\nAction: "+action)
	q.Set("kubehenge", only(versionShape, p.Kubehenge))
	q.Set("proxmox", only(versionShape, p.Proxmox))
	q.Set(argDistribution, diagnose.DistributionOption(p.Distribution))
	return BugReport{URL: diagnose.IssueURL + "?" + q.Encode(), SecurityURL: securityURL, Hint: reportHint}
}

func only(shape *regexp.Regexp, value string) string {
	if shape.MatchString(value) {
		return value
	}
	return unknown
}
