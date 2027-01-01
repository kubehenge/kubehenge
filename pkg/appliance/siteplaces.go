package appliance

import (
	"crypto/sha256"
	"encoding/hex"
)

const (
	SiteInUse   = "In use"
	SiteNextRun = "From the next apply"
)

type SitePlace struct {
	Place string `json:"place"`
	State string `json:"state"`
}

func siteTrustDigest(s *Settings) string {
	sum := sha256.Sum256([]byte(s.siteTrust()))
	return hex.EncodeToString(sum[:])
}

func (a *Appliance) SitePlaces() []SitePlace {
	saved := a.SavedSettings()
	if saved == nil || saved.SiteCA == "" {
		return nil
	}
	places := []SitePlace{{Place: "Appliance", State: SiteInUse}}
	if applied := a.LastApplied(); applied != nil && applied.SiteTrust != "" {
		state := SiteNextRun
		if applied.SiteTrust == siteTrustDigest(saved) {
			state = SiteInUse
		}
		places = append(places, SitePlace{Place: "Management nodes", State: state})
	}
	return places
}

func (a *Appliance) SiteFault() string {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.siteFault
}

func (a *Appliance) setSiteFault(line string) {
	a.mu.Lock()
	a.siteFault = line
	a.mu.Unlock()
}
