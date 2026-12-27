package cli

import (
	"strings"
	"testing"
)

func TestTokenCommands(t *testing.T) {
	t.Parallel()
	f := newFakeInterface(t)
	if err := f.login("user@pve", fakePassword); err != nil {
		t.Fatal(err)
	}
	out, err := f.run("token", "list")
	for _, want := range []string{"ci    2027-12-02  separate    pipeline", "all   never       the user's"} {
		if err != nil || !strings.Contains(out, want) {
			t.Errorf("list: %v, output lacks %q:\n%s", err, want, out)
		}
	}

	out, err = f.run("token", "create", "ci", "--comment", "pipeline", "--expire-days", "30")
	sent := f.bodies["POST /api/tokens"]
	separate, isBool := sent["privsep"].(bool)
	if err != nil || sent["name"] != "ci" || sent["comment"] != "pipeline" || sent["expireDays"] != float64(30) || !isBool || separate {
		t.Errorf("create: %v, sent %v", err, sent)
	}
	if want := "KUBEHENGE_PROXMOX_TOKEN='dev@pve!ci=0f1e2d3c' kubehenge login " + f.srv.URL; !strings.Contains(out, want) {
		t.Errorf("create output lacks %q:\n%s", want, out)
	}
	_, err = f.run("token", "create", "all", "--same-privileges=false")
	if separate, ok := f.bodies["POST /api/tokens"]["privsep"].(bool); err != nil || !ok || !separate {
		t.Errorf("own privileges: %v, sent %v", err, f.bodies["POST /api/tokens"])
	}

	if out, err = f.run("token", "revoke", "ci"); err != nil || out != "Revoked ci\n" {
		t.Errorf("revoke: %v, %q", err, out)
	}
	if _, err = f.run("token", "revoke"); err == nil || !strings.Contains(err.Error(), "give the token's name") {
		t.Errorf("revoke without a name: %v", err)
	}
}
