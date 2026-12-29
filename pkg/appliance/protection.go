package appliance

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/luthermonson/go-proxmox"

	"github.com/kubehenge/kubehenge/pkg/pve"
)

// nodeVMAddress is the management node VMs' resource, as the root config's state names it.
const nodeVMAddress = moduleAddress + "proxmox_virtual_environment_vm.node"

// planFile is the plan each apply runs, in the working directory and encrypted as the state is.
const planFile = "kubehenge.tfplan"

// protectAgainTimeout bounds setting protection again after a failed apply, which runs on after
// the job's own context has ended.
const protectAgainTimeout = time.Minute

// managementVM is a management node VM as Proxmox VE knows it.
type managementVM struct {
	ID   int    `json:"vm_id"`
	Name string `json:"name"`
}

// protection is the value of a VM's protection flag in Proxmox VE's configuration.
type protection int

const (
	unprotected protection = 0
	protected   protection = 1
)

// protectionOption is the protection flag's key in a VM's configuration.
const protectionOption = "protection"

// plannedChange is one resource's change in a plan, as `tofu show -json` prints it.
type plannedChange struct {
	Address string       `json:"address"`
	Change  changeAction `json:"change"`
}

type changeAction struct {
	Actions []string   `json:"actions"`
	Before  *plannedVM `json:"before"`
}

// applyAttempts bounds the runs applyPlanned makes while each fails on etcd timing out a request.
// Storage that holds etcd's syncs for seconds fails a request now and then. The next run carries on
// from the state the last one wrote.
const applyAttempts = 3

// etcdStallPause is the wait before planning again after etcd timed out a request.
const etcdStallPause = 30 * time.Second

// etcdStalls are etcd's errors for a request it could not commit in time, as the API server passes
// them on. Anything else fails the run at once.
var etcdStalls = []string{
	"etcdserver: request timed out",
	"etcdserver: leader changed",
	"etcdserver: no leader",
	"etcdserver: too many requests",
}

// etcdStalled reports whether err names one of etcd's timing errors.
func etcdStalled(err error) bool {
	return slices.ContainsFunc(etcdStalls, func(s string) bool { return strings.Contains(err.Error(), s) })
}

// downloadRaced reports whether d is Proxmox VE failing to start a file download's task. Its
// fork_worker reads the new worker's ID once and gives up when a SIGCHLD of another task ending
// cuts the read off, which an apply's parallel requests make likely. A download makes nothing
// before its worker runs, so it is safe to run again. A VM's create leaves its configuration
// locked, so a run with one fails, as does one with any other error.
func downloadRaced(d string) bool {
	return strings.Contains(d, "got no worker upid") && strings.Contains(d, "Error downloading file from url")
}

// webhookStarting reports whether every error in d is the API server failing to reach an admission
// webhook. That happens while the webhook's pod starts again after its node restarted, as in a
// Talos upgrade. Helm's wait passes then, on readiness left from before the restart. Helm joins a
// release's errors with " && ", so each part has to match. The failed release's next plan upgrades
// it again, so running again is safe.
func webhookStarting(d string) bool {
	return !slices.ContainsFunc(strings.Split(d, " && "), func(part string) bool {
		return !strings.Contains(part, "failed calling webhook") ||
			!strings.Contains(part, "connect: no route to host") && !strings.Contains(part, "connect: connection refused")
	})
}

// registryUnavailable reports whether d is Helm failing to fetch a chart because its registry
// answered with a server error. Nothing is changed before the chart is found, so running again is
// safe. A registry's 4xx, such as a chart that is not there, fails the run.
func registryUnavailable(d string) bool {
	return strings.Contains(d, "Error locating chart") && registryServerError.MatchString(d)
}

var registryServerError = regexp.MustCompile(`status code 5\d\d`)

// everyDiagnostic reports whether err is a tofu run with errors, all of which match is.
func everyDiagnostic(err error, is func(string) bool) bool {
	var f *tofuError
	if !errors.As(err, &f) || len(f.diagnostics) == 0 {
		return false
	}
	return !slices.ContainsFunc(f.diagnostics, func(d string) bool { return !is(d) })
}

// applyPlanned runs applyOnce, and again up to applyAttempts in all while a run fails on etcd timing
// out a request, on Proxmox VE not starting a download's task, on a webhook not answering yet, or on
// a chart registry's outage.
func (a *Appliance) applyPlanned(ctx context.Context, j *Job, env []string, t *pve.Ticket, args ...string) error {
	pause := etcdStallPause
	if a.stallPause != 0 {
		pause = a.stallPause
	}
	for attempt := 1; ; attempt++ {
		err := a.applyOnce(ctx, j, env, t, args...)
		var why string
		switch {
		case err == nil:
			return nil
		case etcdStalled(err):
			why = "etcd timed out a request, which slow storage causes"
		case everyDiagnostic(err, downloadRaced):
			why = "Proxmox VE did not start a download's task, which another task ending at that moment causes"
		case everyDiagnostic(err, webhookStarting):
			why = "a webhook in the management cluster did not answer, which its pod restarting with its node causes"
		case everyDiagnostic(err, registryUnavailable):
			why = "a chart registry answered with a server error"
		}
		if why == "" || attempt == applyAttempts {
			return err
		}
		j.Add(fmt.Sprintf("%s. Running again in %s, attempt %d of %d", why, pause, attempt+1, applyAttempts))
		select {
		case <-ctx.Done():
			if errors.Is(context.Cause(ctx), ErrServiceStopped) {
				return fmt.Errorf("tofu apply: interrupted as %w, so run it again: %w", ErrServiceStopped, err)
			}
			return err
		case <-time.After(pause):
		}
	}
}

// plannedVM is a node VM as the plan's refresh found it.
type plannedVM struct {
	managementVM

	Protection  bool   `json:"protection"`
	Description string `json:"description"`
}

// csiLiftedMarker ends the description of a node VM whose protection the management cluster's CSI
// plugin has lifted to detach a volume (scripts/proxmox-csi-patches). The plugin sets the
// protection again while the marker is there, so the appliance leaves such a VM to it, and takes
// the marker off when it lifts the protection itself, so that the plugin no longer sets it.
const csiLiftedMarker = "proxmox-csi-plugin lifted this VM's protection to detach a volume and sets it again."

// applyOnce plans with args, lifts the protection of exactly the node VMs that plan replaces or
// destroys, and applies that same plan. An in-place change lifts nothing. A failed apply sets
// protection again on each lifted VM that is still there, so that no run leaves one unprotected.
// The module leaves protection to the appliance, so each run first sets it again on every other
// node VM found without it, as a run cut off after a lift leaves one. A VM whose protection the CSI
// plugin lifted for a detach is the plugin's to protect again. The apply that bootstraps the
// cluster runs beside watchFirstEtcd.
func (a *Appliance) applyOnce(ctx context.Context, j *Job, env []string, t *pve.Ticket, args ...string) error {
	defer func() { _ = os.Remove(filepath.Join(a.workdir(), planFile)) }()
	shown, err := a.planAndShow(ctx, j, env, args...)
	if err != nil {
		return err
	}
	if ctx.Value(accessFrozen{}) != nil {
		changes, accessErr := changesAccess(shown)
		if accessErr != nil {
			return accessErr
		}
		if changes {
			return ErrNeedsAdministrator
		}
		if err = refuseNewNodeVMs(shown); err != nil {
			return err
		}
	}
	if shown, err = a.accessFirst(ctx, j, env, shown, args...); err != nil {
		return err
	}
	deleted, unprotectedVMs, err := plannedNodeVMs(shown)
	if err != nil {
		return err
	}
	for _, vm := range unprotectedVMs {
		j.Add(fmt.Sprintf("Setting the protection of VM %d (%s), found without it, again", vm.ID, vm.Name))
		if err := a.setProtection(ctx, t, vm, protected); err != nil {
			return fmt.Errorf("VM %d (%s) is without protection, set it with qm set %d --protection 1: %w", vm.ID, vm.Name, vm.ID, err)
		}
	}
	var lifted []managementVM
	for _, vm := range deleted {
		j.Add(fmt.Sprintf("Lifting the protection of VM %d (%s), which this run replaces or removes", vm.ID, vm.Name))
		if err := a.setProtection(ctx, t, vm, unprotected); err != nil {
			return errors.Join(fmt.Errorf("lifting the protection of VM %d: %w", vm.ID, err), a.protectAgain(ctx, j, t, lifted))
		}
		lifted = append(lifted, vm)
	}
	if err := a.clearReleases(ctx, j, env, shown); err != nil {
		j.Add("Clearing what an unfinished run left of a Helm release failed: " + err.Error())
	}
	stopWatch := func() {}
	if createsCluster(shown) {
		stopWatch = a.watchFirstEtcd(ctx, j, env, shown)
	}
	applied := a.tofu(ctx, j, env, jsonMessage, "apply", "-auto-approve", "-input=false", "-json", planFile)
	stopWatch()
	if applied != nil {
		return errors.Join(applied, a.protectAgain(ctx, j, t, lifted))
	}
	return nil
}

// planAndShow plans with args into planFile and returns the plan as `tofu show -json` prints it.
func (a *Appliance) planAndShow(ctx context.Context, j *Job, env []string, args ...string) ([]byte, error) {
	plan := append([]string{"plan", "-input=false", "-json", "-out=" + planFile}, args...)
	if err := a.tofu(ctx, j, env, jsonMessage, plan...); err != nil {
		return nil, err
	}
	return a.read(ctx, env, "show", "-json", planFile)
}

// accessTimeout bounds the access stage, which a cancel and a service stop wait for.
const accessTimeout = 2 * time.Minute

// accessFirst makes the access shown creates in a stage of its own, and returns the plan the full
// apply then runs.
func (a *Appliance) accessFirst(ctx context.Context, j *Job, env []string, shown []byte, args ...string) ([]byte, error) {
	targets, err := newAccess(shown)
	if err != nil || len(targets) == 0 {
		return shown, err
	}
	if err := a.makeAccess(ctx, j, env, targets); err != nil {
		return nil, err
	}
	return a.planAndShow(ctx, j, env, args...)
}

// makeAccess applies targets alone and lets a cancel wait for it. An interrupt cuts the provider's
// requests, Proxmox VE still finishes them, and the next apply fails on a role that already exists.
func (a *Appliance) makeAccess(ctx context.Context, j *Job, env, targets []string) error {
	j.Add("Creating the Proxmox VE users, roles and permissions first. A cancel waits for this step")
	stage, cancel := context.WithTimeout(context.WithoutCancel(ctx), tofuGrace+accessTimeout)
	defer cancel()
	args := append([]string{tofuApply, "-input=false", "-json", "-auto-approve"}, targets...)
	err := a.tofu(stage, j, env, stageMessage, args...)
	cause := context.Cause(ctx)
	switch {
	case cause == nil:
		return err
	case err != nil:
		return fmt.Errorf("%w, so run it again: %w", cause, err)
	}
	return fmt.Errorf("%w, so run it again", cause)
}

// stageMessage is jsonMessage without the access stage's summaries, which the run's progress would
// read as its own end, and its warnings, which are about -target or come again with the full apply.
func stageMessage(line string) string {
	var m tofuMessage
	if json.Unmarshal([]byte(line), &m) == nil &&
		(m.Type == "change_summary" || m.Type == diagnosticLine && m.Level != "error") {
		return ""
	}
	return jsonMessage(line)
}

// plannedNodeVMs lists, of the node VMs a plan, as `tofu show -json` prints it, holds, those it
// deletes, by a replace or a destroy, and of the others those its refresh found unprotected
// without the CSI plugin's marker.
func plannedNodeVMs(shown []byte) ([]managementVM, []managementVM, error) {
	var plan struct {
		ResourceChanges []plannedChange `json:"resource_changes"`
	}
	if err := json.Unmarshal(shown, &plan); err != nil {
		return nil, nil, fmt.Errorf("reading the plan: %w", err)
	}
	var deleted, unprotectedVMs []managementVM
	for _, rc := range plan.ResourceChanges {
		vm := rc.Change.Before
		switch {
		case !strings.HasPrefix(rc.Address, nodeVMAddress+"[") || vm == nil:
		case slices.Contains(rc.Change.Actions, "delete"):
			deleted = append(deleted, vm.managementVM)
		case !vm.Protection && !strings.Contains(vm.Description, csiLiftedMarker):
			unprotectedVMs = append(unprotectedVMs, vm.managementVM)
		}
	}
	return deleted, unprotectedVMs, nil
}

// protectAgain sets protection on the lifted VMs after a failed apply. One that the apply removed
// is passed by.
func (a *Appliance) protectAgain(ctx context.Context, j *Job, t *pve.Ticket, lifted []managementVM) error {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), protectAgainTimeout)
	defer cancel()
	var errs []error
	for _, vm := range lifted {
		j.Add(fmt.Sprintf("Setting the protection of VM %d (%s) again", vm.ID, vm.Name))
		if err := a.setProtection(ctx, t, vm, protected); err != nil {
			errs = append(errs, fmt.Errorf("VM %d (%s) is left without protection, set it with qm set %d --protection 1: %w", vm.ID, vm.Name, vm.ID, err))
		}
	}
	return errors.Join(errs...)
}

// setProtection sets or lifts a management VM's protection with the ticket, on whichever node it
// runs on now, as HA may have moved it. A VM that is gone, or whose ID another VM has taken since,
// is passed by. A lift also takes the CSI plugin's marker off, in the same change and against the
// configuration it was read from, so that a detach in flight leaves the protection off.
func (a *Appliance) setProtection(ctx context.Context, t *pve.Ticket, vm managementVM, value protection) error {
	if a.protect != nil {
		return a.protect(ctx, t, vm, value)
	}
	c, err := pve.ConnectSession(pve.Config{URL: a.ProxmoxURL, CAFile: a.ProxmoxCAFile, Insecure: a.ProxmoxInsecure}, t)
	if err != nil {
		return err //nolint:wrapcheck // the caller names the VM
	}
	var vms []struct {
		VMID int    `json:"vmid"`
		Name string `json:"name"`
		Node string `json:"node"`
		Type string `json:"type"`
	}
	if err := c.Get(ctx, "/cluster/resources?type=vm", &vms); err != nil {
		return fmt.Errorf("listing the VMs: %w", err)
	}
	for _, v := range vms {
		if v.VMID != vm.ID || v.Type != "qemu" || v.Name != vm.Name {
			continue
		}
		path := fmt.Sprintf("/nodes/%s/qemu/%d/config", url.PathEscape(v.Node), v.VMID)
		if value == unprotected {
			return liftProtection(ctx, c, path)
		}
		if err := c.Put(ctx, path, map[string]any{protectionOption: int(value)}, nil); err != nil {
			return fmt.Errorf("setting protection=%d: %w", value, err)
		}
		return nil
	}
	return nil
}

// liftAttempts bounds lifting a VM's protection while the CSI plugin changes its configuration.
const liftAttempts = 3

// liftProtection lifts the protection of the VM whose configuration is at path, taking the CSI
// plugin's marker off with it. The digest makes Proxmox VE refuse the change when the plugin
// changed the configuration since it was read, and the lift is tried again on the new one.
func liftProtection(ctx context.Context, c *proxmox.Client, path string) error {
	var err error
	for range liftAttempts {
		var config struct {
			Digest      string `json:"digest"`
			Description string `json:"description"`
		}
		if err = c.Get(ctx, path, &config); err != nil {
			return fmt.Errorf("reading the configuration: %w", err)
		}
		change := map[string]any{protectionOption: int(unprotected), "digest": config.Digest}
		if strings.Contains(config.Description, csiLiftedMarker) {
			description := strings.ReplaceAll(strings.ReplaceAll(config.Description, "\n"+csiLiftedMarker, ""), csiLiftedMarker, "")
			if description == "" {
				change["delete"] = "description"
			} else {
				change["description"] = description
			}
		}
		if err = c.Put(ctx, path, change, nil); err == nil {
			return nil
		}
	}
	return fmt.Errorf("setting protection=0: %w", err)
}
