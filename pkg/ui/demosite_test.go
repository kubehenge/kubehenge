package ui

import (
	"context"
	"net/http"
	"strings"
	"testing"

	"github.com/kubehenge/kubehenge/pkg/provisioner"
	"github.com/kubehenge/kubehenge/pkg/pve"
)

func TestEachProxmoxVEOffersItsOwn(t *testing.T) {
	t.Parallel()
	_, b := newDemo(t)
	b.signIn()
	for path, want := range map[string]struct{ has, lacks string }{
		"/api/proxmox/nodes":                                {`"pve1"`, "bs-pve1"},
		"/api/proxmox/nodes?location=basel":                 {"bs-pve1", `"pve1"`},
		"/api/proxmox/storages?location=basel":              {"ceph-vm", "local-lvm"},
		"/api/versions/kubeadm":                             {"v1.37.1", "v1.34.9"},
		"/api/versions/kubeadm?location=basel":              {"v1.35.9", "v1.37.1"},
		"/api/classes":                                      {"almalinux-10-fips", "v1.34.9"},
		"/api/classes?location=basel":                       {"no RKE2 VM template on AlmaLinux 10 FIPS yet", "v1.34.9"},
		"/api/locations/choices":                            {`"name":"Basel"`, "bs-pve1"},
		"/api/clusters/clusters/legacy":                     {"basel", "bs-pve9"},
		"/api/proxmox/nodes?location=local":                 {`"pve1"`, "bs-pve1"},
		"/api/proxmox/nodes/bs-pve1/bridges?location=basel": {"vmbr0", `"pve1"`},
	} {
		rec := b.do("GET", path, "")
		if body := rec.Body.String(); rec.Code != http.StatusOK || !strings.Contains(body, want.has) || strings.Contains(body, want.lacks) {
			t.Errorf("GET %s: %d, want %s and not %s in %s", path, rec.Code, want.has, want.lacks, body)
		}
	}
}

func TestNothingNewWithOneProxmoxVE(t *testing.T) {
	t.Parallel()
	s, b := newDemo(t)
	l := provisioner.NewLocationObject()
	l.SetNamespace(s.ClassNamespace)
	l.SetName("basel")
	if err := s.Kube.Delete(context.Background(), l); err != nil {
		t.Fatal(err)
	}
	b.signIn()
	if got := strings.TrimSpace(b.do("GET", "/api/locations/choices", "").Body.String()); got != "[]" {
		t.Errorf("choices = %s, want none", got)
	}
}

func TestNoSignInTicketReachesAnAddedProxmoxVE(t *testing.T) {
	t.Parallel()
	s, _ := newDemo(t)
	p, err := s.placeAt(t.Context(), "basel")
	if err != nil {
		t.Fatal(err)
	}
	if p.ticket.Ticket != "" || p.ticket.CSRF != "" || p.ticket.Token == "" {
		t.Errorf("basel is asked with %+v, want its token alone", p.ticket)
	}
}

type poolRights struct {
	Accounts

	basel pve.Privileges
}

func (a *poolRights) AllPrivileges(context.Context, *pve.Ticket) (map[string]pve.Privileges, error) {
	return map[string]pve.Privileges{"/pool/kubehenge": demoPrivileges, "/pool/kubehenge/basel": a.basel}, nil
}

func (a *poolRights) Privileges(_ context.Context, _ *pve.Ticket, path string) (pve.Privileges, error) {
	if path == "/pool/kubehenge/basel" {
		return a.basel, nil
	}
	return demoPrivileges, nil
}

func TestThePoolOnTheFirstSaysWhoUsesAnother(t *testing.T) {
	t.Parallel()
	for name, want := range map[string]struct {
		rights  pve.Privileges
		choice  string
		reading int
	}{
		"none":   {pve.Privileges{}, `"id":"local"`, http.StatusForbidden},
		"see":    {pve.Privileges{privSee: true}, `"name":"Basel","create":false`, http.StatusOK},
		"create": {pve.Privileges{privSee: true, privChange: true}, `"name":"Basel","create":true`, http.StatusOK},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			s, b := newDemo(t)
			s.Accounts = &poolRights{Accounts: s.Accounts, basel: want.rights}
			b.signIn()
			if got := b.do("GET", "/api/locations/choices", "").Body.String(); !strings.Contains(got, want.choice) {
				t.Errorf("choices = %s, want %s", got, want.choice)
			}
			if got := b.do("GET", "/api/proxmox/nodes?location=basel", "").Code; got != want.reading {
				t.Errorf("reading basel: %d, want %d", got, want.reading)
			}
		})
	}
}
