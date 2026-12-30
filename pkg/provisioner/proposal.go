package provisioner

import (
	clusterv1 "sigs.k8s.io/cluster-api/api/core/v1beta2"
)

// Machine is the value of a machine variable.
type Machine struct {
	Cores     int `json:"cores"`
	MemoryMiB int `json:"memoryMiB"`
	DiskGiB   int `json:"diskGiB"`
}

// A class that names no default machine starts from these.
const (
	plainCores     = 2
	plainMemoryMiB = 4096
	plainDiskGiB   = 30
)

const mebibytesPerGiB = 1024

// ProposedMachines are the class's default control-plane and worker machines, raised to what the
// cluster needs without workers and for its add-ons.
func ProposedMachines(cluster *clusterv1.Cluster, class *clusterv1.ClusterClass) (Machine, Machine, error) {
	controlPlane, err := defaultMachine(class, "controlPlaneMachine")
	if err != nil {
		return Machine{}, Machine{}, err
	}
	worker, err := defaultMachine(class, "workerMachine")
	if err != nil {
		return Machine{}, Machine{}, err
	}
	workers := int32(0)
	for i := range cluster.Spec.Topology.Workers.MachineDeployments {
		workers += workerRange(&cluster.Spec.Topology.Workers.MachineDeployments[i]).least
	}
	if workers == 0 {
		cp, w := classMinimumSize(class, "controlPlaneMachine"), classMinimumSize(class, "workerMachine")
		controlPlane.raise(cp.Cores+w.Cores, cp.MemoryMiB+w.MemoryMiB)
	}
	for _, r := range []*addonResource{addonMemory, addonMemoryRequests, addonCPU} {
		if err := raiseForAddons(r, cluster, class, int(workers), &controlPlane, &worker); err != nil {
			return Machine{}, Machine{}, err
		}
	}
	return controlPlane, worker, nil
}

// MachineOf is the size of the machines a variable sets, with the class's where the cluster sets none.
func MachineOf(cluster *clusterv1.Cluster, class *clusterv1.ClusterClass, variable string, overrides ...clusterv1.ClusterVariable) (Machine, error) {
	set, err := nodeShape(cluster, class, variable, overrides)
	if err != nil {
		return Machine{}, err
	}
	return Machine{Cores: *set.Cores, MemoryMiB: *set.MemoryMiB, DiskGiB: int(diskOf(set))}, nil
}

func defaultMachine(class *clusterv1.ClusterClass, name string) (Machine, error) {
	m := Machine{Cores: plainCores, MemoryMiB: plainMemoryMiB, DiskGiB: plainDiskGiB}
	d, err := classDefaultSize(class, name)
	if err != nil {
		return m, err
	}
	if d.Cores != nil {
		m.Cores = *d.Cores
	}
	if d.MemoryMiB != nil {
		m.MemoryMiB = *d.MemoryMiB
	}
	if d.DiskGiB != nil {
		m.DiskGiB = *d.DiskGiB
	}
	return m, nil
}

// raiseForAddons raises the machines that carry the add-on pods to the room they need of r.
func raiseForAddons(r *addonResource, cluster *clusterv1.Cluster, class *clusterv1.ClusterClass, workers int, controlPlane, worker *Machine) error {
	room, err := addonRoomOf(r, cluster, class)
	if err != nil || room.Need == 0 {
		return err
	}
	f, _, err := addonFigures(r, class)
	if err != nil {
		return err
	}
	once, err := cniOnce(f, cluster)
	if err != nil {
		return err
	}
	on, nodes, need := worker, workers, room.Need+f.nodes["workers"]+once
	if room.WithoutWorkers {
		replicas := int32(1)
		if n := cluster.Spec.Topology.ControlPlane.Replicas; n != nil {
			replicas = *n
		}
		on, nodes, need = controlPlane, int(replicas), room.Need
	}
	each := room.Base + (need+nodes-1)/max(nodes, 1)
	if r == addonCPU {
		on.raise((each+millicores-1)/millicores, 0)
		return nil
	}
	on.raise(0, wholeGiB(each))
	controlPlane.raise(0, wholeGiB(room.ControlPlaneNeed))
	return nil
}

func (m *Machine) raise(cores, memoryMiB int) {
	m.Cores, m.MemoryMiB = max(m.Cores, cores), max(m.MemoryMiB, memoryMiB)
}

func wholeGiB(mib int) int { return (mib + mebibytesPerGiB - 1) / mebibytesPerGiB * mebibytesPerGiB }

type defaultBackups struct {
	Enabled       bool   `json:"enabled"`
	Target        string `json:"target"`
	Schedule      string `json:"schedule"`
	TimeZone      string `json:"timeZone"`
	RetentionDays int    `json:"retentionDays"`
	Volumes       string `json:"volumes"`

	SharedCredential bool `json:"sharedCredential,omitempty"`
}

type defaultEtcdSnapshots struct {
	Enabled  bool   `json:"enabled"`
	Target   string `json:"target,omitempty"`
	Schedule string `json:"schedule"`
	TimeZone string `json:"timeZone"`
	Keep     int    `json:"keep"`
}

// DefaultBackups is the backups variable a new cluster starts with.
func DefaultBackups(target, zone string, shared bool) any {
	return defaultBackups{true, target, defaultBackupSchedule, zone, defaultBackupRetention, backupVolumesAll, shared}
}

// DefaultEtcdSnapshots is the etcdSnapshots variable a new cluster starts with. No target is the
// backup volume.
func DefaultEtcdSnapshots(target, zone string) any {
	return defaultEtcdSnapshots{true, target, defaultEtcdSnapshotSchedule, zone, defaultEtcdSnapshotKeep}
}
