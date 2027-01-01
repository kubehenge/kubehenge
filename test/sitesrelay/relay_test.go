package sitesrelay

import (
	"context"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/go-logr/logr"
	capmox "github.com/ionos-cloud/cluster-api-provider-proxmox/pkg/proxmox"
	"github.com/ionos-cloud/cluster-api-provider-proxmox/pkg/proxmox/goproxmox"
	"github.com/luthermonson/go-proxmox"
)

const upid = "UPID:pve:00000001:00000001:00000001:qmtask:100:root@pam:"

type upstream struct {
	mu     sync.Mutex
	seen   []string
	failAt int
	failed string
	mode   string
}

func (u *upstream) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	path := strings.TrimPrefix(r.URL.Path, "/api2/json")
	key := r.Method + " " + path
	u.mu.Lock()
	u.seen = append(u.seen, key)
	if len(u.seen) == u.failAt {
		u.failed = key
	}
	failing, mode := u.failed == key, u.mode
	u.mu.Unlock()
	if failing {
		switch mode {
		case "dead":
			panic(http.ErrAbortHandler)
		case "502":
			w.WriteHeader(http.StatusBadGateway)
			_, _ = io.WriteString(w, "<html>Bad Gateway</html>")
		case "595":
			w.WriteHeader(595)
		case "slow":
			time.Sleep(1500 * time.Millisecond)
		case "json":
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusServiceUnavailable)
			_, _ = io.WriteString(w, `{"data":null,"message":"busy"}`)
		}
		return
	}
	data := `{}`
	switch {
	case path == "/version":
		data = `{"release":"9","version":"9.2"}`
	case path == "/nodes/pve/status":
		data = `{"memory":{"total":17179869184}}`
	case path == "/nodes/pve/qemu/100/status/current":
		data = `{"vmid":100,"status":"running","name":"t"}`
	case path == "/nodes/pve/qemu/100/config" && r.Method == http.MethodGet:
		data = `{"name":"t","tags":"go-proxmox+cloud-init"}`
	case path == "/cluster/status":
		data = `[{"type":"node","name":"pve","id":"node/pve"}]`
	case path == "/cluster/resources":
		data = `[{"vmid":100,"type":"qemu","node":"pve","template":1,"tags":"t","id":"qemu/100"}]`
	case path == "/cluster/nextid":
		w.WriteHeader(http.StatusBadRequest)
		_, _ = io.WriteString(w, `{"data":null,"errors":{"vmid":"VM 100 already exists"}}`)
		return
	case path == "/nodes/pve/tasks", path == "/nodes/pve/qemu", path == "/nodes/pve/lxc":
		data = `[]`
	case path == "/nodes/pve/storage":
		data = `[{"storage":"local","content":"iso","enabled":1}]`
	case strings.HasPrefix(path, "/nodes/pve/storage/local/content/") && r.Method == http.MethodGet:
		data = `{"volid":"local:iso/user-data-100.iso","path":"/x"}`
	case strings.HasPrefix(path, "/nodes/pve/tasks/"):
		data = `{"upid":"` + upid + `","status":"stopped","exitstatus":"OK"}`
	case path == "/nodes/pve/qemu/100/agent/get-osinfo":
		data = `{"result":{}}`
	case path == "/nodes/pve/qemu/100/agent/exec":
		data = `{"pid":1}`
	case path == "/nodes/pve/qemu/100/agent/exec-status":
		data = `{"exited":1,"exitcode":0,"out-data":"status: done"}`
	case r.Method != http.MethodGet:
		data = `"` + upid + `"`
	}
	w.Header().Set("Content-Type", "application/json")
	_, _ = io.WriteString(w, `{"data":`+data+`}`)
}

func (u *upstream) arm(failAt int, mode string) {
	u.mu.Lock()
	defer u.mu.Unlock()
	u.seen, u.failAt, u.failed, u.mode = nil, failAt, "", mode
}

func (u *upstream) requests() []string {
	u.mu.Lock()
	defer u.mu.Unlock()
	return slices.Clone(u.seen)
}

type call struct {
	name string
	run  func(context.Context, *goproxmox.APIClient, *proxmox.VirtualMachine) error
}

func calls() []call {
	return []call{
		{"CloneVM", func(ctx context.Context, c *goproxmox.APIClient, _ *proxmox.VirtualMachine) error {
			_, err := c.CloneVM(ctx, 100, capmox.VMCloneRequest{Node: "pve", NewID: 101})
			return err
		}},
		{"ConfigureVM", func(ctx context.Context, c *goproxmox.APIClient, vm *proxmox.VirtualMachine) error {
			_, err := c.ConfigureVM(ctx, vm, proxmox.VirtualMachineOption{Name: "cores", Value: 2})
			return err
		}},
		{"GetVM", func(ctx context.Context, c *goproxmox.APIClient, _ *proxmox.VirtualMachine) error {
			_, err := c.GetVM(ctx, "pve", 100)
			return err
		}},
		{"FindVMResource", func(ctx context.Context, c *goproxmox.APIClient, _ *proxmox.VirtualMachine) error {
			_, err := c.FindVMResource(ctx, 100)
			return err
		}},
		{"FindVMTemplateByTags", func(ctx context.Context, c *goproxmox.APIClient, _ *proxmox.VirtualMachine) error {
			_, _, err := c.FindVMTemplateByTags(ctx, []string{"t"}, "exact")
			return err
		}},
		{"DeleteVM", func(ctx context.Context, c *goproxmox.APIClient, _ *proxmox.VirtualMachine) error {
			_, err := c.DeleteVM(ctx, "pve", 100)
			if errors.Is(err, goproxmox.ErrVMIDFree) {
				return nil
			}
			return err
		}},
		{"CheckID", func(ctx context.Context, c *goproxmox.APIClient, _ *proxmox.VirtualMachine) error {
			free, err := c.CheckID(ctx, 100)
			if free {
				return nil
			}
			return err
		}},
		{"GetTask", func(ctx context.Context, c *goproxmox.APIClient, _ *proxmox.VirtualMachine) error {
			_, err := c.GetTask(ctx, upid)
			return err
		}},
		{"HasActiveTask", func(ctx context.Context, c *goproxmox.APIClient, vm *proxmox.VirtualMachine) error {
			_, err := c.HasActiveTask(ctx, vm)
			return err
		}},
		{"GetReservableMemoryBytes", func(ctx context.Context, c *goproxmox.APIClient, _ *proxmox.VirtualMachine) error {
			_, err := c.GetReservableMemoryBytes(ctx, "pve", 100)
			return err
		}},
		{"ResizeDisk", func(ctx context.Context, c *goproxmox.APIClient, vm *proxmox.VirtualMachine) error {
			_, err := c.ResizeDisk(ctx, vm, "scsi0", "20G")
			return err
		}},
		{"ResumeVM", func(ctx context.Context, c *goproxmox.APIClient, vm *proxmox.VirtualMachine) error {
			_, err := c.ResumeVM(ctx, vm)
			return err
		}},
		{"StartVM", func(ctx context.Context, c *goproxmox.APIClient, vm *proxmox.VirtualMachine) error {
			_, err := c.StartVM(ctx, vm)
			return err
		}},
		{"TagVM", func(ctx context.Context, c *goproxmox.APIClient, vm *proxmox.VirtualMachine) error {
			_, err := c.TagVM(ctx, vm, "x")
			return err
		}},
		{"UnmountCloudInitISO", func(ctx context.Context, c *goproxmox.APIClient, vm *proxmox.VirtualMachine) error {
			return c.UnmountCloudInitISO(ctx, vm, "ide0")
		}},
		{"CloudInitStatus", func(ctx context.Context, c *goproxmox.APIClient, vm *proxmox.VirtualMachine) error {
			_, err := c.CloudInitStatus(ctx, vm)
			return err
		}},
		{"QemuAgentStatus", func(ctx context.Context, c *goproxmox.APIClient, vm *proxmox.VirtualMachine) error {
			return c.QemuAgentStatus(ctx, vm)
		}},
	}
}

func startRelay(t *testing.T, dir string) string {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	address := l.Addr().String()
	_ = l.Close()
	cmd := exec.Command(os.Getenv("SITES_BINARY"), "pve-proxy", "--locations="+dir, "--listen="+address,
		"--read-timeout=500ms", "--write-timeout=500ms", "--probe-every=1h")
	log, err := os.Create(filepath.Join(t.TempDir(), "relay.log"))
	if err != nil {
		t.Fatal(err)
	}
	cmd.Stdout, cmd.Stderr = log, log
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = cmd.Process.Kill(); _ = cmd.Wait(); _ = log.Close() })
	for range 100 {
		if c, err := net.Dial("tcp", address); err == nil {
			_ = c.Close()
			return "http://" + address
		}
		time.Sleep(100 * time.Millisecond)
	}
	t.Fatal("the relay does not listen")
	return ""
}

func TestCapmoxThroughRelay(t *testing.T) {
	fake := &upstream{}
	server := httptest.NewUnstartedServer(fake)
	server.Config.ErrorLog = nil
	server.StartTLS()
	defer server.Close()
	dir := t.TempDir()
	relay := startRelay(t, dir)
	ctx := context.Background()
	locations := 0
	client := func() *goproxmox.APIClient {
		locations++
		name := fmt.Sprintf("l%d", locations)
		ca := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: server.Certificate().Raw})
		for key, value := range map[string]string{"url": server.URL, "ca": string(ca), "token": "a@pve!b", "secret": "c"} {
			if err := os.WriteFile(filepath.Join(dir, name+"."+key), []byte(value), 0o600); err != nil {
				t.Fatal(err)
			}
		}
		fake.arm(0, "")
		c, err := goproxmox.NewAPIClient(ctx, logr.Discard(), relay+"/location/"+name, proxmox.WithAPIToken("d@pve!e", "f"))
		if err != nil {
			t.Fatal(err)
		}
		return c
	}

	cases, bad := 0, []string{}
	check := func(what string, err error) {
		cases++
		switch {
		case err == nil:
			bad = append(bad, what+": read as success")
		case strings.Contains(err.Error(), "does not exist"):
			bad = append(bad, what+": read as a missing VM")
		}
	}
	modes := []string{"dead", "502", "595", "slow", "json"}
	for _, m := range modes {
		c := client()
		fake.arm(1, m)
		_, err := goproxmox.NewAPIClient(ctx, logr.Discard(), fmt.Sprintf("%s/location/l%d", relay, locations))
		check("NewAPIClient "+m, err)
		_ = c
	}
	for _, one := range calls() {
		c := client()
		vm, err := c.GetVM(ctx, "pve", 100)
		if err != nil {
			t.Fatal(err)
		}
		fake.arm(0, "")
		err = one.run(ctx, c, vm)
		made := fake.requests()
		if one.name == "CheckID" {
			free, cerr := c.CheckID(ctx, 100)
			if free || cerr != nil {
				t.Errorf("CheckID healthy: free=%v err=%v", free, cerr)
			}
		} else if err != nil {
			t.Errorf("%s fails against a healthy upstream after %v: %v", one.name, made, err)
			continue
		}
		t.Logf("%s asks %v", one.name, made)
		for i, request := range made {
			if slices.Index(made, request) != i {
				continue
			}
			for _, m := range modes {
				c := client()
				vm, err := c.GetVM(ctx, "pve", 100)
				if err != nil {
					t.Fatal(err)
				}
				fake.arm(i+1, m)
				check(one.name+" with "+request+" "+m, one.run(ctx, c, vm))
			}
		}
	}
	fmt.Printf("SITES-PROOF5 cases=%d bad=%d\n", cases, len(bad))
	for _, line := range bad {
		t.Error(line)
	}
}
