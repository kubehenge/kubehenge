// Command tofu stands in for OpenTofu in the appliance's tests: called with -chdir=<dir> it records
// its arguments and environment in <dir>/../fake-tofu.log and answers like OpenTofu. It is built
// without the race detector, whose runtime takes about a second to start on some systems.
package main

import (
	"encoding/json"
	"fmt"
	"os"
	"os/signal"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"
)

// raceFailures prints one error diagnostic for each letter of run, as a "race" apply reads them.
func raceFailures(run string) {
	const upid = "received an HTTP 500 response - Reason: got no worker upid - start worker failed"
	const (
		chart     = `module.management.helm_release.cluster_api_operator`
		unreached = `cannot patch \"capi-operator-serving-cert\" with kind Certificate: Internal error occurred: failed calling webhook \"webhook.cert-manager.io\": failed to call webhook: Post \"https://cert-manager-webhook.cert-manager.svc:443/validate?timeout=30s\": dial tcp 10.99.189.42:443: connect: `
		refused   = `cannot patch \"capi-operator-selfsigned-issuer\" with kind Issuer: admission webhook \"webhook.cert-manager.io\" denied the request: spec: Required value`
	)
	for _, c := range run {
		summary, address, detail := "Error downloading file from url", `module.management.proxmox_download_file.talos[\"pve\"]`, upid
		switch c {
		case 'v':
			summary, address = "Error creating VM", `module.management.proxmox_virtual_environment_vm.nodes[0]`
		case 'n':
			detail = "Could not download file, unexpected error: 404 Not Found"
		case 'w':
			summary, address, detail = "Error upgrading chart", chart, "Upgrade failed: "+unreached+"no route to host"
		case 'c':
			summary, address, detail = "Error upgrading chart", chart, "Upgrade failed: "+unreached+"connection refused"
		case 'r':
			summary, address, detail = "Error upgrading chart", chart, "Upgrade failed: "+refused
		case 'j':
			summary, address, detail = "Error upgrading chart", chart, "Upgrade failed: "+unreached+"no route to host && "+refused
		case 'o', 'm':
			code := map[rune]string{'o': "503: unavailable: service unavailable", 'm': "404: not found"}[c]
			summary, address, detail = "Error locating chart", `module.management.helm_release.proxmox_csi`, `Unable to locate chart oci://ghcr.io/example/charts/csi@sha256:bbd9: failed to perform \"FetchReference\" on source: GET \"https://ghcr.io/token\": response status code `+code
		case 'k':
			summary, address, detail = "Error upgrading chart", chart, `Kubernetes cluster unreachable: Get \"https://172.20.99.10:6443/version\": dial tcp 172.20.99.10:6443: connect: connection refused`
		}
		fmt.Printf(`{"@level":"error","@message":"Error: %s","type":"diagnostic","diagnostic":{"summary":"%s","detail":"%s","address":"%s"}}`+"\n", summary, summary, detail, address)
	}
}

// waitForInterrupt marks that it is applying, then writes its "state" once interrupted.
func waitForInterrupt(dir string) int {
	interrupted := make(chan os.Signal, 1)
	signal.Notify(interrupted, os.Interrupt)
	if err := os.WriteFile(filepath.Join(dir, "..", "applying"), nil, 0o600); err != nil {
		return 3
	}
	select {
	case <-interrupted:
		if err := os.WriteFile(filepath.Join(dir, "..", "state-flushed"), nil, 0o600); err != nil {
			return 3
		}
		return 1
	case <-time.After(30 * time.Second):
		return 4
	}
}

// accessStage prints what a targeted apply does. While <dir>/../hold-access is there, it waits for
// <dir>/../release, and an interrupt leaves <dir>/../access-cut.
func accessStage(dir string) int {
	// The stage writes no api_endpoint, which the full apply does.
	if err := os.WriteFile(filepath.Join(dir, "..", "no-endpoint"), nil, 0o600); err != nil {
		return 3
	}
	if _, err := os.Stat(filepath.Join(dir, "..", "hold-access")); err == nil {
		interrupt := make(chan os.Signal, 1)
		signal.Notify(interrupt, os.Interrupt)
		if err := os.WriteFile(filepath.Join(dir, "..", "holding-access"), nil, 0o600); err != nil {
			return 3
		}
		for deadline := time.Now().Add(30 * time.Second); time.Now().Before(deadline); {
			if _, err := os.Stat(filepath.Join(dir, "..", "release")); err == nil {
				break
			}
			select {
			case <-interrupt:
				_ = os.WriteFile(filepath.Join(dir, "..", "access-cut"), nil, 0o600)
				return 1
			case <-time.After(5 * time.Millisecond):
			}
		}
	}
	fmt.Println(`{"@level":"warn","@message":"Warning: Resource targeting is in effect","type":"diagnostic","diagnostic":{"summary":"Resource targeting is in effect","detail":"You are creating a plan with the -target option"}}`)
	fmt.Println(`{"@level":"info","@message":"Plan: 1 to add, 0 to change, 0 to destroy.","type":"change_summary"}`)
	fmt.Println(`{"@level":"info","@message":"proxmox_virtual_environment_role.audit: Creation complete after 0s","type":"apply_complete"}`)
	fmt.Println(`{"@level":"info","@message":"Apply complete! Resources: 1 added, 0 changed, 0 destroyed.","type":"change_summary"}`)
	return 0
}

// stateList lists what <dir>/../state-list holds, else one resource. As OpenTofu, it refuses a
// missing state file and a state the passphrase does not open. A destroyed one holds nothing.
func stateList(dir string) int {
	held, listed := os.ReadFile(filepath.Join(dir, "..", "state-list"))
	_, pushed := os.Stat(filepath.Join(dir, "..", "state-pushed"))
	_, kept := os.Stat(filepath.Join(dir, "terraform.tfstate"))
	if listed != nil && pushed != nil && kept != nil {
		fmt.Fprintln(os.Stderr, "Error: No state file was found")
		return 1
	}
	if !opens(dir) {
		return 1
	}
	if _, err := os.Stat(filepath.Join(dir, "..", "destroyed")); err == nil {
		return 0
	}
	if listed != nil {
		held = []byte("module.management.proxmox_virtual_environment_role.audit\n")
	}
	fmt.Print(string(held))
	return 0
}

var passphrase = regexp.MustCompile(`passphrase = "([^"]+)"`)

const talosconfig = "context: management\ncontexts:\n  management:\n    endpoints: [10.0.0.11, 10.0.0.12]\n"

// opens reports whether the state opens, which it does only with the passphrase the tests use, or
// with the key the first apply wrote it with, recorded in <dir>/../state-key.
func opens(dir string) bool {
	encryption := os.Getenv("TF_ENCRYPTION")
	key, _ := os.ReadFile(filepath.Join(dir, "..", "state-key"))
	if !strings.Contains(encryption, "correct horse battery staple") && (len(key) == 0 || !strings.Contains(encryption, string(key))) {
		fmt.Fprintln(os.Stderr, "Error: decryption failed")
		return false
	}
	return true
}

func main() {
	if len(os.Args) < 3 || !strings.HasPrefix(os.Args[1], "-chdir=") {
		os.Exit(2)
	}
	os.Exit(run(strings.TrimPrefix(os.Args[1], "-chdir="), os.Args[2:]))
}

func run(dir string, args []string) int {
	f, err := os.OpenFile(filepath.Join(dir, "..", "fake-tofu.log"), os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
	if err != nil {
		return 3
	}
	vars, _ := os.ReadFile(filepath.Join(dir, "terraform.tfvars.json"))
	var given struct {
		Settings struct {
			VersionOverrides map[string]string `json:"versionOverrides"`
		} `json:"settings"`
	}
	_ = json.Unmarshal(vars, &given)
	rec, _ := json.Marshal(map[string]any{"args": args, "env": os.Environ(), "overrides": given.Settings.VersionOverrides})
	_, _ = f.Write(append(rec, '\n'))
	_ = f.Close()
	switch args[0] {
	case "init":
		fmt.Println("OpenTofu has been initialised")
	case "apply":
		// A location's configuration, whose state a removal looks for.
		if raw, err := os.ReadFile(filepath.Join(dir, "main.tf")); err == nil && strings.Contains(string(raw), `module "account"`) {
			if err := os.WriteFile(filepath.Join(dir, "terraform.tfstate"), []byte("{}"), 0o600); err != nil {
				return 3
			}
		}
		// As OpenTofu, an apply writes its resources to the state as it goes, and its outputs only
		// once it ends.
		if err := os.WriteFile(filepath.Join(dir, "..", "state-pushed"), nil, 0o600); err != nil {
			return 3
		}
		if _, err := os.Stat(filepath.Join(dir, "..", "state-key")); err != nil {
			if m := passphrase.FindStringSubmatch(os.Getenv("TF_ENCRYPTION")); m != nil {
				_ = os.WriteFile(filepath.Join(dir, "..", "state-key"), []byte(m[1]), 0o600)
			}
		}
		// A targeted apply, which the first run makes for the talosconfig alone, creates only the
		// resources it names, so none of the full apply's behaviours below.
		if slices.ContainsFunc(args, func(arg string) bool { return strings.HasPrefix(arg, "-target=") }) {
			// The access stage, which a test holds with <dir>/../hold-access.
			if slices.ContainsFunc(args, func(arg string) bool { return strings.Contains(arg, ".proxmox_") }) {
				return accessStage(dir)
			}
			return 0
		}
		_ = os.Remove(filepath.Join(dir, "..", "no-endpoint"))
		if err := os.WriteFile(filepath.Join(dir, "..", "mid-apply"), nil, 0o600); err != nil {
			return 3
		}
		defer func() { _ = os.Remove(filepath.Join(dir, "..", "mid-apply")) }()
		// A "slow" apply runs until it is interrupted, then writes <dir>/../state-written as
		// OpenTofu writes its state, and fails.
		if strings.Contains(string(vars), `"slow"`) {
			interrupt := make(chan os.Signal, 1)
			signal.Notify(interrupt, os.Interrupt)
			// Said once it listens, so that a test interrupts it only from then on.
			fmt.Println(`{"@level":"info","@message":"Applying.","type":"log"}`)
			select {
			case <-interrupt:
				fmt.Println(`{"@level":"info","@message":"Interrupt received.","type":"log"}`)
				_ = os.WriteFile(filepath.Join(dir, "..", "state-written"), nil, 0o600)
			case <-time.After(30 * time.Second):
			}
			return 1
		}
		// A "held" apply runs until the test creates <dir>/../release.
		if strings.Contains(string(vars), `"held"`) {
			for deadline := time.Now().Add(30 * time.Second); ; time.Sleep(5 * time.Millisecond) {
				if _, err := os.Stat(filepath.Join(dir, "..", "release")); err == nil || time.Now().After(deadline) {
					break
				}
			}
		}
		fmt.Println(`{"@level":"info","@message":"proxmox_virtual_environment_vm.node[0]: Creation complete","type":"apply_complete"}`)
		// A line longer than the appliance reads, then a failure.
		if strings.Contains(string(vars), `"long"`) {
			fmt.Println(strings.Repeat("x", 5<<20))
			fmt.Println(`{"@level":"error","@message":"Error: no such node","type":"diagnostic"}`)
			return 1
		}
		if strings.Contains(string(vars), `"twofail"`) {
			fmt.Println(`{"@level":"error","@message":"Error: pool","type":"diagnostic","diagnostic":{"summary":"Unable to create pool","detail":"pool kubehenge exists"}}`)
			fmt.Println(`{"@level":"warning","@message":"Warning: x","type":"diagnostic","diagnostic":{"summary":"Careful","detail":"not an error"}}`)
			fmt.Println(`{"@level":"error","@message":"Error: image","type":"diagnostic","diagnostic":{"summary":"Unable to download","detail":"storage ceph lacks import"}}`)
			return 1
		}
		// An "interrupt" apply stands for a long one: it writes its state only when interrupted, as
		// OpenTofu does.
		if strings.Contains(string(vars), `"interrupt"`) {
			return waitForInterrupt(dir)
		}
		// A "stall" apply fails on etcd timing out a request while <dir>/../stalls holds stalls left,
		// one fewer each time.
		if strings.Contains(string(vars), `"stall"`) {
			left, _ := os.ReadFile(filepath.Join(dir, "..", "stalls"))
			if n := len(left); n > 0 {
				_ = os.WriteFile(filepath.Join(dir, "..", "stalls"), left[1:], 0o600)
				fmt.Println(`{"@level":"error","@message":"Error: Helm release error","type":"diagnostic","diagnostic":{"summary":"Helm release error","detail":"1 error occurred:\n\t* etcdserver: request timed out","address":"module.management.helm_release.kubehenge"}}`)
				return 1
			}
		}
		// A "race" apply fails with the errors of the first line left in <dir>/../races, which it
		// takes away: d for a download Proxmox VE did not start a task for, v for a VM's create it
		// did not, and n for a download that found no file.
		if strings.Contains(string(vars), `"race"`) {
			left, _ := os.ReadFile(filepath.Join(dir, "..", "races"))
			if run, rest, _ := strings.Cut(string(left), "\n"); run != "" {
				_ = os.WriteFile(filepath.Join(dir, "..", "races"), []byte(rest), 0o600)
				raceFailures(run)
				return 1
			}
		}
		if strings.Contains(string(vars), `"fail"`) {
			fmt.Println(`{"@level":"error","@message":"Error: no such node","type":"diagnostic","diagnostic":{"summary":"Error","detail":"node fail does not exist"}}`)
			return 1
		}
	case "plan":
		for _, arg := range args {
			if out, ok := strings.CutPrefix(arg, "-out="); ok {
				if err := os.WriteFile(filepath.Join(dir, out), []byte("plan"), 0o600); err != nil {
					return 3
				}
			}
		}
	case "show":
		// A test leaves the plan as `tofu show -json` prints it in <dir>/../plan.json.
		if _, err := os.Stat(filepath.Join(dir, args[len(args)-1])); err != nil {
			fmt.Fprintln(os.Stderr, "Error: no saved plan")
			return 1
		}
		shown, err := os.ReadFile(filepath.Join(dir, "..", "plan.json"))
		if err != nil {
			shown = []byte(`{"resource_changes":[]}`)
		}
		fmt.Print(string(shown))
	case "state":
		// A test lists what the state holds in <dir>/../state-list.
		if len(args) > 1 && args[1] == "list" {
			return stateList(dir)
		}
		// What a test finds in <dir>/../state-rm is what was taken out of the state.
		if len(args) > 1 && args[1] == "rm" {
			f, err := os.OpenFile(filepath.Join(dir, "..", "state-rm"), os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
			if err != nil {
				return 3
			}
			_, _ = f.WriteString(strings.Join(args[2:], "\n") + "\n")
			_ = f.Close()
		}
		// The state an apply has written holds the module's client configuration, or what a test
		// left in <dir>/../pulled-state.json.
		if _, err := os.Stat(filepath.Join(dir, "..", "state-pushed")); err == nil && len(args) > 1 && args[1] == "pull" {
			if !opens(dir) {
				return 1
			}
			pulled, err := os.ReadFile(filepath.Join(dir, "..", "pulled-state.json"))
			if err != nil {
				pulled, _ = json.Marshal(map[string]any{"version": 4, "resources": []any{map[string]any{
					"module": "module.management", "mode": "data", "type": "talos_client_configuration", "name": "this",
					"instances": []any{map[string]any{"attributes": map[string]any{"talos_config": talosconfig}}},
				}}})
			}
			fmt.Print(string(pulled))
		}
	case "output":
		if !opens(dir) {
			return 1
		}
		// A destroy that ended leaves a state without outputs, which a test marks with <dir>/../destroyed.
		if _, err := os.Stat(filepath.Join(dir, "..", "destroyed")); err == nil {
			fmt.Fprintf(os.Stderr, "Error: Output %q not found\n", args[len(args)-1])
			return 1
		}
		if _, err := os.Stat(filepath.Join(dir, "..", "mid-apply")); err == nil {
			fmt.Print("\nWarning: No outputs found\n\nThe state file either has no outputs defined, or all the defined outputs\nare empty.\n")
			return 0
		}
		switch args[len(args)-1] {
		case "-json":
			fmt.Print(`{"cluster_api":{"value":"capmox@pve!t=c"},"provisioner":{"value":"kubehenge@pve!t=p"},"ha":{"value":""},` +
				`"restore":{"value":""},"builder":{"value":"builder@pve!t=b"}}`)
		case "kubeconfig":
			// A test that serves the cluster's API leaves the kubeconfig for it in
			// <dir>/../admin.kubeconfig.
			if admin, err := os.ReadFile(filepath.Join(dir, "..", "admin.kubeconfig")); err == nil {
				fmt.Print(string(admin))
				break
			}
			fmt.Print("admin-kubeconfig")
		case "api_endpoint":
			if _, err := os.Stat(filepath.Join(dir, "..", "no-endpoint")); err == nil {
				fmt.Fprintln(os.Stderr, `Error: Output "api_endpoint" not found`)
				return 1
			}
			fmt.Print("https://10.0.0.20:6443")
		case "talosconfig":
			fmt.Print(talosconfig)
		}
	}
	return 0
}
