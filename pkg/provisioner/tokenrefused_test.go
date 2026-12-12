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

func fmtComment(f *fakePVE) string {
	if len(f.userWrites) == 0 {
		return ""
	}
	return fmt.Sprint(f.userWrites[len(f.userWrites)-1]["comment"])
}

func TestRefusedMessageSaysWhenTheTokenWasMadeAgain(t *testing.T) {
	t.Parallel()
	s := TokenState{Problem: TokenRefused, Error: "401", Repaired: "2026-01-02T12:00:00Z"}
	if m := s.Message(); !strings.Contains(m, "made it again at 2026-01-02T12:00:00Z") {
		t.Errorf("message %q", m)
	}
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
