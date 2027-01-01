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

const nodeVMAddress = moduleAddress + "proxmox_virtual_environment_vm.node"

const planFile = "kubehenge.tfplan"

const protectAgainTimeout = time.Minute

type managementVM struct {
	ID   int    `json:"vm_id"`
	Name string `json:"name"`
}

type protection int

const (
	unprotected protection = 0
	protected   protection = 1
)

const protectionOption = "protection"

type plannedChange struct {
	Address string       `json:"address"`
	Change  changeAction `json:"change"`
}

type changeAction struct {
	Actions []string   `json:"actions"`
	Before  *plannedVM `json:"before"`
}

const applyAttempts = 3

const etcdStallPause = 30 * time.Second

var etcdStalls = []string{
	"etcdserver: request timed out",
	"etcdserver: leader changed",
	"etcdserver: no leader",
	"etcdserver: too many requests",
}

func etcdStalled(err error) bool {
	return slices.ContainsFunc(etcdStalls, func(s string) bool { return strings.Contains(err.Error(), s) })
}

func downloadRaced(d string) bool {
	return strings.Contains(d, "got no worker upid") && strings.Contains(d, "Error downloading file from url")
}

func webhookStarting(d string) bool {
	return !slices.ContainsFunc(strings.Split(d, " && "), func(part string) bool {
		return !strings.Contains(part, "failed calling webhook") ||
			!strings.Contains(part, "connect: no route to host") && !strings.Contains(part, "connect: connection refused")
	})
}

func registryUnavailable(d string) bool {
	return strings.Contains(d, "Error locating chart") && registryServerError.MatchString(d)
}

var registryServerError = regexp.MustCompile(`status code 5\d\d`)

func everyDiagnostic(err error, is func(string) bool) bool {
	var f *tofuError
	if !errors.As(err, &f) || len(f.diagnostics) == 0 {
		return false
	}
	return !slices.ContainsFunc(f.diagnostics, func(d string) bool { return !is(d) })
}

func (a *Appliance) applyPlanned(ctx context.Context, j *Job, env []string, t *pve.Ticket, check moveCheck, args ...string) error {
	pause := etcdStallPause
	if a.stallPause != 0 {
		pause = a.stallPause
	}
	for attempt := 1; ; attempt++ {
		err := a.applyOnce(ctx, j, env, t, check, args...)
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

type plannedVM struct {
	managementVM

	Protection  bool   `json:"protection"`
	Description string `json:"description"`
}

const csiLiftedMarker = "proxmox-csi-plugin lifted this VM's protection to detach a volume and sets it again."

func (a *Appliance) applyOnce(ctx context.Context, j *Job, env []string, t *pve.Ticket, check moveCheck, args ...string) error {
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
	}
	if shown, err = a.accessFirst(ctx, j, env, shown, args...); err != nil {
		return err
	}
	deleted, unprotectedVMs, err := plannedNodeVMs(shown)
	if err != nil {
		return err
	}
	waited, err := check.run(ctx)
	if err != nil {
		return err
	}
	if waited {
		return a.applyOnce(ctx, j, env, t, check, args...)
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

func (a *Appliance) planAndShow(ctx context.Context, j *Job, env []string, args ...string) ([]byte, error) {
	plan := append([]string{"plan", "-input=false", "-json", "-out=" + planFile}, args...)
	if err := a.tofu(ctx, j, env, jsonMessage, plan...); err != nil {
		return nil, err
	}
	return a.read(ctx, env, "show", "-json", planFile)
}

const accessTimeout = 2 * time.Minute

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

func stageMessage(line string) string {
	var m tofuMessage
	if json.Unmarshal([]byte(line), &m) == nil &&
		(m.Type == "change_summary" || m.Type == diagnosticLine && m.Level != "error") {
		return ""
	}
	return jsonMessage(line)
}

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

const liftAttempts = 3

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
