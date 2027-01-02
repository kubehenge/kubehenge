//go:build integration

package ui

import (
	"context"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	clusterv1 "sigs.k8s.io/cluster-api/api/core/v1beta2"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/kubehenge/kubehenge/test/integration"
)

type terraform struct {
	t       *testing.T
	bin     string
	dir     string
	env     []string
	admin   client.Client
	running atomic.Bool
	refuse  atomic.Int32
	busy    atomic.Int32
	deletes atomic.Int32
	patches atomic.Int32
	newer   atomic.Bool
}

func (tf *terraform) serve(next http.Handler) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if status := int(tf.refuse.Load()); status != 0 {
			w.WriteHeader(status)
			return
		}
		switch r.Method {
		case http.MethodDelete:
			tf.deletes.Add(1)
		case http.MethodPatch:
			if tf.busy.Add(-1) >= 0 {
				w.WriteHeader(http.StatusConflict)
				return
			}
			tf.patches.Add(1)
		}
		answer := httptest.NewRecorder()
		next.ServeHTTP(answer, r)
		body := answer.Body.String()
		if tf.newer.Load() && r.Method == http.MethodGet {
			body = strings.ReplaceAll(body, `"v1.36.5"`, `"v1.36.6"`)
		}
		maps.Copy(w.Header(), answer.Header())
		w.Header().Del("Content-Length")
		w.WriteHeader(answer.Code)
		_, _ = io.WriteString(w, body) // a broken connection fails the run that asked
	}
}

// The API server runs no controllers: this reports each cluster as what its spec asks for.
func (tf *terraform) reconcile(ctx context.Context) {
	for ctx.Err() == nil {
		time.Sleep(300 * time.Millisecond)
		list := &clusterv1.ClusterList{}
		if !tf.running.Load() || tf.admin.List(ctx, list, client.InNamespace(interfaceNamespace)) != nil {
			continue
		}
		for i := range list.Items {
			reportReady(ctx, tf.admin, &list.Items[i])
		}
	}
}

func reportReady(ctx context.Context, admin client.Client, c *clusterv1.Cluster) {
	var controlPlane, workers int32
	if n := c.Spec.Topology.ControlPlane.Replicas; n != nil {
		controlPlane = *n
	}
	for i := range c.Spec.Topology.Workers.MachineDeployments {
		if n := c.Spec.Topology.Workers.MachineDeployments[i].Replicas; n != nil {
			workers += *n
		} else {
			workers++
		}
	}
	c.Status.Phase = "Provisioned"
	c.Status.ControlPlane = &clusterv1.ClusterControlPlaneStatus{
		DesiredReplicas: &controlPlane, Replicas: &controlPlane, ReadyReplicas: &controlPlane, AvailableReplicas: &controlPlane, UpToDateReplicas: &controlPlane,
	}
	c.Status.Workers = &clusterv1.WorkersStatus{
		DesiredReplicas: &workers, Replicas: &workers, ReadyReplicas: &workers, AvailableReplicas: &workers, UpToDateReplicas: &workers,
	}
	c.Status.Conditions = nil
	for _, kind := range []string{clusterv1.AvailableCondition, "TopologyReconciled"} {
		c.Status.Conditions = append(c.Status.Conditions, metav1.Condition{
			Type: kind, Status: metav1.ConditionTrue, Reason: "Ready", LastTransitionTime: metav1.Now(),
		})
	}
	_ = admin.Status().Update(ctx, c) // a conflict is repeated on the next round
}

func startTerraform(t *testing.T) *terraform {
	t.Helper()
	h, admin := startInterface(t)
	integration.ApplyClassTemplates(t, admin, integration.ClassNamespace, "kubehenge-kubeadm", "templates.yaml")
	integration.WaitReconciled(t, admin, integration.ClassNamespace, "kubehenge-kubeadm")
	tf := &terraform{t: t, bin: "tofu", dir: t.TempDir(), admin: admin}
	if bin := os.Getenv("KUBEHENGE_TEST_TERRAFORM"); bin != "" {
		tf.bin = bin
	}
	tf.running.Store(true)
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	go tf.reconcile(ctx)
	srv := httptest.NewTLSServer(tf.serve(h.handler))
	t.Cleanup(srv.Close)
	plugins := t.TempDir()
	binary := filepath.Join(plugins, "terraform-provider-kubehenge")
	if runtime.GOOS == "windows" {
		binary += ".exe"
	}
	if out, err := exec.CommandContext(ctx, "go", "build", "-o", binary, "../../cmd/terraform-provider-kubehenge").CombinedOutput(); err != nil { //nolint:gosec // the test's own command
		t.Fatalf("building the provider: %v\n%s", err, out)
	}
	ca := filepath.Join(plugins, "ca.pem")
	config := filepath.Join(plugins, "cli.tfrc")
	for name, content := range map[string]string{
		ca:     string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: srv.Certificate().Raw})),
		config: fmt.Sprintf("provider_installation {\n  dev_overrides {\n    \"kubehenge/kubehenge\" = %q\n  }\n  direct {}\n}\n", filepath.ToSlash(plugins)),
	} {
		if err := os.WriteFile(name, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	tf.env = append(os.Environ(), "TF_CLI_CONFIG_FILE="+config, "KUBEHENGE_URL="+srv.URL,
		"KUBEHENGE_CA="+ca, "KUBEHENGE_PROXMOX_TOKEN=admin@pve!name=secret")
	return tf
}

func (tf *terraform) configure(replicas int, timeouts string) {
	tf.t.Helper()
	main := fmt.Sprintf(`terraform {
  required_providers {
    kubehenge = { source = "kubehenge/kubehenge" }
  }
}

resource "kubehenge_cluster" "c" {
  name         = "made"
  namespace    = %q
  distribution = "kubeadm"
  version      = "v1.36.5"

  control_plane_replicas = 1
  pools = {
    general = { replicas = %d, labels = { team = "web" } }
    large   = { autoscaling = { min = 1, max = 4 }, cores = 8, memory_mib = 16384, disk_gib = 100 }
  }
  variables = jsonencode({
    controlPlaneEndpoint = "10.1.50.5"
    storage              = "local-lvm"
    cni                  = "cilium"
    network              = { bridge = "vmbr0", addresses = ["10.1.50.10-10.1.50.30"], prefix = 24, gateway = "10.1.50.1", dnsServers = ["10.1.50.1"] }
  })
  timeouts = { %s }
}
`, interfaceNamespace, replicas, timeouts)
	if err := os.WriteFile(filepath.Join(tf.dir, "main.tf"), []byte(main), 0o600); err != nil {
		tf.t.Fatal(err)
	}
}

func (tf *terraform) exits(code int, args ...string) string {
	tf.t.Helper()
	cmd := exec.CommandContext(context.Background(), tf.bin, append(args, "-no-color")...) //nolint:gosec,misspell // the test's own command, the tool's flag
	if args[0] == "state" || args[0] == "untaint" {
		cmd = exec.CommandContext(context.Background(), tf.bin, args...) //nolint:gosec // the test's own command
	}
	cmd.Dir, cmd.Env = tf.dir, tf.env
	out, err := cmd.CombinedOutput()
	got := 0
	if exit, ok := errors.AsType[*exec.ExitError](err); ok {
		got = exit.ExitCode()
	} else if err != nil {
		tf.t.Fatal(err)
	}
	if got != code {
		tf.t.Fatalf("%s %v: exit %d, want %d\n%s", tf.bin, args, got, code, out)
	}
	return string(out)
}

func (tf *terraform) apply(args ...string) {
	tf.t.Helper()
	tf.exits(0, append([]string{"apply", "-auto-approve"}, args...)...)
}

func (tf *terraform) unchanged() {
	tf.t.Helper()
	tf.exits(0, "plan", "-detailed-exitcode")
}

func (tf *terraform) says(out string, want ...string) {
	tf.t.Helper()
	for _, w := range want {
		if !strings.Contains(out, w) {
			tf.t.Errorf("want %q in\n%s", w, out)
		}
	}
}

func (tf *terraform) sent(deletes, patches int32) {
	tf.t.Helper()
	if d, p := tf.deletes.Load(), tf.patches.Load(); d != deletes || p != patches {
		tf.t.Errorf("%d deletes and %d changes sent, want %d and %d", d, p, deletes, patches)
	}
}

func TestIntegrationTerraformNoDrift(t *testing.T) { //nolint:paralleltest // starts an API server and ends every child process of the binary after it
	tf := startTerraform(t)
	tf.configure(2, "")
	tf.apply()
	tf.unchanged()
	tf.newer.Store(true) // as after an automatic upgrade, which takes a running control plane
	tf.unchanged()
	tf.newer.Store(false)
	tf.exits(0, "state", "rm", "kubehenge_cluster.c")
	tf.says(tf.exits(1, "apply", "-auto-approve"), "already exists", "tofu import ADDRESS "+interfaceNamespace+"/made")
	tf.exits(0, "import", "kubehenge_cluster.c", interfaceNamespace+"/made")
	tf.apply()
	tf.unchanged()
	tf.sent(0, 0)
	tf.configure(3, "")
	tf.busy.Store(1)
	tf.apply()
	tf.unchanged()
	tf.sent(0, 1)
	tf.exits(0, "destroy", "-auto-approve")
	tf.sent(1, 1)
}

func TestIntegrationTerraformInterrupted(t *testing.T) { //nolint:paralleltest // starts an API server and ends every child process of the binary after it
	tf := startTerraform(t)
	tf.running.Store(false)
	tf.configure(2, `create = "3s", update = "3s"`)
	tf.exits(1, "apply", "-auto-approve")
	tf.running.Store(true)
	tf.says(tf.exits(1, "apply", "-auto-approve"), "already exists", "tofu untaint ADDRESS", "destroy -refresh=false")
	tf.sent(0, 0)
	tf.exits(0, "untaint", "kubehenge_cluster.c")
	tf.apply()
	tf.unchanged()
	tf.sent(0, 0)

	tf.configure(2, "")
	tf.apply("-replace=kubehenge_cluster.c")
	tf.sent(1, 0)

	tf.running.Store(false)
	tf.configure(3, `create = "3s", update = "3s"`)
	tf.exits(1, "apply", "-auto-approve")
	tf.running.Store(true)
	tf.apply()
	tf.unchanged()
	tf.sent(1, 1)

	for _, status := range []int{http.StatusUnauthorized, http.StatusForbidden, http.StatusNotFound} {
		tf.refuse.Store(int32(status)) //nolint:gosec // an HTTP status
		tf.exits(1, "plan")
	}
	tf.refuse.Store(0)
	tf.unchanged()
	tf.sent(1, 1)
	tf.exits(0, "destroy", "-auto-approve", "-refresh=false")
	tf.sent(2, 1)
}
