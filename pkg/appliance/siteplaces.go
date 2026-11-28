package appliance

import (
	"crypto/sha256"
	"encoding/hex"
)

// The states a place the Site CA reaches can be in.
const (
	SiteInUse   = "In use"
	SiteNextRun = "From the next apply"
)

// SitePlace says where the saved Site CA is in force: the appliance, the management cluster's nodes,
// or the workload clusters, and whether it is yet.
type SitePlace struct {
	Place string `json:"place"`
	State string `json:"state"`
}

// siteTrustDigest names the authority an apply gave the nodes, without keeping the certificates a
// second time. It is never empty, so that an apply without a Site CA is told from a record that
// predates it.
func siteTrustDigest(s *Settings) string {
	sum := sha256.Sum256([]byte(s.siteTrust()))
	return hex.EncodeToString(sum[:])
}

// SitePlaces tells where the saved Site CA is in force, from the saved settings and what the last
// apply ran. Nil without a Site CA. The management nodes are left out where no apply recorded what it
// gave them.
func (a *Appliance) SitePlaces() []SitePlace {
	saved := a.SavedSettings()
	if saved == nil || saved.SiteCA == "" {
		return nil
	}
	// The appliance's own downloads read the saved settings, which a run writes before it applies.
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

// SiteFault is the line that names the management node a failed run found refusing a host's
// certificate, or empty. A run that goes through clears it.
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
