package backupstore

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"strconv"
	"strings"
	"time"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/util/retry"

	"github.com/kubehenge/kubehenge/pkg/provisioner"
)

const WakeRequestAnnotation = "kubehenge.dev/wake-requested"

const InterfaceWakeAnnotation = "kubehenge.dev/interface-wake-requested"

const WakeRequestLife = provisioner.EtcdRestoreTimeout + 10*time.Minute

const LookLife = 3 * time.Minute

func WakeRequestKey(base, holder string) string {
	sum := sha256.Sum256([]byte(holder))
	return base + "-" + hex.EncodeToString(sum[:8])
}

func WakeRequested(d *appsv1.Deployment, now time.Time) bool {
	for key, value := range d.Annotations {
		if !strings.HasPrefix(key, WakeRequestAnnotation) && !strings.HasPrefix(key, InterfaceWakeAnnotation) {
			continue
		}
		if until, err := time.Parse(time.RFC3339, value); err == nil && now.Before(until) {
			return true
		}
	}
	return false
}

const ServiceBase = "http://" + Service + "." + Namespace + ".svc"

type Volume struct {
	Kube       kubernetes.Interface
	HTTP       *http.Client
	Base       string
	Annotation string
	VMs        VMReader
	Life       time.Duration
	Log        *slog.Logger
	Now        func() time.Time
}

var _ provisioner.BackupVolume = (*Volume)(nil)

func (v *Volume) Open(ctx context.Context, holder string) (provisioner.VolumeStore, error) { //nolint:ireturn // tests stand in for the store
	if err := v.Wake(ctx, holder); err != nil {
		return nil, err
	}
	secret, err := v.Kube.CoreV1().Secrets(Namespace).Get(ctx, TokenSecret, metav1.GetOptions{})
	if err != nil {
		return nil, fmt.Errorf("the backup volume's token: %w", err)
	}
	base := v.Base
	if base == "" {
		base = ServiceBase
	}
	return &Client{Base: base, Token: string(secret.Data[TokenKey]), HTTP: v.HTTP}, nil
}

func (v *Volume) Wake(ctx context.Context, holder string) error {
	life := v.Life
	if life == 0 {
		life = WakeRequestLife
	}
	d, err := v.request(ctx, holder, v.now().Add(life).UTC().Format(time.RFC3339))
	if err != nil {
		return err
	}
	if d.Spec.Replicas == nil || *d.Spec.Replicas == 0 {
		if err = v.start(ctx, d); err != nil {
			return err
		}
		return provisioner.ErrVolumeAsleep
	}
	// A store put to sleep may still count its stopping pod as ready.
	if d.Status.ReadyReplicas < 1 {
		return provisioner.ErrVolumeAsleep
	}
	return nil
}

func (v *Volume) Done(ctx context.Context, holder string) error {
	d, err := v.request(ctx, holder, nil)
	if err != nil {
		return err
	}
	return v.sleep(ctx, d)
}

type Sleeper struct {
	Volume *Volume
	Every  time.Duration
}

func (s *Sleeper) Start(ctx context.Context) error {
	tick := time.NewTicker(s.Every)
	defer tick.Stop()
	for {
		select {
		case <-ctx.Done():
			return nil
		case <-tick.C:
		}
		// A tick due as ctx ends may win the select above.
		if ctx.Err() != nil {
			return nil
		}
		s.warn(ctx, "the backup volume's store could not be put to sleep", s.Volume.sleep(ctx, nil))
		label, cancel := context.WithTimeout(ctx, s.Every)
		// The CSI node plugin exits without a zone, so it restarts until a node has one.
		s.warn(ctx, "a management node without a zone label was not labelled", s.Volume.labelMissingZones(label))
		cancel()
	}
}

func (s *Sleeper) warn(ctx context.Context, msg string, err error) {
	if err != nil && !apierrors.IsNotFound(err) && !apierrors.IsForbidden(err) && ctx.Err() == nil && s.Volume.Log != nil {
		s.Volume.Log.Warn(msg, "error", err)
	}
}

func (v *Volume) labelMissingZones(ctx context.Context) error {
	if v.VMs == nil {
		return nil
	}
	secret, err := v.Kube.CoreV1().Secrets(Namespace).Get(ctx, ZonesSecret, metav1.GetOptions{})
	if err != nil {
		return fmt.Errorf("the management nodes: %w", err)
	}
	nodes, err := joined(ctx, v.Kube, string(secret.Data[zonesNodes]))
	if err != nil {
		return err
	}
	for _, n := range nodes {
		if n.Labels[corev1.LabelTopologyZone] == "" {
			_, err = FollowZones(ctx, v.Kube, v.VMs, "", v.Log)
			return err
		}
	}
	return nil
}

func (v *Volume) sleep(ctx context.Context, d *appsv1.Deployment) error {
	var err error
	return retry.RetryOnConflict(retry.DefaultRetry, func() error { //nolint:wrapcheck // rest says what failed
		if d == nil {
			if d, err = v.Kube.AppsV1().Deployments(Namespace).Get(ctx, Service, metav1.GetOptions{}); err != nil {
				return fmt.Errorf("the backup volume's store: %w", err)
			}
		}
		read := d
		d = nil
		return v.rest(ctx, read)
	})
}

func (v *Volume) rest(ctx context.Context, d *appsv1.Deployment) error {
	idle, ok := d.Annotations[IdleReplicas]
	if !ok || WakeRequested(d, v.now()) {
		return nil
	}
	n, err := strconv.ParseInt(idle, 10, 32)
	if err != nil {
		return fmt.Errorf("the backup volume's store: %s %q is no number", IdleReplicas, idle)
	}
	if d.Spec.Replicas != nil && int64(*d.Spec.Replicas) == n {
		return nil
	}
	return v.scale(ctx, d.ResourceVersion, n)
}

func (v *Volume) start(ctx context.Context, d *appsv1.Deployment) error {
	if v.VMs == nil {
		return errors.New("the backup volume's store sleeps, and this client cannot read where the management VMs run to wake it")
	}
	unknown, err := FollowZones(ctx, v.Kube, v.VMs, d.Annotations[VolumeZone], v.Log)
	if err != nil {
		return err
	}
	if len(unknown) > 0 && v.Log != nil {
		v.Log.Warn("Proxmox VE lists no VM for these management nodes, whose zone labels stay as they are", "nodes", unknown)
	}
	return v.scale(ctx, "", 1)
}

const IdleReplicas = "kubehenge.dev/idle-replicas"

func (v *Volume) scale(ctx context.Context, version string, replicas int64) error {
	s := map[string]any{"spec": map[string]any{"replicas": replicas}}
	if version != "" {
		s["metadata"] = map[string]any{"resourceVersion": version}
	}
	patch, err := json.Marshal(s)
	if err != nil {
		return fmt.Errorf("scaling the backup volume's store to %d: %w", replicas, err)
	}
	_, err = v.Kube.AppsV1().Deployments(Namespace).Patch(ctx, Service, types.MergePatchType, patch, metav1.PatchOptions{}, "scale")
	if err != nil {
		return fmt.Errorf("scaling the backup volume's store to %d: %w", replicas, err)
	}
	return nil
}

func (v *Volume) request(ctx context.Context, holder string, value any) (*appsv1.Deployment, error) {
	base := v.Annotation
	if base == "" {
		base = WakeRequestAnnotation
	}
	key := WakeRequestKey(base, holder)
	patch, err := json.Marshal(map[string]any{"metadata": map[string]any{"annotations": map[string]any{key: value}}})
	if err != nil {
		return nil, fmt.Errorf("asking for the backup volume: %w", err)
	}
	d, err := v.Kube.AppsV1().Deployments(Namespace).Patch(ctx, Service, types.MergePatchType, patch, metav1.PatchOptions{})
	if err != nil {
		return nil, fmt.Errorf("asking for the backup volume: %w", err)
	}
	return d, nil
}

func (v *Volume) now() time.Time {
	if v.Now != nil {
		return v.Now()
	}
	return time.Now()
}
