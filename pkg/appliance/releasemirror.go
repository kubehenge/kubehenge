package appliance

import (
	"time"

	"github.com/kubehenge/kubehenge/pkg/provisioner"
)

type ReleaseMirror struct {
	URL      string `json:"url,omitempty"`
	CABundle string `json:"caBundle,omitempty"`
}

func (m *ReleaseMirror) Mirror() provisioner.ReleaseMirror {
	if m == nil {
		return provisioner.ReleaseMirror{}
	}
	return provisioner.ReleaseMirror{URL: m.URL, CABundle: m.CABundle}
}

func (m *ReleaseMirror) check(p *problems, now time.Time) {
	if err := m.Mirror().Check(now); err != nil {
		p.addf("Release mirror: %s", err)
	}
}

func moduleReleaseMirror(m *ReleaseMirror) map[string]any {
	mirror := m.Mirror()
	return map[string]any{"url": mirror.URL, moduleCABundle: mirror.CABundle}
}
