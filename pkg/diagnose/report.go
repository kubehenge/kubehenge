package diagnose

import (
	"fmt"
	"net/url"
	"strings"
)

type Outcome struct {
	Cause *Cause `json:"cause,omitempty"`
	URL   string `json:"url,omitempty"`
}

type Cause struct {
	What string `json:"what"`
	Fix  string `json:"fix"`
}

type Report struct {
	Kubehenge, Proxmox, Distribution string
	Step, Error                      string
}

const (
	IssueURL    = "https://github.com/kubehenge/kubehenge/issues/new"
	maxURL      = 7000
	shrinkRatio = 9
	notWorkload = "not about a workload cluster"
)

var distributionOptions = map[string]string{"kubeadm": "kubeadm", "rke2": "RKE2", "k3s": "k3s", "talos": "Talos"}

func (r *Report) URL() string {
	full := []rune(r.Error)
	n := len(full)
	for {
		cut := *r
		cut.Error = string(full[:n])
		if n < len(full) {
			cut.Error += "…"
		}
		u := cut.build()
		if len(u) <= maxURL || n == 0 {
			return u
		}
		n = max(0, n-max(1, (len(u)-maxURL)/shrinkRatio))
	}
}

func (r *Report) build() string {
	var what strings.Builder
	fmt.Fprintf(&what, "Failed step: %s\n\nError:\n```\n%s\n```\n\n", r.Step, r.Error)
	what.WriteString("The support bundle is attached.")
	q := url.Values{}
	q.Set("template", "bug.yml")
	q.Set("what", what.String())
	q.Set("kubehenge", r.Kubehenge)
	q.Set("proxmox", r.Proxmox)
	q.Set("distribution", DistributionOption(r.Distribution))
	return IssueURL + "?" + q.Encode()
}

func DistributionOption(name string) string {
	if option, ok := distributionOptions[strings.ToLower(name)]; ok {
		return option
	}
	return notWorkload
}
