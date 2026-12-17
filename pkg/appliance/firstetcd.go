package appliance

import (
	"cmp"
	"context"
	"encoding/json"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/kubehenge/kubehenge/pkg/provisioner"
)

const clusterAddress = moduleAddress + "talos_cluster.this"

const nodeModuleAddress = moduleAddress + "module.talos_node_"

const firstEtcdPoll = 20 * time.Second

func (a *Appliance) etcdStartsPath() string { return filepath.Join(a.workdir(), "etcd-starts.json") }

func (a *Appliance) freshEtcdStarts() error {
	saved, err := readJSONFile[map[string]provisioner.EtcdStart](a.etcdStartsPath())
	if err != nil {
		return nil //nolint:nilerr // the watch starts from no count then too
	}
	for address, s := range *saved {
		(*saved)[address] = provisioner.EtcdStart{Boot: s.Boot, Bootstrapped: s.Bootstrapped, Ran: s.Ran}
	}
	return writeJSONFile(a.etcdStartsPath(), *saved)
}

func createsCluster(shown []byte) bool {
	var plan struct {
		ResourceChanges []nodeChange `json:"resource_changes"`
	}
	_ = json.Unmarshal(shown, &plan)
	creates := false
	for _, rc := range plan.ResourceChanges {
		switch {
		case rc.Address == clusterAddress:
			creates = slices.Contains(rc.Change.Actions, "create")
		case !strings.HasPrefix(rc.Address, nodeVMAddress+"[") && !strings.HasPrefix(rc.Address, nodeModuleAddress):
		case rc.configuresInPlace():
		case slices.ContainsFunc(rc.Change.Actions, func(action string) bool { return action != "create" && action != "no-op" }):
			return false
		}
	}
	return creates
}

type nodeChange struct {
	Address string      `json:"address"`
	Change  imageChange `json:"change"`
}

type imageChange struct {
	Actions []string    `json:"actions"`
	Before  *talosImage `json:"before"`
	After   *talosImage `json:"after"`
}

type talosImage struct {
	Image string `json:"image"`
}

func (c nodeChange) configuresInPlace() bool {
	before, after := c.Change.Before, c.Change.After
	return strings.HasPrefix(c.Address, nodeModuleAddress) && strings.HasSuffix(c.Address, ".talos_machine.this") &&
		slices.Equal(c.Change.Actions, []string{"update"}) &&
		before != nil && after != nil && before.Image != "" && before.Image == after.Image
}

type pulledResource struct {
	Module    string           `json:"module"`
	Mode      string           `json:"mode"`
	Type      string           `json:"type"`
	Name      string           `json:"name"`
	Instances []pulledInstance `json:"instances"`
}

type pulledInstance struct {
	Attributes clientConfiguration `json:"attributes"`
}

type clientConfiguration struct {
	TalosConfig string `json:"talos_config"`
}

func stateTalosconfig(pulled []byte) []byte {
	var state struct {
		Resources []pulledResource `json:"resources"`
	}
	if json.Unmarshal(pulled, &state) != nil {
		return nil
	}
	for _, r := range state.Resources {
		if r.Module+"."+r.Mode+"."+r.Type+"."+r.Name == talosconfigAddress && len(r.Instances) == 1 {
			return []byte(r.Instances[0].Attributes.TalosConfig)
		}
	}
	return nil
}

const talosconfigAddress = moduleAddress + "data.talos_client_configuration.this"

type shownModule struct {
	Resources    []shownResource `json:"resources"`
	ChildModules []shownModule   `json:"child_modules"`
}

type shownResource struct {
	Address string              `json:"address"`
	Values  clientConfiguration `json:"values"`
}

type shownValues struct {
	RootModule shownModule `json:"root_module"`
}

type shownState struct {
	Values shownValues `json:"values"`
}

func planTalosconfig(shown []byte) []byte {
	var plan struct {
		PriorState shownState `json:"prior_state"`
	}
	if json.Unmarshal(shown, &plan) != nil {
		return nil
	}
	modules := []shownModule{plan.PriorState.Values.RootModule}
	for len(modules) > 0 {
		m := modules[0]
		modules = append(modules[1:], m.ChildModules...)
		for _, r := range m.Resources {
			if r.Address == talosconfigAddress && r.Values.TalosConfig != "" {
				return []byte(r.Values.TalosConfig)
			}
		}
	}
	return nil
}

// Talos does not start a Failed etcd again by itself, and the apply would wait for it until its time ran out.
func (a *Appliance) watchFirstEtcd(ctx context.Context, j *Job, env []string, shown []byte) func() {
	if a.Talos == nil {
		return func() {}
	}
	ctx, cancel := context.WithCancel(ctx)
	done := make(chan struct{})
	go func() {
		defer close(done)
		a.firstEtcd(ctx, j, env, shown)
	}()
	return func() {
		cancel()
		<-done
	}
}

func (a *Appliance) firstEtcd(ctx context.Context, j *Job, env []string, shown []byte) {
	for {
		select {
		case <-ctx.Done():
			return
		case <-time.After(cmp.Or(a.etcdPoll, firstEtcdPoll)):
		}
		// The plan holds the client configuration only when OpenTofu read it while planning. Otherwise the state holds the last apply's until the apply ends.
		admin := planTalosconfig(shown)
		if admin == nil {
			pulled, err := a.read(ctx, env, "state", "pull")
			if err != nil {
				continue
			}
			admin = stateTalosconfig(pulled)
		}
		nodes, err := provisioner.TalosEndpoints(admin)
		if err != nil {
			continue
		}
		starts := map[string]provisioner.EtcdStart{}
		if saved, err := readJSONFile[map[string]provisioner.EtcdStart](a.etcdStartsPath()); err == nil {
			starts = *saved
		}
		a.Talos.StartFirstEtcd(ctx, admin, nodes, starts, func() error { return writeJSONFile(a.etcdStartsPath(), starts) }, j.Add)
	}
}
