package provisioner

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/go-logr/logr/funcr"
	"github.com/luthermonson/go-proxmox"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	clusterv1 "sigs.k8s.io/cluster-api/api/core/v1beta2"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
)

type rke2UnitsFixture struct {
	*etcdFixture

	guests *fakeGuests
	r      *RKE2Units
	now    time.Time
}

// newRKE2UnitsFixture is web with two joined machines, VMs 101 and 102.
func newRKE2UnitsFixture(t *testing.T, change func(*clusterv1.Cluster, []*clusterv1.Machine)) *rke2UnitsFixture {
	t.Helper()
	c := etcdCluster(`{"enabled":false}`)
	m1, pm1 := controlPlane("web-a", 101, "pve1")
	m2, pm2 := controlPlane("web-b", 102, "pve2")
	m1.UID, m2.UID = "a", "b"
	if change != nil {
		change(c, []*clusterv1.Machine{m1, m2})
	}
	f := &rke2UnitsFixture{etcdFixture: newEtcdFixture(t, c, m1, pm1, m2, pm2), guests: &fakeGuests{off: map[int64]bool{}}, now: etcdNow}
	f.r = f.controller()
	return f
}

func (f *rke2UnitsFixture) controller() *RKE2Units {
	return &RKE2Units{Client: f.kube, Reader: f.kube, ClassNamespace: "kubehenge-system", Guests: f.guests, Now: func() time.Time { return f.now }}
}

func (f *rke2UnitsFixture) ran() []int {
	var out []int
	for _, run := range f.guests.runs() {
		switch {
		case strings.HasPrefix(run, "101 "):
			out = append(out, 101)
		case strings.HasPrefix(run, "102 "):
			out = append(out, 102)
		}
	}
	return out
}

func (f *rke2UnitsFixture) done(name string) bool {
	f.t.Helper()
	var m clusterv1.Machine
	if err := f.kube.Get(context.Background(), client.ObjectKey{Namespace: "team-a", Name: name}, &m); err != nil {
		f.t.Fatal(err)
	}
	return m.Annotations[RKE2UnitsAnnotation] != ""
}

func TestRKE2UnitsRunOncePerMachineAcrossRestarts(t *testing.T) {
	t.Parallel()
	f := newRKE2UnitsFixture(t, nil)
	f.guests.fail = func(vmid int64, _ string) error {
		if vmid == 102 {
			return errors.New("the guest agent does not answer")
		}
		return nil
	}
	f.r.look(context.Background())
	if !f.done("web-a") || f.done("web-b") {
		t.Fatal("the mark is not per machine")
	}
	f.guests.fail = nil
	restarted := f.controller()
	restarted.look(context.Background())
	restarted.look(context.Background())
	if got := f.ran(); !slices.Equal(got, []int{101, 102, 102}) {
		t.Errorf("ran on %v", got)
	}
}

func TestRKE2UnitsWaitLongerEachTime(t *testing.T) {
	t.Parallel()
	for name, broken := range map[string]func(*fakeGuests){
		"a VM that is off":  func(g *fakeGuests) { g.off[101] = true },
		"a VM that is gone": func(g *fakeGuests) { g.destroyed = map[int64]bool{101: true} },
		"an agent not answering": func(g *fakeGuests) {
			g.fail = func(vmid int64, _ string) error {
				if vmid == 101 {
					return errors.New("the guest agent does not answer")
				}
				return nil
			}
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f := newRKE2UnitsFixture(t, nil)
			broken(f.guests)
			waited := make([]time.Duration, 0, 6)
			for range 6 {
				f.r.look(context.Background())
				w := f.r.waits["a"]
				if got := w.until.Sub(f.now); got != w.wait {
					t.Fatalf("waits until %s from now, not %s", got, w.wait)
				}
				waited = append(waited, w.wait)
				f.now = f.now.Add(w.wait - time.Second)
				f.r.look(context.Background())
				if f.r.waits["a"] != w {
					t.Fatal("looked again before the wait was over")
				}
				f.now = f.now.Add(time.Second)
			}
			minutes := []time.Duration{time.Minute, 2 * time.Minute, 4 * time.Minute, 8 * time.Minute, 15 * time.Minute, 15 * time.Minute}
			if !slices.Equal(waited, minutes) {
				t.Errorf("waited %v", waited)
			}
			if !f.done("web-b") || f.done("web-a") {
				t.Error("the other machine waited too, or the broken one is marked done")
			}
		})
	}
}

func TestRKE2UnitsLeaveMachinesAlone(t *testing.T) {
	t.Parallel()
	for name, change := range map[string]func(*clusterv1.Cluster, []*clusterv1.Machine){
		"an etcd restore": func(c *clusterv1.Cluster, _ []*clusterv1.Machine) {
			c.Annotations = map[string]string{EtcdRestoreAnnotation: "{}"}
		},
		"a paused cluster": func(c *clusterv1.Cluster, _ []*clusterv1.Machine) {
			c.Annotations = map[string]string{clusterv1.PausedAnnotation: ""}
		},
		"a cluster being deleted": func(c *clusterv1.Cluster, _ []*clusterv1.Machine) {
			c.Finalizers = []string{clusterv1.ClusterFinalizer}
			c.DeletionTimestamp = &metav1.Time{Time: etcdNow}
		},
		"machines being deleted, paused or not joined": func(_ *clusterv1.Cluster, m []*clusterv1.Machine) {
			m[0].DeletionTimestamp = &metav1.Time{Time: etcdNow}
			m[1].Status.NodeRef = clusterv1.MachineNodeReference{}
		},
		"a paused machine": func(_ *clusterv1.Cluster, m []*clusterv1.Machine) {
			for _, one := range m {
				one.Annotations = map[string]string{clusterv1.PausedAnnotation: ""}
			}
		},
		"another distribution": func(c *clusterv1.Cluster, _ []*clusterv1.Machine) {
			c.Spec.Topology.ClassRef.Name = "kubehenge-k3s"
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f := newRKE2UnitsFixture(t, change)
			f.r.look(context.Background())
			if got := f.guests.runs(); len(got) > 0 {
				t.Errorf("ran %v", got)
			}
		})
	}
}

func TestRKE2UnitsWaitQuietlyForTheGuestAgent(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		message string
		errors  int
	}{
		"an agent that is not running": {"QEMU guest agent is not running", 0},
		"another failure":              {"got timeout", 1},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f := newRKE2UnitsFixture(t, nil)
			f.guests.fail = func(vmid int64, _ string) error {
				if vmid != 102 {
					return nil
				}
				return throughTokenJob(t, fmt.Errorf("VM 102: %w", &proxmox.APIError{StatusCode: 500, Status: "500 " + tc.message, Message: tc.message}))
			}
			var failed, told int
			ctx := ctrl.LoggerInto(context.Background(), funcr.New(func(_, line string) {
				switch {
				case !strings.Contains(line, "team-a/web-b"):
				case strings.Contains(line, `"error"=`):
					failed++
				default:
					told++
				}
			}, funcr.Options{}))
			f.r.look(ctx)
			if failed != tc.errors || told != 1-tc.errors {
				t.Errorf("%d error lines and %d info lines", failed, told)
			}
			f.guests.fail = nil
			f.now = f.now.Add(rke2UnitsFirstWait - time.Second)
			f.r.look(ctx)
			if f.done("web-b") {
				t.Fatal("did not wait")
			}
			f.now = f.now.Add(time.Second)
			f.r.look(ctx)
			if !f.done("web-b") {
				t.Error("not repaired on a later look")
			}
		})
	}
}

// throughTokenJob is err as the controller gets it back from the Job that met it.
func throughTokenJob(t *testing.T, err error) error {
	t.Helper()
	dir := t.TempDir()
	for name, body := range map[string]string{TokenJobNameKey: "job", TokenJobRequestKey: "{}"} {
		if werr := os.WriteFile(filepath.Join(dir, name), []byte(body), 0o600); werr != nil {
			t.Fatal(werr)
		}
	}
	result := filepath.Join(dir, "result")
	if serr := ServeTokenJob(t.Context(), dir, "job", result, func(context.Context, []byte) (string, error) { return "", err }); serr != nil {
		t.Fatal(serr)
	}
	raw, rerr := os.ReadFile(result) //nolint:gosec // the test's own temporary directory
	if rerr != nil {
		t.Fatal(rerr)
	}
	var r TokenJobResult
	if uerr := json.Unmarshal(raw, &r); uerr != nil {
		t.Fatal(uerr)
	}
	_, out := r.Outcome()
	return out
}

// unitRoot is a node's root with a fake systemctl, whose units are as states says.
func unitRoot(t *testing.T, states map[string]string, files ...string) (string, func() []string) {
	t.Helper()
	root := t.TempDir()
	calls := filepath.Join(root, "calls")
	fake := "#!/bin/sh\necho \"$*\" >>'" + calls + "'\n[ \"$1\" != is-active ] || exit 3\n[ \"$1\" = is-enabled ] || exit 0\ncase $2 in\n"
	units := make([]string, 0, len(states))
	for unit, state := range states {
		units = append(units, unit+") echo "+state+" ;;\n")
	}
	bin := map[string]string{"systemctl": fake + strings.Join(units, "") + "*) exit 1 ;;\nesac\n", "restorecon": "#!/bin/sh\n", "flock": "#!/bin/sh\n"}
	for _, dir := range []string{"bin", "var/lib", "etc/systemd/system", "usr/local/lib/systemd/system"} {
		if err := os.MkdirAll(filepath.Join(root, dir), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	for name, body := range bin {
		if err := os.WriteFile(filepath.Join(root, "bin", name), []byte(body), 0o700); err != nil { //nolint:gosec // fake commands must be executable
			t.Fatal(err)
		}
	}
	for _, unit := range files {
		if err := os.WriteFile(filepath.Join(root, "usr", "local", "lib", "systemd", "system", unit), []byte("unit of "+unit), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	return root, func() []string {
		b, _ := os.ReadFile(calls) //nolint:gosec // the test's own temporary directory
		return strings.Split(strings.TrimSpace(string(b)), "\n")
	}
}

func runUnitScript(t *testing.T, root string) {
	t.Helper()
	cmd := exec.CommandContext(t.Context(), "bash", "-s")
	cmd.Stdin = strings.NewReader(rke2UnitsScript)
	cmd.Env = []string{"PATH=" + filepath.Join(root, "bin") + ":/usr/bin:/bin", "R=" + root}
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("rke2units.sh: %v\n%s", err, out)
	}
}

func TestRKE2UnitsScript(t *testing.T) {
	t.Parallel()
	if runtime.GOOS == "windows" {
		t.Skip("runs the node's POSIX shell script, which needs a Linux or macOS shell")
	}
	const server, agent = "rke2-server.service", "rke2-agent.service"
	copied := func(root, unit string) string {
		b, _ := os.ReadFile(filepath.Join(root, "etc", "systemd", "system", unit)) //nolint:gosec // the test's own temporary directory
		return string(b)
	}

	t.Run("copies the units, leaves a mask and starts the enabled one, twice over", func(t *testing.T) {
		t.Parallel()
		root, calls := unitRoot(t, map[string]string{server: "enabled", agent: "masked"}, server, agent)
		mask := filepath.Join(root, "etc", "systemd", "system", agent)
		if err := os.Symlink("/dev/null", mask); err != nil {
			t.Fatal(err)
		}
		for range 2 {
			runUnitScript(t, root)
		}
		if got := copied(root, server); got != "unit of "+server {
			t.Errorf("copied %q", got)
		}
		if to, err := os.Readlink(mask); err != nil || filepath.ToSlash(to) != "/dev/null" {
			t.Errorf("the masked unit is %q, %v", to, err)
		}
		for _, want := range []string{"daemon-reload", "reenable " + server, "start --no-block " + server} {
			if !slices.Contains(calls(), want) {
				t.Errorf("no %q in %q", want, calls())
			}
		}
		if slices.Contains(calls(), "start --no-block "+agent) {
			t.Error("started the masked unit")
		}
	})
	t.Run("copies a disabled unit and starts nothing", func(t *testing.T) {
		t.Parallel()
		root, calls := unitRoot(t, map[string]string{server: "disabled"}, server)
		runUnitScript(t, root)
		if copied(root, server) == "" {
			t.Error("not copied")
		}
		if slices.ContainsFunc(calls(), func(c string) bool { return strings.HasPrefix(c, "start ") || strings.HasPrefix(c, "reenable ") }) {
			t.Errorf("touched a disabled unit: %q", calls())
		}
	})
	t.Run("does nothing where the image's unit is enabled", func(t *testing.T) {
		t.Parallel()
		root, calls := unitRoot(t, map[string]string{"kubehenge-rke2.service": "enabled", server: "enabled"}, server)
		runUnitScript(t, root)
		if copied(root, server) != "" || len(calls()) != 1 {
			t.Errorf("acted: %q", calls())
		}
	})
}
