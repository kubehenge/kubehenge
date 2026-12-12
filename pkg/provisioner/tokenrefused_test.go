package provisioner

import (
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/luthermonson/go-proxmox"

	"github.com/kubehenge/kubehenge/pkg/pve"
)

// connectAnswering is a Connect whose client gets the same answer to every call.
func connectAnswering(status int) func(string) (*proxmox.Client, error) {
	return func(string) (*proxmox.Client, error) {
		rt := pve.CheckStatus(roundTripper(func(r *http.Request) (*http.Response, error) {
			return &http.Response{StatusCode: status, Status: http.StatusText(status), Header: http.Header{"Content-Type": {"application/json"}}, Body: http.NoBody, Request: r}, nil
		}))
		return proxmox.NewClient("https://pve.invalid/api2/json", proxmox.WithHTTPClient(&http.Client{Transport: rt})), nil
	}
}

func TestRefusedSecretOfAnExistingTokenMakesItAgain(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 1, 2, 12, 0, 0, 0, time.UTC)
	longAgo := "Kubernetes cluster x; token made " + now.Add(-2*time.Hour).Format(time.RFC3339)
	recent := "Kubernetes cluster x; token made " + now.Add(-time.Minute).Format(time.RFC3339)
	for name, tc := range map[string]struct {
		status int
		info   map[string]any
		remade bool
	}{
		"401":                {http.StatusUnauthorized, map[string]any{"comment": longAgo}, true},
		"401, no stamp":      {http.StatusUnauthorized, nil, true},
		"403":                {http.StatusForbidden, nil, false},
		"503":                {http.StatusServiceUnavailable, nil, false},
		"disabled user":      {http.StatusUnauthorized, map[string]any{"enable": 0}, false},
		"expired user":       {http.StatusUnauthorized, map[string]any{"expire": now.Add(-time.Hour).Unix()}, false},
		"made within a hour": {http.StatusUnauthorized, map[string]any{"comment": recent}, false},
		"accepted":           {http.StatusOK, nil, false},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f, p, held := existingCluster(t)
			f.userInfo = tc.info
			p.Now = func() time.Time { return now }
			p.Connect = connectAnswering(tc.status)
			c, err := p.Ensure(t.Context(), webNames, Access{}, held, func(Credentials) error { return nil })
			if err != nil {
				t.Fatal(err)
			}
			deleted := slices.Contains(f.requests, "DELETE /access/users/"+webNames.User)
			if deleted != tc.remade || (c.TokenSecret != held.TokenSecret) != tc.remade {
				t.Errorf("deleted %v, secret %q, want remade %v", deleted, c.TokenSecret, tc.remade)
			}
			if tc.remade && !strings.Contains(fmtComment(f), "token made "+now.Format(time.RFC3339)) {
				t.Errorf("the new user's comment %q has no stamp", fmtComment(f))
			}
		})
	}
}

// What an administrator added to the user is never dropped by a remake. A refused secret then keeps
// the old credentials and reports it, and a missing token stays a hard error.
func TestRefusedTokenKeepsWhatTheAdministratorAdded(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 1, 2, 12, 0, 0, 0, time.UTC)
	for name, set := range map[string]func(*fakePVE){
		"future expiry": func(f *fakePVE) { f.userInfo = map[string]any{"expire": now.Add(time.Hour).Unix()} },
		"email":         func(f *fakePVE) { f.userInfo = map[string]any{"email": "a@example.org"} },
		"first name":    func(f *fakePVE) { f.userInfo = map[string]any{"firstname": "A"} },
		"other token":   func(f *fakePVE) { f.otherTokens = []string{"mine"} },
		"token ACL": func(f *fakePVE) {
			f.acl = append(f.acl, map[string]any{"path": "/", "type": "token", "ugid": webNames.User + "!" + webNames.Token, "roleid": "PVEAuditor"})
		},
		"group": func(f *fakePVE) { f.groups = append(f.groups, "admins") },
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f, p, held := existingCluster(t)
			set(f)
			p.Now = func() time.Time { return now }
			p.Connect = connectAnswering(http.StatusUnauthorized)
			ctx, refused := withTokenRemakeRefused(t.Context())
			c, err := p.Ensure(ctx, webNames, Access{}, held, func(Credentials) error { return nil })
			if err != nil || c.TokenSecret != held.TokenSecret || *refused == "" || slices.Contains(f.requests, "DELETE /access/users/"+webNames.User) {
				t.Errorf("Ensure = %+v, %v, refused %q, requests %v", c, err, *refused, f.requests)
			}
			f.token = false
			if _, err := p.Ensure(t.Context(), webNames, Access{}, held, func(Credentials) error { return nil }); err == nil {
				t.Error("a missing token with held things replaced the user")
			}
		})
	}
}

func TestRefusedTokenRemadeIsFlaggedAsReplaced(t *testing.T) {
	t.Parallel()
	f, p, held := existingCluster(t)
	p.Now = func() time.Time { return time.Date(2026, 1, 2, 12, 0, 0, 0, time.UTC) }
	p.Connect = connectAnswering(http.StatusUnauthorized)
	ctx, replaced := withTokenReplaced(t.Context())
	if _, err := p.Ensure(ctx, webNames, Access{}, held, func(Credentials) error { return nil }); err != nil || !*replaced || f.tokens != 1 {
		t.Errorf("err %v, replaced %v, %d tokens made", err, *replaced, f.tokens)
	}
}

// A disabled user is left alone even when its token has expired too.
func TestDisabledUserWithAnExpiredTokenIsNotRemade(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 1, 2, 12, 0, 0, 0, time.UTC)
	f, p, held := existingCluster(t)
	f.userInfo = map[string]any{"enable": 0}
	f.tokenInfo = map[string]any{"expire": now.Add(-time.Hour).Unix()}
	p.Now = func() time.Time { return now }
	c, err := p.Ensure(t.Context(), webNames, Access{}, held, func(Credentials) error { return nil })
	if err != nil || c.TokenSecret != held.TokenSecret || slices.Contains(f.requests, "DELETE /access/users/"+webNames.User) {
		t.Errorf("Ensure = %+v, %v, requests %v", c, err, f.requests)
	}
}

func fmtComment(f *fakePVE) string {
	if len(f.userWrites) == 0 {
		return ""
	}
	return fmt.Sprint(f.userWrites[len(f.userWrites)-1]["comment"])
}

func TestClusterNeedsCoverTheExtraStorageClassStorages(t *testing.T) {
	t.Parallel()
	places := Places{WorkloadPool: "pool", Storages: []string{"a"}}
	needs := ClusterNeeds("pool/x", &places, []string{"b", "a"})
	for _, want := range []Need{{"/storage/a", privAllocateSpace}, {"/storage/b", privAllocateSpace}, {"/storage/b", privDatastoreAudit}} {
		if !slices.Contains(needs, want) {
			t.Errorf("no need %v in %v", want, needs)
		}
	}
}
