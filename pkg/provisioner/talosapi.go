package provisioner

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/siderolabs/talos/pkg/machinery/api/common"
	"github.com/siderolabs/talos/pkg/machinery/api/machine"
	talosclient "github.com/siderolabs/talos/pkg/machinery/client"
	talosconfig "github.com/siderolabs/talos/pkg/machinery/client/config"
	"github.com/siderolabs/talos/pkg/machinery/constants"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	corev1 "k8s.io/api/core/v1"
	clusterv1 "sigs.k8s.io/cluster-api/api/core/v1beta2"
	"sigs.k8s.io/controller-runtime/pkg/client"
)

const talosAPIPort = 50000

type TalosNode interface {
	Install(ctx context.Context, image string) error
	Reboot(ctx context.Context) error
	EtcdSnapshot(ctx context.Context) (io.ReadCloser, string, error)
	BootID(ctx context.Context) (string, error)
	WipeEtcd(ctx context.Context) error
	Service(ctx context.Context, name string) (TalosService, error)
	UploadEtcdSnapshot(ctx context.Context, snapshot io.Reader) error
	BootstrapRecovered(ctx context.Context) error
	TalosEtcdNode
	Close() error
}

type TalosEtcdNode interface {
	Bootstrap(ctx context.Context) error
	EtcdMember(ctx context.Context) (EtcdMember, error)
	EtcdMembers(ctx context.Context) ([]EtcdListed, error)
	EtcdDefragment(ctx context.Context) error
	EtcdDisarm(ctx context.Context) error
}

type TalosService struct {
	State   string
	Healthy bool
	Event   string
}

type EtcdListed struct {
	ID      uint64
	Name    string
	Learner bool
}

var errTalosNotReady = errors.New("the node is not ready for it yet")

func notReady(err error) error {
	switch status.Code(err) { //nolint:exhaustive // every other code is a failure of its own
	case codes.FailedPrecondition, codes.Unavailable:
		return fmt.Errorf("%w: %w", errTalosNotReady, err)
	}
	return err
}

type TalosDialer func(ctx context.Context, clientConfig []byte, address string) (TalosNode, error)

func TalosconfigSecret(cluster string) string { return cluster + "-talosconfig" }

const TalosconfigKey = "talosconfig"

func readTalosconfig(ctx context.Context, r client.Reader, namespace, cluster string) ([]byte, error) {
	s := &corev1.Secret{}
	if err := r.Get(ctx, client.ObjectKey{Namespace: namespace, Name: TalosconfigSecret(cluster)}, s); err != nil {
		return nil, fmt.Errorf("reading the talosconfig of cluster %s/%s: %w", namespace, cluster, err)
	}
	data := s.Data[TalosconfigKey]
	if len(data) == 0 {
		return nil, fmt.Errorf("secret %s/%s has no %s", namespace, s.Name, TalosconfigKey)
	}
	return data, nil
}

func DialTalos(ctx context.Context, raw []byte, address string) (TalosNode, error) { //nolint:ireturn // a TalosDialer, which tests stand in for with nodes of their own
	n, err := connectTalos(ctx, raw, address)
	if err != nil {
		return nil, err
	}
	return n, nil
}

func connectTalos(ctx context.Context, raw []byte, address string) (*talosNode, error) {
	cfg, err := talosconfig.FromBytes(raw)
	if err != nil {
		return nil, fmt.Errorf("reading the talosconfig: %w", err)
	}
	c, err := talosclient.New(ctx, talosclient.WithConfig(cfg),
		talosclient.WithEndpoints(net.JoinHostPort(address, strconv.Itoa(talosAPIPort))))
	if err != nil {
		return nil, fmt.Errorf("reaching the Talos API of %s: %w", address, err)
	}
	return &talosNode{c: c, address: address}, nil
}

type talosNode struct {
	c       *talosclient.Client
	address string
}

var systemContainerd = &common.ContainerdInstance{Driver: common.ContainerDriver_CRI, Namespace: common.ContainerdNamespace_NS_SYSTEM}

// A dead VM cannot end the stream and TCP keepalive misses unacknowledged data for about 15 minutes.
const talosStallTimeout = 3 * time.Minute

var errTalosStalled = fmt.Errorf("no word from the node for %s", talosStallTimeout)

type talosPullError struct{ err error }

func (e *talosPullError) Error() string { return e.err.Error() }
func (e *talosPullError) Unwrap() error { return e.err }

func stallGuard(ctx context.Context, d time.Duration) (context.Context, func(), func()) {
	sctx, cancel := context.WithCancelCause(ctx)
	t := time.AfterFunc(d, func() { cancel(errTalosStalled) })
	return sctx, func() { t.Reset(d) }, func() {
		t.Stop()
		cancel(nil)
	}
}

func (n *talosNode) Install(ctx context.Context, image string) error {
	sctx, heard, stop := stallGuard(ctx, talosStallTimeout)
	defer stop()
	err := n.pullAndInstall(sctx, image, heard)
	if cause := context.Cause(sctx); err != nil && errors.Is(cause, errTalosStalled) {
		return fmt.Errorf("%s: installing %s: %w", n.address, image, cause)
	}
	return err
}

func lastMessages(said []string) string {
	const kept = 5
	if len(said) > kept {
		said = said[len(said)-kept:]
	}
	return strings.Join(said, "; ")
}

func (n *talosNode) Reboot(ctx context.Context) error {
	if err := n.c.Reboot(ctx); err != nil {
		return fmt.Errorf("%s: rebooting: %w", n.address, err)
	}
	return nil
}

func (n *talosNode) EtcdSnapshot(ctx context.Context) (io.ReadCloser, string, error) {
	etcd, err := n.c.EtcdStatus(ctx)
	if err != nil {
		return nil, "", fmt.Errorf("%s: etcd status: %w", n.address, err)
	}
	version := ""
	for _, m := range etcd.GetMessages() {
		version = cmp.Or(version, m.GetMemberStatus().GetProtocolVersion())
	}
	r, err := n.c.EtcdSnapshot(ctx, &machine.EtcdSnapshotRequest{})
	if err != nil {
		return nil, "", fmt.Errorf("%s: etcd snapshot: %w", n.address, err)
	}
	return r, version, nil
}

func (n *talosNode) BootID(ctx context.Context) (string, error) {
	r, err := n.c.Read(ctx, "/proc/sys/kernel/random/boot_id")
	if err != nil {
		return "", fmt.Errorf("%s: reading the boot ID: %w", n.address, notReady(err))
	}
	defer func() { _ = r.Close() }()
	id, err := io.ReadAll(r)
	if err != nil {
		return "", fmt.Errorf("%s: reading the boot ID: %w", n.address, notReady(err))
	}
	return strings.TrimSpace(string(id)), nil
}

func (n *talosNode) WipeEtcd(ctx context.Context) error {
	err := n.c.ResetGeneric(ctx, &machine.ResetRequest{
		Reboot:                 true,
		SystemPartitionsToWipe: []*machine.ResetPartitionSpec{{Label: constants.EphemeralPartitionLabel, Wipe: true}},
	})
	if err != nil {
		return fmt.Errorf("%s: wiping etcd: %w", n.address, notReady(err))
	}
	return nil
}

func (n *talosNode) Service(ctx context.Context, name string) (TalosService, error) {
	services, err := n.c.ServiceInfo(ctx, name)
	if err != nil {
		return TalosService{}, fmt.Errorf("%s: reading %s's state: %w", n.address, name, notReady(err))
	}
	if len(services) == 0 {
		return TalosService{}, fmt.Errorf("%s: %w: %s is not among its services", n.address, errTalosNotReady, name)
	}
	s := services[0].Service
	state := TalosService{State: s.GetState(), Healthy: s.GetHealth().GetHealthy()}
	if events := s.GetEvents().GetEvents(); len(events) > 0 {
		state.Event, _, _ = strings.Cut(strings.TrimSpace(events[len(events)-1].GetMsg()), "\n")
	}
	return state, nil
}

func (n *talosNode) UploadEtcdSnapshot(ctx context.Context, snapshot io.Reader) error {
	if _, err := n.c.EtcdRecover(ctx, snapshot); err != nil {
		return fmt.Errorf("%s: uploading the snapshot: %w", n.address, notReady(err))
	}
	return nil
}

func (n *talosNode) BootstrapRecovered(ctx context.Context) error {
	if err := n.c.Bootstrap(ctx, &machine.BootstrapRequest{RecoverEtcd: true, RecoverSkipHashCheck: true}); err != nil {
		return fmt.Errorf("%s: restoring etcd from the snapshot: %w", n.address, notReady(err))
	}
	return nil
}

func (n *talosNode) Bootstrap(ctx context.Context) error {
	if err := n.c.Bootstrap(ctx, &machine.BootstrapRequest{}); err != nil {
		return fmt.Errorf("%s: bootstrapping etcd: %w", n.address, notReady(err))
	}
	return nil
}

func (n *talosNode) EtcdMember(ctx context.Context) (EtcdMember, error) {
	resp, err := n.c.EtcdStatus(ctx)
	if err != nil {
		return EtcdMember{}, fmt.Errorf("%s: etcd status: %w", n.address, notReady(err))
	}
	var m EtcdMember
	for _, msg := range resp.GetMessages() {
		st := msg.GetMemberStatus()
		m = EtcdMember{
			ID: st.GetMemberId(), Leader: st.GetLeader() == st.GetMemberId(), Learner: st.GetIsLearner(),
			DBSize: st.GetDbSize(), DBSizeInUse: st.GetDbSizeInUse(), Errors: slices.Clone(st.GetErrors()),
		}
		if st.GetLeader() == 0 {
			m.Errors = append(m.Errors, "no leader")
		}
	}
	alarms, err := n.c.EtcdAlarmList(ctx)
	if err != nil {
		return EtcdMember{}, fmt.Errorf("%s: etcd alarms: %w", n.address, notReady(err))
	}
	for _, msg := range alarms.GetMessages() {
		for _, a := range msg.GetMemberAlarms() {
			if a.GetMemberId() == m.ID && a.GetAlarm() != machine.EtcdMemberAlarm_NONE {
				m.Alarms = append(m.Alarms, a.GetAlarm().String())
			}
		}
	}
	return m, nil
}

func (n *talosNode) EtcdMembers(ctx context.Context) ([]EtcdListed, error) {
	resp, err := n.c.EtcdMemberList(ctx, &machine.EtcdMemberListRequest{})
	if err != nil {
		return nil, fmt.Errorf("%s: etcd member list: %w", n.address, notReady(err))
	}
	messages := resp.GetMessages()
	if len(messages) == 0 {
		return nil, nil
	}
	members := messages[0].GetMembers()
	listed := make([]EtcdListed, 0, len(members))
	for _, m := range members {
		listed = append(listed, EtcdListed{ID: m.GetId(), Name: m.GetHostname(), Learner: m.GetIsLearner()})
	}
	return listed, nil
}

func (n *talosNode) EtcdDefragment(ctx context.Context) error {
	if _, err := n.c.EtcdDefragment(ctx); err != nil {
		return fmt.Errorf("%s: defragmenting etcd: %w", n.address, notReady(err))
	}
	return nil
}

func (n *talosNode) EtcdDisarm(ctx context.Context) error {
	if _, err := n.c.EtcdAlarmDisarm(ctx); err != nil {
		return fmt.Errorf("%s: clearing etcd's alarms: %w", n.address, notReady(err))
	}
	return nil
}

func (d *EtcdDialer) talosSnapshot(ctx context.Context, cluster *clusterv1.Cluster) (*EtcdStream, error) {
	if d.Talos == nil {
		return nil, errors.New("this controller does not reach Talos nodes")
	}
	raw, err := readTalosconfig(ctx, d.Reader, cluster.Namespace, cluster.Name)
	if err != nil {
		return nil, err
	}
	var machines clusterv1.MachineList
	err = d.Reader.List(ctx, &machines, client.InNamespace(cluster.Namespace),
		client.MatchingLabels{clusterv1.ClusterNameLabel: cluster.Name}, client.HasLabels{clusterv1.MachineControlPlaneLabel})
	if err != nil {
		return nil, fmt.Errorf("listing the control-plane machines: %w", err)
	}
	var errs []error
	for i := range machines.Items {
		address := machineAddress(&machines.Items[i])
		if address == "" || !machines.Items[i].DeletionTimestamp.IsZero() {
			continue
		}
		node, err := d.Talos(ctx, raw, address)
		if err != nil {
			errs = append(errs, err)
			continue
		}
		r, version, err := node.EtcdSnapshot(ctx)
		if err != nil {
			_ = node.Close()
			errs = append(errs, err)
			continue
		}
		return &EtcdStream{ReadCloser: closeBoth{r, node}, Version: version}, nil
	}
	if len(errs) == 0 {
		return nil, errors.New("no control-plane machine of the cluster has an address yet")
	}
	return nil, errors.Join(errs...)
}

type closeBoth struct {
	io.ReadCloser

	conn io.Closer
}

func (c closeBoth) Close() error {
	return errors.Join(c.ReadCloser.Close(), c.conn.Close())
}

func (n *talosNode) Close() error {
	if err := n.c.Close(); err != nil {
		return fmt.Errorf("closing the Talos API connection to %s: %w", n.address, err)
	}
	return nil
}

func (n *talosNode) pullAndInstall(ctx context.Context, image string, heard func()) error {
	pull, err := n.c.ImageClient.Pull(ctx, &machine.ImageServicePullRequest{Containerd: systemContainerd, ImageRef: image})
	if err != nil {
		return &talosPullError{fmt.Errorf("%s: pulling %s: %w", n.address, image, err)}
	}
	name := ""
	for {
		resp, recvErr := pull.Recv()
		if errors.Is(recvErr, io.EOF) {
			break
		}
		if recvErr != nil {
			return &talosPullError{fmt.Errorf("%s: pulling %s: %w", n.address, image, recvErr)}
		}
		heard()
		if got := resp.GetName(); got != "" {
			name = got
		}
	}
	if name == "" {
		return fmt.Errorf("%s: pulling %s named no image", n.address, image)
	}
	upgrade, err := n.c.LifecycleClient.Upgrade(ctx, &machine.LifecycleServiceUpgradeRequest{
		Containerd: systemContainerd, Source: &machine.InstallArtifactsSource{ImageName: name},
	})
	if err != nil {
		return fmt.Errorf("%s: installing %s: %w", n.address, image, err)
	}
	var said []string
	for {
		resp, err := upgrade.Recv()
		if errors.Is(err, io.EOF) {
			return fmt.Errorf("%s: installing %s ended without an exit code: %s", n.address, image, lastMessages(said))
		}
		if err != nil {
			return fmt.Errorf("%s: installing %s: %w", n.address, image, err)
		}
		heard()
		switch p := resp.GetProgress().GetResponse().(type) {
		case *machine.LifecycleServiceInstallProgress_Message:
			said = append(said, p.Message)
		case *machine.LifecycleServiceInstallProgress_ExitCode:
			if p.ExitCode != 0 {
				return fmt.Errorf("%s: installing %s exited with %d: %s", n.address, image, p.ExitCode, lastMessages(said))
			}
			return nil
		}
	}
}
