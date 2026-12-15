package kubehenge_test

import (
	"os/exec"
	"regexp"
	"strings"
	"testing"
)

const fallbackEnv = "KUBEHENGE_PROXMOX_FALLBACK_URLS"

var proxmoxTemplates = []string{"templates/controller.yaml", "templates/tokenjobs.yaml", "templates/templaterefresh.yaml"}

func TestFallbackURLsReachTheControllerAndItsJobs(t *testing.T) {
	t.Parallel()
	for _, file := range proxmoxTemplates {
		out := helmTemplate(t, file, "proxmox.ha=true", "proxmox.fallbackUrls={https://192.0.2.2:8006,https://pve3.example:443}")
		if !strings.Contains(out, fallbackEnv+"\n") || !strings.Contains(out, `"https://192.0.2.2:8006,https://pve3.example:443"`) {
			t.Errorf("%s lacks the fallback URLs:\n%s", file, out)
		}
	}
}

func TestWithoutFallbackURLsNothingNamesThem(t *testing.T) {
	t.Parallel()
	for _, file := range proxmoxTemplates {
		out := helmTemplate(t, file, "proxmox.ha=true")
		if strings.Contains(out, fallbackEnv) || !strings.Contains(out, "KUBEHENGE_PROXMOX_URL") {
			t.Errorf("%s with no fallbacks:\n%s", file, out)
		}
	}
}

func TestTheTokenJobsMayReachEachPortOnce(t *testing.T) {
	t.Parallel()
	out := helmTemplate(t, "templates/tokenjobs.yaml", "proxmox.ha=true",
		"proxmox.url=https://pve1.example:8006", "proxmox.fallbackUrls={https://192.0.2.2:8006,https://pve3.example:443,https://pve4.example}")
	_, policy, _ := strings.Cut(out, "kind: NetworkPolicy")
	got := regexp.MustCompile(`(?m)^\s+port: (\d+)$`).FindAllStringSubmatch(policy, -1)
	ports := make([]string, 0, len(got))
	for _, m := range got {
		ports = append(ports, m[1])
	}
	// DNS's two, then the API's: 8006 once, and 443 once.
	if want := "53 53 8006 443"; strings.Join(ports, " ") != want {
		t.Errorf("ports %v, want %s", ports, want)
	}
}

func TestFallbackURLsMustBeHTTPSAddresses(t *testing.T) {
	t.Parallel()
	cmd := exec.CommandContext(t.Context(), "helm", "template", "kubehenge", ".", "--values", "../../pkg/provisioner/testdata/integration-values.yaml", "--set", "proxmox.fallbackUrls={ftp://x}")
	out, err := cmd.CombinedOutput()
	if err == nil || !strings.Contains(string(out), "fallbackUrls") {
		t.Errorf("ftp://x passed the schema: %v\n%s", err, out)
	}
}
