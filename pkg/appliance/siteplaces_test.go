package appliance

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"testing"
)

func TestSitePlacesTellWhereTheSavedSiteCAIsInForce(t *testing.T) {
	t.Parallel()
	const pem = "-----BEGIN CERTIFICATE-----\nAAAA\n-----END CERTIFICATE-----\n"
	saved := &Settings{SiteCA: pem}
	for name, tc := range map[string]struct {
		saved   *Settings
		applied *Applied
		want    []SitePlace
	}{
		"no settings":                     {nil, nil, nil},
		"no Site CA":                      {&Settings{}, &Applied{SiteTrust: siteTrustDigest(&Settings{})}, nil},
		"before any apply":                {saved, nil, []SitePlace{{"Appliance", SiteInUse}}},
		"a record from before the digest": {saved, &Applied{Release: "0.1.0"}, []SitePlace{{"Appliance", SiteInUse}}},
		"applied":                         {saved, &Applied{SiteTrust: siteTrustDigest(saved)}, []SitePlace{{"Appliance", SiteInUse}, {"Management nodes", SiteInUse}}},
		"applied without it":              {saved, &Applied{SiteTrust: siteTrustDigest(&Settings{})}, []SitePlace{{"Appliance", SiteInUse}, {"Management nodes", SiteNextRun}}},
	} {
		a := &Appliance{Dir: t.TempDir()}
		if err := os.MkdirAll(a.workdir(), privateDir); err != nil {
			t.Fatal(err)
		}
		for file, v := range map[string]any{"settings.json": tc.saved, "applied.json": tc.applied} {
			if v == nil || file == "settings.json" && tc.saved == nil || file == "applied.json" && tc.applied == nil {
				continue
			}
			raw, err := json.Marshal(v)
			if err != nil {
				t.Fatal(err)
			}
			if err = os.WriteFile(filepath.Join(a.workdir(), file), raw, privateFile); err != nil {
				t.Fatal(err)
			}
		}
		if got := a.SitePlaces(); !slices.Equal(got, tc.want) {
			t.Errorf("%s: places %v, want %v", name, got, tc.want)
		}
	}
}

func TestApplyRecordsTheSiteTrustItGave(t *testing.T) {
	t.Parallel()
	a, ready := newAppliance(t)
	s := settings("pve1")
	if err := a.Apply(s, nil, "correct horse battery staple", ticket(), func(_ context.Context, k []byte) error { ready <- k; return nil }); err != nil {
		t.Fatal(err)
	}
	if j := waitFor(t, a); j.State != "succeeded" {
		t.Fatalf("job = %+v", j)
	}
	if got := a.LastApplied(); got == nil || got.SiteTrust != siteTrustDigest(s) {
		t.Fatalf("applied = %+v", got)
	}
}

func TestASuccessfulRunClearsTheNodeFault(t *testing.T) {
	t.Parallel()
	a, ready := newAppliance(t)
	a.setSiteFault("Node 10.0.0.11 refused tuf-repo-cdn.sigstore.dev's certificate: certificate signed by unknown authority. Check the Site CA.")
	if a.SiteFault() == "" {
		t.Fatal("the fault was not kept")
	}
	if err := a.Apply(settings("pve1"), nil, "correct horse battery staple", ticket(), func(_ context.Context, k []byte) error { ready <- k; return nil }); err != nil {
		t.Fatal(err)
	}
	if j := waitFor(t, a); j.State != "succeeded" {
		t.Fatalf("job = %+v", j)
	}
	if got := a.SiteFault(); got != "" {
		t.Errorf("fault after a good run = %q", got)
	}
}
