package provisioner

import (
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"
)

// A token read that shows an expiry that has passed, or privilege separation, is refused, and a
// plain one or one that expires later is kept.
func TestTokenKeptRefusesAnExpiredOrSeparatedToken(t *testing.T) {
	t.Parallel()
	now := time.Unix(1_800_000_000, 0)
	for name, tc := range map[string]struct {
		body string
		want bool
	}{
		"plain":            {`{"data":{"privsep":0}}`, true},
		"no fields":        {`{"data":{}}`, true},
		"expires later":    {`{"data":{"expire":1900000000,"privsep":0}}`, true},
		"never expires":    {`{"data":{"expire":0,"privsep":0}}`, true},
		"expired":          {`{"data":{"expire":1700000000,"privsep":0}}`, false},
		"separated":        {`{"data":{"privsep":1}}`, false},
		"separated string": {`{"data":{"privsep":"1"}}`, false},
		"separated bool":   {`{"data":{"privsep":true}}`, false},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f, p, _ := existingCluster(t)
			p.Now = func() time.Time { return now }
			tokenReadsAnswered(f, p, func(r *http.Request) (*http.Response, error) {
				return &http.Response{StatusCode: http.StatusOK, Status: "200 OK", Header: http.Header{"Content-Type": {"application/json"}}, Body: io.NopCloser(strings.NewReader(tc.body)), Request: r}, nil
			})
			got, err := p.tokenKept(t.Context(), webNames, "secret")
			if err != nil || got != tc.want {
				t.Errorf("tokenKept = %v, %v; want %v", got, err, tc.want)
			}
		})
	}
}

func TestProxmoxChartsCarryAHashOfTheTrustTheyRead(t *testing.T) {
	t.Parallel()
	hashOf := func(endpoint Endpoint, creds Credentials) string {
		s, err := resourceSetSecret(cluster(), endpoint, creds, &Addons{})
		if err != nil {
			t.Fatal(err)
		}
		return proxmoxTrustOf(s)
	}
	creds := Credentials{TokenID: "kubehenge.team-a.web@pve!cluster", TokenSecret: "one", VolumeOwner: 1} //nolint:gosec // test data
	endpoint := Endpoint{URL: "https://pve.example.org:8006", CA: "PEM"}
	base := hashOf(endpoint, creds)
	if hashOf(endpoint, creds) != base {
		t.Error("the hash is not stable")
	}
	newCA, newToken := endpoint, creds
	newCA.CA = "OTHER"
	newToken.TokenSecret = "two"
	if hashOf(newCA, creds) == base || hashOf(endpoint, newToken) == base {
		t.Error("a new CA or token gave the same hash")
	}
	ccm, csi := proxmoxValues("local-lvm", &Addons{proxmoxTrust: base})
	want := proxmoxTrustAnnotation + ":" + base
	if got := fmt.Sprint(ccm["podAnnotations"]); !strings.Contains(got, want) {
		t.Errorf("CCM annotations %s, want %s", got, want)
	}
	if got := fmt.Sprint(csi[controllerKey]); !strings.Contains(got, "podAnnotations:map["+want+"]") {
		t.Errorf("CSI controller values %s, want podAnnotations with %s", got, want)
	}
}
