package cli

import (
	"context"
	"encoding/json"
	"errors"
	"maps"
	"net/http"
	"strings"

	"github.com/spf13/pflag"
)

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

const miBPerGiB = 1024

func (m *machineFlags) sized() map[string]any {
	out := map[string]any{}
	if m.flags.Changed("cores") {
		out["cores"] = m.cores
	}
	if m.flags.Changed("memory-gib") {
		out["memoryMiB"] = m.memoryGiB * miBPerGiB
	}
	if m.flags.Changed("disk-gib") {
		out["diskGiB"] = m.diskGiB
	}
	return out
}

func (m *machineFlags) any() bool { return m.inherit || len(m.sized()) > 0 }

func (m *machineFlags) valid() bool { return !m.inherit || len(m.sized()) == 0 }

type sizedPool struct {
	poolName

	Machine map[string]any `json:"machine"`
}

func (o *clusterOptions) withSize(ctx context.Context, cluster, pool string, m *machineFlags, req map[string]any) (int64, error) {
	if !m.any() {
		return 0, nil
	}
	pools, ok := req[poolsKey].(map[string]any)
	change, found := pools[pool].(map[string]any)
	if !ok || !found {
		return 0, errors.New("no change was built for the pool")
	}
	if m.inherit {
		change["machine"] = nil
		return 0, nil
	}
	path, err := o.clusterPath(ctx, cluster)
	if err != nil {
		return 0, err
	}
	body, err := o.call(ctx, http.MethodGet, path, nil)
	if err != nil {
		return 0, err
	}
	var view struct {
		Generation  int64                      `json:"generation"`
		WorkerPools []sizedPool                `json:"workerPools"`
		Variables   map[string]json.RawMessage `json:"variables"`
	}
	if err = json.Unmarshal(body, &view); err != nil {
		return 0, errors.New("reading the cluster's pools: " + err.Error())
	}
	size := map[string]any{}
	if raw, ok := view.Variables["workerMachine"]; ok {
		_ = json.Unmarshal(raw, &size)
	}
	for _, p := range view.WorkerPools {
		if p.Name == pool || strings.EqualFold(p.Label, pool) {
			if p.Machine != nil {
				size = p.Machine
			}
			break
		}
	}
	maps.Copy(size, m.sized())
	change["machine"] = size
	return view.Generation, nil
}
