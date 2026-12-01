package cli

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"

	"github.com/spf13/pflag"
)

// machineFlags are pool set's flags for the size of a pool's machines, named as the interface's fields.
type machineFlags struct {
	cores, memoryGiB, diskGiB int
	inherit                   bool
	flags                     *pflag.FlagSet
}

func (m *machineFlags) register(f *pflag.FlagSet) {
	m.flags = f
	f.IntVar(&m.cores, "cores", 0, "the cores of each of the pool's machines")
	f.IntVar(&m.memoryGiB, "memory-gib", 0, "the memory of each of the pool's machines, in GiB")
	f.IntVar(&m.diskGiB, "disk-gib", 0, "the disk of each of the pool's machines, in GiB, which can only grow")
	f.BoolVar(&m.inherit, "cluster-size", false, "give the pool the cluster's worker machine size again")
}

// sized are the size fields given, by the interface's names and in its units.
func (m *machineFlags) sized() map[string]any {
	out := map[string]any{}
	if m.flags.Changed("cores") {
		out["cores"] = m.cores
	}
	if m.flags.Changed("memory-gib") {
		out["memoryMiB"] = m.memoryGiB * 1024
	}
	if m.flags.Changed("disk-gib") {
		out["diskGiB"] = m.diskGiB
	}
	return out
}

func (m *machineFlags) any() bool { return m.inherit || len(m.sized()) > 0 }

func (m *machineFlags) valid() bool { return !m.inherit || len(m.sized()) == 0 }

// withSize puts the pool's new machine size in a pool change. The size fields left out keep the
// pool's own, or the cluster's worker machine size where the pool has none, as the interface's form
// starts from them. The server checks the size against the class's least.
func (o *clusterOptions) withSize(ctx context.Context, cluster, pool string, m *machineFlags, req map[string]any) error {
	if !m.any() {
		return nil
	}
	change := req["pools"].(map[string]any)[pool].(map[string]any) //nolint:forcetypeassert // poolRequest built it
	if m.inherit {
		change["machine"] = nil
		return nil
	}
	path, err := o.clusterPath(ctx, cluster)
	if err != nil {
		return err
	}
	body, err := o.call(ctx, http.MethodGet, path, nil)
	if err != nil {
		return err
	}
	var view struct {
		WorkerPools []struct {
			poolName
			Machine map[string]any `json:"machine"`
		} `json:"workerPools"`
		Variables map[string]json.RawMessage `json:"variables"`
	}
	if err = json.Unmarshal(body, &view); err != nil {
		return errors.New("reading the cluster's pools: " + err.Error())
	}
	size := map[string]any{}
	if raw, ok := view.Variables["workerMachine"]; ok {
		_ = json.Unmarshal(raw, &size) // a size that does not read leaves only the flags
	}
	for _, p := range view.WorkerPools {
		if p.Name == pool || strings.EqualFold(p.Label, pool) {
			if p.Machine != nil {
				size = p.Machine
			}
			break
		}
	}
	for k, v := range m.sized() {
		size[k] = v
	}
	change["machine"] = size
	return nil
}
