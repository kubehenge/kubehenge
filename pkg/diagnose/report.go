package diagnose

import (
	"fmt"
	"net/url"
	"strings"
)

// Outcome is the answer to a request to report a problem: the cause Kubehenge found, which is the
// answer in place of a report, or else the address of the bug form prefilled. Kubehenge sends
// nothing itself.
type Outcome struct {
	Cause *Cause `json:"cause,omitempty"`
	URL   string `json:"url,omitempty"`
}

// Cause is a known cause of a failure, with its fix.
type Cause struct {
	What string `json:"what"`
	Fix  string `json:"fix"`
}

// Report is what the bug form is prefilled with.
type Report struct {
	Kubehenge, Proxmox, Distribution string
	// Step is the step that failed and Error its error.
	Step, Error string
}

const (
	issueURL = "https://github.com/kubehenge/kubehenge/issues/new"
	// maxURL is under the length GitHub accepts for an address. The error is cut to fit it.
	maxURL = 7000
	// shrinkRatio is how much of the excess one step cuts: an encoded character is up to nine bytes.
	shrinkRatio = 9
	// The distributions the form's dropdown offers, by the distribution's name.
	notWorkload = "not about a workload cluster"
)

var distributionOptions = map[string]string{"kubeadm": "kubeadm", "rke2": "RKE2", "k3s": "k3s", "talos": "Talos"}

// URL is the bug form prefilled through its field ids, shorter than maxURL: the error is cut, never
// the versions.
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
	dist, ok := distributionOptions[strings.ToLower(r.Distribution)]
	if !ok {
		dist = notWorkload
	}
	q := url.Values{}
	q.Set("template", "bug.yml")
	q.Set("what", what.String())
	q.Set("kubehenge", r.Kubehenge)
	q.Set("proxmox", r.Proxmox)
	q.Set("distribution", dist)
	return issueURL + "?" + q.Encode()
}
