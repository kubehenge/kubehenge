package ui

import (
	"encoding/json"
	"fmt"
	"net/netip"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/kubehenge/kubehenge/pkg/appliance"
	"github.com/kubehenge/kubehenge/pkg/assist"
)

// losing is one change that takes something for good, set up and ready to be asked for.
type losing struct {
	name, action string
	setup        func(t *testing.T, a *asking) *assist.Args
	lost         []string
	secret       bool
}

// onUploaded serves a certificate a person uploaded.
func onUploaded(t *testing.T, a *asking) *InterfaceCertificate {
	t.Helper()
	c := a.serveCertificate(a.clock.AddDate(2, 0, 0), []string{certificateHost}, certificateAddress.String())
	a.server.PublicURL = "https://" + certificateHost
	a.server.OwnAddresses = func() []netip.Addr { return []netip.Addr{certificateAddress} }
	b := goodCertificate(t, a.harness)
	expect(t, a.admin.upload(filePart("tls.crt", b.CertPEM), filePart("tls.key", b.KeyPEM)), 200)
	return c
}

func onACME(t *testing.T, a *asking) {
	t.Helper()
	c := onUploaded(t, a)
	useTestACME(t, a.harness, c)
	expect(t, a.admin.do("PUT", "/api/appliance/certificate/acme",
		`{"directory":"letsencrypt","proof":"dns-01","dnsProvider":"fake","dnsCredentials":{"FAKE_TOKEN":"t0ken"}}`), 202)
	waitFor(t, "the issued state", func() bool {
		v := acmeView(t, a.admin.do("GET", "/api/appliance/certificate", ""), 200)
		return v != nil && v.State == "issued"
	})
}

func certificateStep(step, body string) *assist.Args {
	args := &assist.Args{Step: step}
	if body != "" {
		args.Body = json.RawMessage(body)
	}
	return args
}

var losses = []losing{
	{name: "keep fewer management backups", action: "change_management_cluster", lost: []string{"newest 2"}, setup: func(t *testing.T, a *asking) *assist.Args {
		t.Helper()
		m, _, _ := managementWithTarget(t, a.harness)
		t.Cleanup(func() { jobEnded(t, m) })
		setUpBackups(t, a.admin)
		return &assist.Args{Step: "backups", Body: json.RawMessage(`{"target":"minio","everyHours":6,"keep":2}`)}
	}},
	{name: "delete a credential", action: assist.ActionCredential, lost: []string{"dns01"}, setup: func(t *testing.T, a *asking) *assist.Args {
		t.Helper()
		q := a.ask(t, assist.ActionCredential, &assist.Args{Purpose: "dns01", Body: json.RawMessage(`{}`)})
		a.entered(t, q.ID, map[string]string{"dns01.token": "hushhush"})
		return &assist.Args{Purpose: "dns01", Undo: true}
	}},
	{name: "self-signed over an upload", action: "change_certificate", lost: []string{"the uploaded certificate and its key"}, setup: func(t *testing.T, a *asking) *assist.Args {
		t.Helper()
		onUploaded(t, a)
		return certificateStep("self_signed", "")
	}},
	{name: "installer over the appliance CA", action: "change_certificate", lost: []string{"the appliance CA and its key"}, setup: func(t *testing.T, a *asking) *assist.Args {
		t.Helper()
		onUploaded(t, a)
		expect(t, a.admin.do("POST", "/api/appliance/certificate/appliance-ca", ""), 200)
		return certificateStep("installer", "")
	}},
	{name: "self-signed over ACME", action: "change_certificate", lost: []string{"the ACME setting and its DNS credentials"}, setup: func(t *testing.T, a *asking) *assist.Args {
		t.Helper()
		onACME(t, a)
		return certificateStep("self_signed", "")
	}},
	{name: "another ACME proof", action: "change_certificate", lost: []string{"saved DNS credentials"}, setup: func(t *testing.T, a *asking) *assist.Args {
		t.Helper()
		onACME(t, a)
		return certificateStep("acme", stagingRequest)
	}},
	{name: "upload over an upload", action: "change_certificate", secret: true, lost: []string{"the uploaded certificate and its key"}, setup: func(t *testing.T, a *asking) *assist.Args {
		t.Helper()
		onUploaded(t, a)
		b := goodCertificate(t, a.harness)
		return certificateStep("upload", string(marshalled(t, uploadedCertificate{Certificate: string(b.CertPEM)})))
	}},
	{name: "take over a newer state", action: "change_management_cluster", lost: []string{"changes a newer apply made"}, setup: func(t *testing.T, a *asking) *assist.Args {
		t.Helper()
		m := withManagementCluster(t, a.harness)
		record := marshalled(t, appliance.JobView{Kind: "apply", State: appliance.StateFailed, Stale: &appliance.StaleStateError{Local: 2, Cluster: 3}})
		if err := os.WriteFile(filepath.Join(m.Dir, "management", "last-apply.json"), record, 0o600); err != nil {
			t.Fatal(err)
		}
		m.LoadLast()
		return &assist.Args{Step: "take_over"}
	}},
	{name: "recreate from a named snapshot", action: "recover_management_cluster", lost: []string{"management cluster VMs", "changes since "}, setup: func(t *testing.T, a *asking) *assist.Args {
		t.Helper()
		m, _, _ := managementWithTarget(t, a.harness)
		// The recreation still writes in the appliance's directory when the request is done.
		t.Cleanup(func() { jobEnded(t, m) })
		setUpBackups(t, a.admin)
		expect(t, a.admin.do("POST", "/api/appliance/etcd-backups/snapshots", ""), 202)
		var name string
		waitFor(t, "the snapshot", func() bool {
			v := managementBackupsOf(t, a.admin)
			if v.Taking || v.Last == nil {
				return false
			}
			name = v.Last.Name
			return true
		})
		return &assist.Args{Step: "recreate", Snapshot: name}
	}},
}

func TestALossFollowsThePersonsChoiceAndIsNamed(t *testing.T) {
	t.Parallel()
	choices := map[assist.Loss]assist.RequestState{assist.LossNow: assist.Done, assist.LossWait: assist.Delayed, assist.LossAsk: assist.Waiting}
	for _, c := range losses {
		for choice, want := range choices {
			t.Run(fmt.Sprintf("%s, %s", c.name, choice), func(t *testing.T) {
				t.Parallel()
				a := newAsking(t, assist.Allowed, c.action)
				args := c.setup(t, a)
				if err := a.server.grants.SetLoss(t.Context(), a.grant.ID, choice); err != nil {
					t.Fatal(err)
				}
				q := a.ask(t, c.action, args)
				if c.secret {
					want = assist.Waiting
				}
				var card preview
				if err := json.Unmarshal(q.Preview, &card); err != nil {
					t.Fatal(err)
				}
				for _, lost := range c.lost {
					if !slices.ContainsFunc(card.Lost, func(i previewItem) bool { return strings.Contains(i.Name, lost) }) {
						t.Errorf("the card does not name %q: %+v", lost, card.Lost)
					}
				}
				if q.State != want {
					t.Errorf("%s: %s %s, want %s", c.name, q.State, q.Held, want)
				}
			})
		}
	}
}
