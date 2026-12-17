package provisioner

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"path"
	"strings"
	"time"

	"github.com/siderolabs/talos/pkg/machinery/api/machine"
	talosclient "github.com/siderolabs/talos/pkg/machinery/client"
	talosconfig "github.com/siderolabs/talos/pkg/machinery/client/config"
	"github.com/siderolabs/talos/pkg/machinery/role"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/types/known/durationpb"
)

func ManagementEtcdFolder(prefix string) string {
	return path.Join(prefix, "management", EtcdSnapshotFolder)
}

func ManagementEtcdIdentity(prefix string) string {
	return path.Join(prefix, "management", "identity.age")
}

func TalosEndpoints(raw []byte) ([]string, error) {
	cfg, err := talosconfig.FromBytes(raw)
	if err != nil {
		return nil, fmt.Errorf("reading the talosconfig: %w", err)
	}
	ctx := cfg.Contexts[cfg.Context]
	if ctx == nil || len(ctx.Endpoints) == 0 {
		return nil, errors.New("the talosconfig names no endpoint")
	}
	return ctx.Endpoints, nil
}

type ManagementTalos struct {
	Dial              TalosDialer
	Poll, StepTimeout time.Duration
}

func (m *ManagementTalos) BackupConfig(ctx context.Context, admin []byte, address string, ttl time.Duration) ([]byte, error) {
	c, err := m.client(ctx, admin, address)
	if err != nil {
		return nil, err
	}
	defer func() { _ = c.Close() }()
	resp, err := c.GenerateClientConfiguration(ctx, &machine.GenerateClientConfigurationRequest{
		Roles:  []string{string(role.EtcdBackup)},
		CrtTtl: durationpb.New(ttl),
	})
	if err != nil {
		return nil, fmt.Errorf("%s: making a talosconfig for etcd snapshots: %w", address, err)
	}
	for _, msg := range resp.GetMessages() {
		if raw := msg.GetTalosconfig(); len(raw) > 0 {
			return raw, nil
		}
	}
	return nil, fmt.Errorf("%s: made no talosconfig for etcd snapshots", address)
}

func (m *ManagementTalos) Snapshot(ctx context.Context, raw []byte, nodes []string) (io.ReadCloser, error) {
	var errs []error
	for _, address := range nodes {
		c, err := m.client(ctx, raw, address)
		if err != nil {
			errs = append(errs, err)
			continue
		}
		r, err := c.EtcdSnapshot(ctx, &machine.EtcdSnapshotRequest{})
		if err != nil {
			_ = c.Close()
			errs = append(errs, fmt.Errorf("%s: etcd snapshot: %w", address, err))
			continue
		}
		return closeBoth{ReadCloser: r, conn: c}, nil
	}
	return nil, errors.Join(errs...)
}

const talosEtcdMemberFolder = "/var/lib/etcd/member"

func (m *ManagementTalos) EtcdData(ctx context.Context, admin []byte, nodes []string) (bool, error) {
	var errs []error
	for _, address := range nodes {
		has, err := m.holdsEtcdData(ctx, admin, address)
		if has {
			return true, nil
		}
		if err != nil {
			errs = append(errs, err)
		}
	}
	return false, errors.Join(errs...)
}

func (m *ManagementTalos) Restore(ctx context.Context, admin []byte, nodes []string, open func() (io.ReadCloser, error), log func(string)) error {
	up := m.answering(ctx, admin, nodes, log)
	if len(up) == 0 {
		return errors.New("no control-plane node answers on its Talos API: start the management cluster's VMs in Proxmox VE, or if they are gone, recreate the management cluster from this snapshot")
	}
	boots := make([]string, len(up))
	for i, address := range up {
		log("Wiping etcd on " + address)
		err := m.wait(ctx, admin, address, "wiping etcd", func(ctx context.Context, t TalosNode) (bool, error) {
			boot, err := t.BootID(ctx)
			if err != nil {
				return false, err //nolint:wrapcheck // wait names the node and what it was doing
			}
			boots[i] = boot
			return true, t.WipeEtcd(ctx)
		})
		if err != nil {
			return err
		}
	}
	for i, address := range up {
		err := m.wait(ctx, admin, address, "booting with etcd wiped", func(ctx context.Context, t TalosNode) (bool, error) {
			boot, err := t.BootID(ctx)
			return boot != boots[i], err //nolint:wrapcheck // wait names the node and what it was doing
		})
		if err != nil {
			return err
		}
	}
	first := up[0]
	upload := func(ctx context.Context, t TalosNode) error {
		r, err := open()
		if err != nil {
			return err
		}
		defer func() { _ = r.Close() }()
		return t.UploadEtcdSnapshot(ctx, r)
	}
	log("Uploading the snapshot to " + first)
	err := m.wait(ctx, admin, first, "uploading the snapshot", func(ctx context.Context, t TalosNode) (bool, error) {
		etcd, err := t.Service(ctx, talosServiceEtcd)
		if err != nil || !talosEtcdTakesSnapshot(etcd.State) {
			return false, err //nolint:wrapcheck // wait names the node and what it was doing
		}
		return true, upload(ctx, t)
	})
	if err != nil {
		return err
	}
	log("Restoring etcd from the snapshot on " + first)
	err = m.wait(ctx, admin, first, "restoring etcd from the snapshot", func(ctx context.Context, t TalosNode) (bool, error) {
		return true, t.BootstrapRecovered(ctx)
	})
	if err != nil {
		return err
	}
	log("Waiting for etcd on " + first)
	err = m.wait(ctx, admin, first, "starting etcd", func(ctx context.Context, t TalosNode) (bool, error) {
		return talosEtcdStarted(ctx, t, func(ctx context.Context, t TalosNode) error {
			log("Starting etcd again on " + first + " after Talos left it Failed")
			return upload(ctx, t)
		})
	})
	if err != nil {
		return err
	}
	return m.waitJoined(ctx, admin, up[1:], log)
}

type EtcdStart struct {
	Boot         string `json:"boot,omitempty"`
	Bootstrapped string `json:"bootstrapped,omitempty"`
	Repairs      int    `json:"repairs,omitempty"`
	GaveUp       bool   `json:"gaveUp,omitempty"`
	Ran          bool   `json:"ran,omitempty"`
}

// StartFirstEtcd exists since Talos gives up an image pull after 20 minutes and starts neither etcd nor the kubelet again.
func (m *ManagementTalos) StartFirstEtcd(ctx context.Context, admin []byte, nodes []string, starts map[string]EtcdStart, record func() error, log func(string)) {
	ran := false
	for _, address := range nodes {
		m.onNode(ctx, admin, address, func(ctx context.Context, t TalosNode) {
			if etcd, err := t.Service(ctx, talosServiceEtcd); err == nil && etcd.State == talosEtcdRunning && !starts[address].Ran {
				s := starts[address]
				s.Ran = true
				starts[address] = s
				_ = record()
			}
		})
		ran = ran || starts[address].Ran
	}
	for i, address := range nodes {
		seat := joiner
		if i == 0 && !ran {
			seat = seed
		}
		m.onNode(ctx, admin, address, func(call context.Context, t TalosNode) {
			if err := startFirstEtcd(call, t, address, seat, starts, record, log); err != nil && ctx.Err() == nil {
				log(fmt.Sprintf("Starting etcd again on %s failed: %v", address, err))
			}
		})
	}
}

func bootstrapEtcd(ctx context.Context, t TalosNode, rebooted func() error) (string, error) {
	err := t.Bootstrap(ctx)
	switch {
	case err == nil:
		return ". Bootstrapped it again.", nil
	case errors.Is(err, errTalosNotReady), unanswered(ctx, err):
		return "", err //nolint:wrapcheck // the node's error names the node and the call
	}
	done, rebootErr := rebootEtcd(ctx, t, rebooted)
	if rebootErr != nil {
		return "", rebootErr
	}
	return fmt.Sprintf(". Talos refused to bootstrap it again: %v%s", err, done), nil
}

func rebootEtcd(ctx context.Context, t TalosNode, rebooted func() error) (string, error) {
	if err := t.Reboot(ctx); err != nil {
		return "", err //nolint:wrapcheck // the node's error names the node and the call
	}
	return ". Rebooted the node to start etcd again.", rebooted()
}

func rebootKubelet(ctx context.Context, t TalosNode, rebooted func() error) (string, error) {
	done, err := rebootEtcd(ctx, t, rebooted)
	if done == "" {
		return "", err
	}
	return ". Rebooted the node to start the kubelet again.", err
}

func unanswered(ctx context.Context, err error) bool {
	switch status.Code(err) { //nolint:exhaustive // every other code is Talos's answer
	case codes.Canceled, codes.DeadlineExceeded:
		return true
	}
	return ctx.Err() != nil || errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded)
}

func (m *ManagementTalos) onNode(ctx context.Context, admin []byte, address string, do func(context.Context, TalosNode)) {
	ctx, cancel := context.WithTimeout(ctx, watchReadTimeout)
	defer cancel()
	_ = m.on(ctx, admin, address, func(ctx context.Context, t TalosNode) error {
		do(ctx, t)
		return nil
	})
}

type nodeRole int

const (
	joiner nodeRole = iota
	seed
)

type nodeLook struct {
	boot          string
	etcd, kubelet TalosService
}

func readNode(ctx context.Context, t TalosNode) (nodeLook, error) {
	boot, err := t.BootID(ctx)
	if err != nil {
		return nodeLook{}, err //nolint:wrapcheck // the node's error names the node and the call
	}
	etcd, err := t.Service(ctx, talosServiceEtcd)
	if err != nil {
		return nodeLook{}, err //nolint:wrapcheck // as above
	}
	kubelet, err := t.Service(ctx, talosServiceKubelet)
	if err != nil {
		return nodeLook{}, err //nolint:wrapcheck // as above
	}
	again, err := t.BootID(ctx)
	if err != nil {
		return nodeLook{}, err //nolint:wrapcheck // as above
	}
	if again != boot {
		return nodeLook{}, errTalosNotReady
	}
	return nodeLook{boot: boot, etcd: etcd, kubelet: kubelet}, nil
}

func startFirstEtcd(ctx context.Context, t TalosNode, address string, seat nodeRole, starts map[string]EtcdStart, record func() error, log func(string)) error {
	s := starts[address]
	if s.GaveUp {
		return nil
	}
	seen, err := readNode(ctx, t)
	if err != nil {
		return nil //nolint:nilerr // a node not ready yet is looked at next time
	}
	boot, etcd, kubelet := seen.boot, seen.etcd, seen.kubelet
	ran := s.Ran || etcd.State == talosEtcdRunning
	etcdFailed, kubeletFailed := !ran && etcd.State == talosEtcdFailed, kubelet.State == talosEtcdFailed
	if !etcdFailed && !kubeletFailed {
		if seat == seed && !ran && etcd.State == talosEtcdPreparing && s.Boot != "" && boot != s.Boot && boot != s.Bootstrapped {
			return bootstrapAfterReboot(ctx, t, address, boot, starts, record, log)
		}
		return nil
	}
	if boot == s.Boot {
		return nil
	}
	start := rebootEtcd
	switch {
	case ran:
		start = rebootKubelet
	case seat == seed && !kubeletFailed:
		start = bootstrapEtcd
	}
	note := "Talos left " + failedServices(etcdFailed, kubeletFailed) + " on " + address + " Failed"
	event := etcd.Event
	if !etcdFailed {
		event = kubelet.Event
	}
	if event != "" {
		note += ": " + event
	}
	if s.Repairs >= maxEtcdRepairs {
		gaveUp := s
		gaveUp.GaveUp = true
		starts[address] = gaveUp
		if err = record(); err != nil {
			return err
		}
		log(fmt.Sprintf("%s. Left it Failed after %d starts.", note, s.Repairs))
		return nil
	}
	counted := s
	counted.Repairs++
	starts[address] = counted
	if err = record(); err != nil {
		return err
	}
	done, err := start(ctx, t, func() error {
		counted.Boot = boot
		starts[address] = counted
		return record()
	})
	if errors.Is(err, errTalosNotReady) {
		starts[address] = s
		return record()
	}
	if done != "" {
		log(note + done)
	}
	return err
}

func failedServices(etcd, kubelet bool) string {
	switch {
	case etcd && kubelet:
		return "etcd and the kubelet"
	case kubelet:
		return "the kubelet"
	}
	return "etcd"
}

func bootstrapAfterReboot(ctx context.Context, t TalosNode, address, boot string, starts map[string]EtcdStart, record func() error, log func(string)) error {
	s := starts[address]
	marked := s
	marked.Bootstrapped = boot
	starts[address] = marked
	if err := record(); err != nil {
		return err
	}
	err := t.Bootstrap(ctx)
	switch {
	case err == nil:
		log("Bootstrapped etcd on " + address + " after its reboot.")
		return nil
	case errors.Is(err, errTalosNotReady), unanswered(ctx, err):
		starts[address] = s
		if recordErr := record(); recordErr != nil || errors.Is(err, errTalosNotReady) {
			return recordErr
		}
		return err //nolint:wrapcheck // the node's error names the node and the call
	}
	log(fmt.Sprintf("Talos refused to bootstrap etcd on %s after its reboot: %v", address, err))
	return nil
}

func (m *ManagementTalos) waitJoined(ctx context.Context, admin []byte, nodes []string, log func(string)) error {
	for _, address := range nodes {
		log("Waiting for " + address + " to join etcd")
		from := ""
		err := m.wait(ctx, admin, address, "joining etcd", func(ctx context.Context, t TalosNode) (bool, error) {
			return talosEtcdJoined(ctx, t, &from, func(ctx context.Context, t TalosNode) error {
				log("Rebooting " + address + " after Talos left its etcd Failed")
				return t.Reboot(ctx)
			})
		})
		if err != nil {
			return err
		}
	}
	return nil
}

func (*ManagementTalos) holdsEtcdData(ctx context.Context, admin []byte, address string) (bool, error) {
	c, err := connectTalos(ctx, admin, address)
	if err != nil {
		return false, err
	}
	defer func() { _ = c.Close() }()
	stream, err := c.c.LS(ctx, &machine.ListRequest{Root: talosEtcdMemberFolder})
	if err != nil {
		return false, fmt.Errorf("%s: listing etcd's data: %w", address, err)
	}
	info, err := stream.Recv()
	if errors.Is(err, io.EOF) {
		return false, nil
	}
	msg := info.GetError()
	if err != nil {
		// Talos reports a missing root as the stream's error, not as an entry's.
		msg = err.Error()
	}
	if msg == "" {
		return true, nil
	}
	if strings.Contains(msg, "no such file") {
		return false, nil
	}
	return false, fmt.Errorf("%s: listing etcd's data: %s", address, msg)
}

func (*ManagementTalos) client(ctx context.Context, raw []byte, address string) (*talosclient.Client, error) {
	n, err := connectTalos(ctx, raw, address)
	if err != nil {
		return nil, err
	}
	return n.c, nil
}

func (m *ManagementTalos) answering(ctx context.Context, admin []byte, nodes []string, log func(string)) []string {
	var up []string
	for _, address := range nodes {
		err := m.on(ctx, admin, address, func(ctx context.Context, t TalosNode) error {
			_, err := t.BootID(ctx)
			return err //nolint:wrapcheck // on names the node, and the node's error the call
		})
		if err != nil {
			log(fmt.Sprintf("Leaving %s out: %v", address, err))
			continue
		}
		up = append(up, address)
	}
	return up
}

func (m *ManagementTalos) on(ctx context.Context, raw []byte, address string, do func(context.Context, TalosNode) error) error {
	if err := m.with(ctx, raw, address, do); err != nil {
		return fmt.Errorf("%s: %w", address, err)
	}
	return nil
}

func (m *ManagementTalos) with(ctx context.Context, raw []byte, address string, do func(context.Context, TalosNode) error) error {
	dial := m.Dial
	if dial == nil {
		dial = DialTalos
	}
	t, err := dial(ctx, raw, address)
	if err != nil {
		return err
	}
	defer func() { _ = t.Close() }()
	return do(ctx, t)
}

func (m *ManagementTalos) wait(ctx context.Context, raw []byte, address, what string, do func(context.Context, TalosNode) (bool, error)) error {
	ctx, cancel := context.WithTimeout(ctx, cmp.Or(m.StepTimeout, guestStepTimeout))
	defer cancel()
	poll := cmp.Or(m.Poll, talosRestorePoll)
	for {
		done := false
		err := m.with(ctx, raw, address, func(ctx context.Context, t TalosNode) error {
			var err error
			done, err = do(ctx, t)
			return err
		})
		switch {
		case err == nil && done:
			return nil
		case err != nil && !errors.Is(err, errTalosNotReady) && ctx.Err() == nil:
			return fmt.Errorf("%s: %s: %w", what, address, err)
		}
		select {
		case <-ctx.Done():
			if err == nil {
				err = ctx.Err()
			}
			return fmt.Errorf("%s on %s did not finish: %w", what, address, err)
		case <-time.After(poll):
		}
	}
}
