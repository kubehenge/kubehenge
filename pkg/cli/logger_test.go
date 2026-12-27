package cli

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"k8s.io/client-go/tools/clientcmd"
	clientcmdapi "k8s.io/client-go/tools/clientcmd/api"
	ctrl "sigs.k8s.io/controller-runtime"
)

const loggerArgs = "KUBEHENGE_TEST_LOGGER_ARGS"

// noticeDelay is past the 30 seconds after which controller-runtime says no logger was set.
const noticeDelay = 31 * time.Second

// TestLoggerProcess is the program the tests below run: a command through Execute, then a
// controller-runtime line. A process takes one logger, so each command needs its own.
//
//nolint:paralleltest // it only runs on its own, in a process of its own
func TestLoggerProcess(t *testing.T) {
	var args []string
	if err := json.Unmarshal([]byte(os.Getenv(loggerArgs)), &args); err != nil {
		t.Skip("run by the logger tests")
	}
	root := NewRoot()
	root.SetArgs(args)
	if err := Execute(context.Background(), root); err != nil {
		fmt.Fprintln(os.Stderr, "command:", err)
	}
	if args[0] == "version" {
		time.Sleep(noticeDelay)
	}
	ctrl.Log.WithName("probe").Info("a line")
}

// runForLogger runs args in a process of its own and returns what it wrote to stderr.
func runForLogger(t *testing.T, args ...string) string {
	t.Helper()
	encoded, err := json.Marshal(args)
	if err != nil {
		t.Fatal(err)
	}
	kubeconfig := filepath.Join(t.TempDir(), "kubeconfig")
	config := clientcmdapi.NewConfig()
	config.Clusters["none"] = &clientcmdapi.Cluster{Server: "http://127.0.0.1:1"}
	config.Contexts["none"] = &clientcmdapi.Context{Cluster: "none"}
	config.CurrentContext = "none"
	if err = clientcmd.WriteToFile(*config, kubeconfig); err != nil {
		t.Fatal(err)
	}
	var stderr strings.Builder
	cmd := exec.CommandContext(t.Context(), os.Args[0], "-test.run=^TestLoggerProcess$") //nolint:gosec // the test binary itself
	cmd.Env = append(os.Environ(), loggerArgs+"="+string(encoded), "KUBECONFIG="+kubeconfig, "KUBEHENGE_PROXMOX_URL=https://127.0.0.1:1", "KUBEHENGE_PROXMOX_TOKEN="+testToken)
	cmd.Stderr = &stderr
	if err = cmd.Run(); err != nil {
		t.Fatalf("%v: %s", err, stderr.String())
	}
	return stderr.String()
}

func TestServiceCommandsKeepTheirLogger(t *testing.T) {
	t.Parallel()
	ca := filepath.Join(t.TempDir(), "ca.pem")
	if err := os.WriteFile(ca, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	const chart = "https://charts.example.test/chart:1.0.0" + chartDigest
	charts := []string{
		"ccm", "csi", "snapshot-controller", "cilium", "calico", "headlamp", "cert-manager", "rancher", "monitoring", "loki", "alloy", "velero",
		"kyverno", "kyverno-policies", "istio", "istio-base", "istio-cni", "istio-ztunnel", "traefik", "metallb", "kube-vip",
		"kube-vip-cloud-provider", "argocd", "flux-operator",
	}
	controller := append(make([]string, 0, 15+len(charts)),
		"controller", "--proxmox-ca="+ca, "--class-namespace=kubehenge-system", "--rancher-kubernetes=34-37", "--flux-version=2.0.0",
		"--kube-rbac-proxy-image=ghcr.io/example/proxy:v1"+chartDigest, "--kube-vip-image=ghcr.io/example/vip:v1"+chartDigest,
		"--rancher-turtles-image=docker.io/example/turtles:v1"+chartDigest, "--rancher-cluster-api-image=registry.example.test/example/capi:v1"+chartDigest,
		"--alloy-image=docker.io/example/alloy:v1"+chartDigest, "--velero-image=docker.io/example/velero:v1"+chartDigest,
		"--velero-plugin-image=docker.io/example/plugin:v1"+chartDigest, "--calico-images=quay.io/calico/node:v3.33.0"+chartDigest,
		"--autoscaler-images=registry.k8s.io/autoscaling/cluster-autoscaler:v1.36.1"+chartDigest,
	)
	for _, name := range charts {
		controller = append(controller, "--"+name+"-chart="+chart)
	}
	for name, args := range map[string][]string{
		"controller": controller,
		// Each stops on its own, after it has set its logger.
		"serve": {"serve", "--demo", "--demo-time=never"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			if got := runForLogger(t, args...); !strings.Contains(got, `"msg":"a line"`) {
				t.Errorf("no controller-runtime line on stderr: %s", got)
			}
		})
	}
}

func TestOtherCommandsPrintNoLoggerNotice(t *testing.T) {
	t.Parallel()
	if got := runForLogger(t, "version"); got != "" {
		t.Errorf("stderr carries %q", got)
	}
}
