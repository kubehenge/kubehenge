package templates

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
)

func TestImageModeRKE2NodesStartRKE2AfterAReboot(t *testing.T) {
	t.Parallel()
	const check = "enable kubehenge-rke2.service"
	if all := fmt.Sprint(nodeChecks(&Bake{NodeOS: DefaultNodeOS, Distribution: RKE2})); !strings.Contains(all, check) {
		t.Errorf("no check of the unit in %s", all)
	}
	if all := fmt.Sprint(nodeChecks(&Bake{NodeOS: DefaultNodeOS, Distribution: K3s})); strings.Contains(all, check) {
		t.Errorf("k3s is checked for RKE2's unit: %s", all)
	}
	for file, wants := range map[string][]string{
		"el/node.sh": {"/usr/libexec/kubehenge/rke2-start", "kubehenge-rke2.service\" /usr/lib/systemd/system/", "systemctl preset kubehenge-rke2.service"},
		"node/kubehenge-rke2.service": {
			"After=local-fs.target\n",
			"ConditionPathIsSymbolicLink=|/etc/systemd/system/multi-user.target.wants/rke2-server.service\n",
			"ConditionPathIsSymbolicLink=|/etc/systemd/system/multi-user.target.wants/rke2-agent.service\n",
			"ExecStart=/usr/libexec/kubehenge/rke2-start\n",
		},
	} {
		body, err := recipeFiles.ReadFile(file)
		if err != nil {
			t.Fatal(err)
		}
		for _, want := range wants {
			if !strings.Contains(string(body), want) {
				t.Errorf("%s does not hold %q", file, want)
			}
		}
	}
}

func TestRKE2StartScriptStartsOnlyTheEnabledUnit(t *testing.T) {
	t.Parallel()
	if runtime.GOOS == "windows" {
		t.Skip("runs the node's POSIX shell script, which needs a Linux or macOS shell")
	}
	for name, tc := range map[string]struct {
		server, agent string
		started       []string
	}{
		"a server with its agent masked": {"enabled", "masked", []string{"start --no-block rke2-server.service"}},
		"a worker":                       {"disabled", "enabled", []string{"start --no-block rke2-agent.service"}},
		"a server an etcd restore holds": {"disabled", "masked", nil},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			dir := t.TempDir()
			fake := "#!/bin/sh\necho \"$*\" >>'" + dir + "/calls'\n[ \"$1\" = is-enabled ] || exit 0\ncase $2 in\n" +
				"rke2-server.service) echo " + tc.server + " ;;\nrke2-agent.service) echo " + tc.agent + " ;;\nesac\n"
			if err := os.WriteFile(filepath.Join(dir, "systemctl"), []byte(fake), 0o700); err != nil { //nolint:gosec // fake commands must be executable
				t.Fatal(err)
			}
			cmd := exec.CommandContext(t.Context(), "sh", "node/rke2-start.sh")
			cmd.Env = []string{"PATH=" + dir + ":/usr/bin:/bin"}
			if out, err := cmd.CombinedOutput(); err != nil {
				t.Fatalf("rke2-start.sh: %v\n%s", err, out)
			}
			b, err := os.ReadFile(filepath.Join(dir, "calls")) //nolint:gosec // the test's own temporary directory
			if err != nil {
				t.Fatal(err)
			}
			calls := strings.Split(strings.TrimSpace(string(b)), "\n")
			if calls[0] != "daemon-reload" {
				t.Errorf("first call %q, not daemon-reload", calls[0])
			}
			started := slices.DeleteFunc(calls, func(c string) bool { return !strings.HasPrefix(c, "start ") })
			if !slices.Equal(started, tc.started) {
				t.Errorf("started %q, want %q", started, tc.started)
			}
		})
	}
}
