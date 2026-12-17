package appliance

import (
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/kubehenge/kubehenge/pkg/provisioner"
)

func (s *Settings) checkSiteDefaults(p *problems, now time.Time) {
	if s.SiteCA != "" {
		plain, err := provisioner.NormaliseCertificateBundle(s.SiteCA)
		if err == nil {
			err = provisioner.CheckCertificateBundle(plain, now)
		}
		if err != nil {
			p.addf("Site CA: the authority %s", err)
		} else {
			s.SiteCA = plain
		}
	}
	if s.TimeZone != "" {
		if err := provisioner.CheckTimeZone(s.TimeZone); err != nil {
			p.addf("Time zone: %s", err)
		}
	}
	if s.WorkloadVMIDRange != nil {
		if err := s.WorkloadVMIDRange.Check(); err != nil {
			p.addf("%s", err)
		}
	}
}

func (s *Settings) ValidateSiteDefaults() error {
	var p problems
	s.checkSiteDefaults(&p, time.Now())
	return p.err()
}

func (s *Settings) EffectiveReleaseMirror() provisioner.ReleaseMirror {
	return s.ReleaseMirror.Mirror().WithSiteCA(s.siteTrust())
}

func (a *Appliance) SiteCA() string {
	if saved := a.SavedSettings(); saved != nil {
		return saved.siteTrust()
	}
	return ""
}

func (s *Settings) OutboundCA() string {
	var parts []string
	if trust := s.siteTrust(); trust != "" {
		parts = append(parts, trust)
	}
	if s.Proxy.Enabled() && s.Proxy.CABundle != "" {
		parts = append(parts, s.Proxy.trust())
	}
	return strings.Join(parts, "\n")
}

func trustSiteCA(t *http.Transport, siteCA string) error {
	if err := (provisioner.ReleaseMirror{CABundle: siteCA}).Trust(t); err != nil {
		return fmt.Errorf("trusting the site CA: %w", err)
	}
	return nil
}
