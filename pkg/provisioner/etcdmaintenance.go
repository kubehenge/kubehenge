package provisioner

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/util/validation/field"
	"k8s.io/client-go/tools/events"
	"k8s.io/client-go/util/retry"
	clusterv1 "sigs.k8s.io/cluster-api/api/core/v1beta2"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/builder"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/controller"
	"sigs.k8s.io/controller-runtime/pkg/predicate"
)

const (
	etcdVariable        = "etcd"
	DefaultEtcdQuotaGiB = 8
	bytesPerGiB         = int64(1) << 30

	EtcdStatusAnnotation        = "kubehenge.dev/etcd-status"
	EtcdDefragRequestAnnotation = "kubehenge.dev/etcd-defrag-requested"
	EtcdDefragAnnotation        = "kubehenge.dev/etcd-defragmented"

	EtcdWarnPercent         = 60
	etcdDefragPercent       = 50
	etcdDefragMinBytes      = int64(100) << 20
	etcdReadInterval        = 10 * time.Minute
	etcdDefragTimeout       = 30 * time.Minute
	etcdMemberTimeout       = 2 * time.Minute
	etcdReadTimeout         = 2 * etcdMemberTimeout
	etcdStatusFresh         = etcdReadInterval + 2*etcdReadTimeout
	etcdDefragMemberTimeout = 5 * etcdMemberTimeout

	alarmNoSpace = "NOSPACE"
)

type defragTrigger int

const (
	defragScheduled defragTrigger = iota
	defragRequested
)

type defragAllowance int

const (
	defragHeld defragAllowance = iota
	defragInWindow
	defragAsked
)

type EtcdSettings struct {
	QuotaGiB int `json:"quotaGiB,omitempty"`
}

func EtcdSettingsOf(c *clusterv1.Cluster) (EtcdSettings, error) {
	s, _, err := optionalVariable[EtcdSettings](c, etcdVariable)
	s.QuotaGiB = cmp.Or(s.QuotaGiB, DefaultEtcdQuotaGiB)
	return s, err
}

func (s EtcdSettings) QuotaBytes() int64 { return int64(s.QuotaGiB) * bytesPerGiB }

type EtcdMember struct {
	Name         string   `json:"name"`
	ID           uint64   `json:"id,omitempty"`
	Leader       bool     `json:"leader,omitempty"`
	Learner      bool     `json:"learner,omitempty"`
	DBSize       int64    `json:"dbSize"`
	DBSizeInUse  int64    `json:"dbSizeInUse"`
	QuotaPercent int      `json:"quotaPercent,omitempty"`
	Alarms       []string `json:"alarms,omitempty"`
	Errors       []string `json:"errors,omitempty"`
}

func (m *EtcdMember) Fragmentation() int {
	if m.DBSize <= 0 || m.DBSizeInUse >= m.DBSize {
		return 0
	}
	return int((m.DBSize - m.DBSizeInUse) * 100 / m.DBSize)
}

func (m *EtcdMember) Alarmed() bool { return slices.Contains(m.Alarms, alarmNoSpace) }

func (m *EtcdMember) Healthy() bool { return !m.Learner && len(m.Errors) == 0 }

type EtcdStatus struct {
	At         time.Time    `json:"at"`
	QuotaBytes int64        `json:"quotaBytes"`
	Members    []EtcdMember `json:"members"`
	Error      string       `json:"error,omitempty"`
}

func validateEtcd(old, c *clusterv1.Cluster, class *clusterv1.ClusterClass, now time.Time) field.ErrorList {
	errs := validateEtcdQuota(old, c, now)
	if err := checkEtcdSnapshots(old, c, class); err != nil {
		errs = append(errs, field.Invalid(field.NewPath("spec", "topology", "variables").Key(etcdSnapshotsVariable), etcdSnapshotsVariable, err.Error()))
	}
	return errs
}

const percentOf = 100

func validateEtcdQuota(old, c *clusterv1.Cluster, at time.Time) field.ErrorList {
	if old == nil {
		return nil
	}
	was, wasErr := EtcdSettingsOf(old)
	now, nowErr := EtcdSettingsOf(c)
	if errors.Join(wasErr, nowErr) != nil || now.QuotaGiB >= was.QuotaGiB {
		return nil
	}
	path := field.NewPath("spec", "topology", "variables").Key(etcdVariable)
	status, ok := LastEtcdStatus(old)
	if reason := etcdSizesUntrusted(old, &status, ok, at); reason != "" {
		return field.ErrorList{field.Forbidden(path, "the etcd limit cannot be lowered without a recent read of every member's database size: "+reason)}
	}
	var errs field.ErrorList
	for i := range status.Members {
		m := &status.Members[i]
		if m.DBSize*percentOf > now.QuotaBytes()*EtcdWarnPercent {
			errs = append(errs, field.Forbidden(path, fmt.Sprintf("etcd member %s's database is %.1f GiB, too large for a limit of %d GiB: it must stay under %d%% of the limit",
				m.Name, float64(m.DBSize)/float64(bytesPerGiB), now.QuotaGiB, EtcdWarnPercent)))
		}
	}
	return errs
}

func etcdSizesUntrusted(c *clusterv1.Cluster, status *EtcdStatus, recorded bool, now time.Time) string {
	switch replicas := c.Spec.Topology.ControlPlane.Replicas; {
	case !recorded || len(status.Members) == 0:
		return "none is recorded"
	case status.Error != "":
		return "the last read failed: " + status.Error
	case replicas != nil && len(status.Members) < int(*replicas):
		return fmt.Sprintf("%d of %d members were read", len(status.Members), *replicas)
	case now.Sub(status.At) > etcdStatusFresh:
		return "the last read is from " + status.At.UTC().Format(time.RFC3339)
	}
	return ""
}

func LastEtcdStatus(c *clusterv1.Cluster) (EtcdStatus, bool) {
	var s EtcdStatus
	raw, ok := c.Annotations[EtcdStatusAnnotation]
	if !ok || json.Unmarshal([]byte(raw), &s) != nil {
		return EtcdStatus{}, false
	}
	return s, true
}

func (s *EtcdStatus) Warning() string {
	var parts []string
	for i := range s.Members {
		m := &s.Members[i]
		switch {
		case m.Alarmed():
			parts = append(parts, fmt.Sprintf("etcd member %s refuses writes, its database is full", m.Name))
		case s.QuotaBytes > 0 && m.DBSize*100 > s.QuotaBytes*EtcdWarnPercent:
			parts = append(parts, fmt.Sprintf("etcd member %s is at %d%% of its limit", m.Name, s.Percent(m)))
		}
	}
	return strings.Join(parts, ", ")
}

func (s *EtcdStatus) Percent(m *EtcdMember) int {
	if s.QuotaBytes <= 0 {
		return 0
	}
	return int((m.DBSize*100 + s.QuotaBytes/2) / s.QuotaBytes)
}

type EtcdDefragRequest struct {
	By string    `json:"by,omitempty"`
	At time.Time `json:"at"`
}

type EtcdDefrag struct {
	At      time.Time `json:"at"`
	Members []string  `json:"members"`
	Error   string    `json:"error,omitempty"`
}

type EtcdMaintenance interface {
	Members(ctx context.Context, cluster *clusterv1.Cluster) ([]EtcdMember, error)
	Defragment(ctx context.Context, cluster *clusterv1.Cluster, member string) error
	Disarm(ctx context.Context, cluster *clusterv1.Cluster) error
}

func defragOrder(members []EtcdMember) []EtcdMember {
	ordered := slices.Clone(members)
	slices.SortStableFunc(ordered, func(a, b EtcdMember) int {
		if a.Leader != b.Leader {
			if a.Leader {
				return 1
			}
			return -1
		}
		return strings.Compare(a.Name, b.Name)
	})
	return ordered
}

func defragPlan(members []EtcdMember, allowance defragAllowance) []string {
	full := slices.ContainsFunc(members, func(m EtcdMember) bool { return m.Alarmed() })
	var plan []string
	for _, m := range defragOrder(members) {
		if allowance == defragAsked || full || (allowance == defragInWindow && m.DBSize >= etcdDefragMinBytes && m.Fragmentation() > etcdDefragPercent) {
			plan = append(plan, m.Name)
		}
	}
	return plan
}

type EtcdMaintainer struct {
	Client         client.Client
	Reader         client.Reader
	ClassNamespace string
	Etcd           EtcdMaintenance
	Events         events.EventRecorder
	Interval       time.Duration
	Now            func() time.Time
}

func (m *EtcdMaintainer) SetupWithManager(mgr ctrl.Manager) error {
	err := ctrl.NewControllerManagedBy(mgr).
		For(&clusterv1.Cluster{}, builder.WithPredicates(predicate.Or(
			predicate.GenerationChangedPredicate{},
			predicate.AnnotationChangedPredicate{},
		))).
		Named("etcd-maintenance").
		WithOptions(controller.Options{MaxConcurrentReconciles: 1, ReconciliationTimeout: etcdDefragTimeout + time.Minute}).
		Complete(m)
	if err != nil {
		return fmt.Errorf("setting up the etcd maintainer: %w", err)
	}
	return nil
}

func (m *EtcdMaintainer) Reconcile(ctx context.Context, req ctrl.Request) (ctrl.Result, error) {
	c := &clusterv1.Cluster{}
	if err := m.Reader.Get(ctx, req.NamespacedName, c); err != nil {
		if apierrors.IsNotFound(err) {
			return ctrl.Result{}, nil
		}
		return ctrl.Result{}, fmt.Errorf("reading the cluster: %w", err)
	}
	if !ownedAndLive(c, m.ClassNamespace) {
		return ctrl.Result{}, nil
	}
	if RestoreInProgress(c) || !meta.IsStatusConditionTrue(c.Status.Conditions, clusterv1.ClusterControlPlaneInitializedCondition) {
		return ctrl.Result{RequeueAfter: etcdSnapshotWait}, nil
	}
	trigger := defragScheduled
	if _, asked := c.Annotations[EtcdDefragRequestAnnotation]; asked {
		trigger = defragRequested
	}
	now, interval := m.now(), cmp.Or(m.Interval, etcdReadInterval)
	last, recorded := LastEtcdStatus(c)
	if trigger == defragScheduled && recorded && now.Sub(last.At) < interval {
		return ctrl.Result{RequeueAfter: interval - now.Sub(last.At)}, nil
	}
	settings, err := EtcdSettingsOf(c)
	if err != nil {
		return ctrl.Result{}, err
	}
	return m.maintain(ctx, c, &settings, &last, trigger, interval)
}

func (m *EtcdMaintainer) maintain(ctx context.Context, c *clusterv1.Cluster, settings *EtcdSettings, previous *EtcdStatus, trigger defragTrigger, interval time.Duration) (ctrl.Result, error) {
	rctx, cancel := context.WithTimeout(ctx, etcdReadTimeout)
	members, readErr := m.Etcd.Members(rctx, c)
	cancel()
	status := EtcdStatus{At: m.now().UTC(), QuotaBytes: settings.QuotaBytes(), Members: members}
	if readErr != nil {
		status.Error = readErr.Error()
	}
	defrag := m.defragment(ctx, c, &status, trigger)
	if err := m.record(ctx, c, &status, defrag, c.Annotations[EtcdDefragRequestAnnotation], trigger); err != nil {
		return ctrl.Result{}, err
	}
	if w := status.Warning(); w != "" && w != previous.Warning() {
		m.eventf(c, corev1.EventTypeWarning, "EtcdDatabaseLarge", "%s", w)
	}
	if readErr != nil {
		m.eventf(c, corev1.EventTypeWarning, "EtcdUnreadable", "reading the etcd members: %v", readErr)
	}
	return ctrl.Result{RequeueAfter: interval}, nil
}

func (m *EtcdMaintainer) defragment(ctx context.Context, c *clusterv1.Cluster, status *EtcdStatus, trigger defragTrigger) *EtcdDefrag {
	v := m.defragGate(c, status, trigger)
	if !v.proceed {
		return v.refusal
	}
	plan := defragPlan(status.Members, v.allowance)
	if len(plan) == 0 {
		return nil
	}
	done := m.visit(ctx, c, status, plan, &v.policy, trigger)
	m.afterDefrag(ctx, c, status, done)
	return done
}

type defragVerdict struct {
	policy    UpgradePolicy
	allowance defragAllowance
	refusal   *EtcdDefrag
	proceed   bool
}

func (m *EtcdMaintainer) defragGate(c *clusterv1.Cluster, status *EtcdStatus, trigger defragTrigger) defragVerdict {
	var v defragVerdict
	refuse := func(reason string) defragVerdict {
		if trigger == defragRequested {
			v.refusal = &EtcdDefrag{At: m.now().UTC(), Error: reason}
		}
		return v
	}
	if status.Error != "" {
		return refuse("not all etcd members could be read: " + status.Error)
	}
	policy, _, err := optionalVariable[UpgradePolicy](c, "upgrades")
	if err != nil {
		return v
	}
	v.policy = policy
	for i := range status.Members {
		if !status.Members[i].Healthy() {
			return refuse(fmt.Sprintf("etcd member %s is not healthy", status.Members[i].Name))
		}
	}
	v.proceed = true
	switch open, _ := policy.Window.Open(m.now()); {
	case trigger == defragRequested:
		v.allowance = defragAsked
	case open && settled(c):
		v.allowance = defragInWindow
	}
	return v
}

func (m *EtcdMaintainer) visit(ctx context.Context, c *clusterv1.Cluster, status *EtcdStatus, plan []string, policy *UpgradePolicy, trigger defragTrigger) *EtcdDefrag {
	done := &EtcdDefrag{At: m.now().UTC(), Members: []string{}}
	byName := map[string]EtcdMember{}
	for _, member := range status.Members {
		byName[member.Name] = member
	}
	urgent := trigger == defragRequested || slices.ContainsFunc(status.Members, func(x EtcdMember) bool { return x.Alarmed() })
	dctx, cancel := context.WithTimeout(ctx, etcdDefragTimeout)
	defer cancel()
	for _, name := range plan {
		if stillOpen, _ := policy.Window.Open(m.now()); !urgent && !stillOpen {
			break
		}
		before := byName[name]
		mctx, stop := context.WithTimeout(dctx, etcdDefragMemberTimeout)
		err := m.Etcd.Defragment(mctx, c, name)
		stop()
		if err != nil {
			done.Error = fmt.Sprintf("defragmenting etcd member %s: %v", name, err)
			m.eventf(c, corev1.EventTypeWarning, "EtcdDefragFailed", "%s", done.Error)
			break
		}
		done.Members = append(done.Members, name)
		m.eventf(c, corev1.EventTypeNormal, "EtcdDefragmented", "defragmented etcd member %s, which held %s of a %s database",
			name, formatBytes(before.DBSizeInUse), formatBytes(before.DBSize))
	}
	return done
}

func (m *EtcdMaintainer) afterDefrag(ctx context.Context, c *clusterv1.Cluster, status *EtcdStatus, done *EtcdDefrag) {
	if len(done.Members) == 0 {
		return
	}
	rctx, cancel := context.WithTimeout(ctx, etcdReadTimeout)
	defer cancel()
	members, err := m.Etcd.Members(rctx, c)
	if err != nil {
		return
	}
	status.Members, status.At = members, m.now().UTC()
	alarmed := slices.ContainsFunc(members, func(x EtcdMember) bool { return x.Alarmed() })
	full := slices.ContainsFunc(members, func(x EtcdMember) bool { return x.DBSize >= status.QuotaBytes })
	if !alarmed || full {
		return
	}
	if err := m.Etcd.Disarm(rctx, c); err != nil {
		m.eventf(c, corev1.EventTypeWarning, "EtcdAlarmNotCleared", "clearing etcd's NOSPACE alarm: %v", err)
		return
	}
	m.eventf(c, corev1.EventTypeNormal, "EtcdAlarmCleared", "cleared etcd's NOSPACE alarm, the databases are under the quota again")
	for i := range status.Members {
		status.Members[i].Alarms = slices.DeleteFunc(status.Members[i].Alarms, func(a string) bool { return a == alarmNoSpace })
	}
}

func (m *EtcdMaintainer) record(ctx context.Context, c *clusterv1.Cluster, status *EtcdStatus, defrag *EtcdDefrag, answered string, trigger defragTrigger) error {
	raw, err := json.Marshal(status)
	if err != nil {
		return fmt.Errorf("recording the etcd status: %w", err)
	}
	var rawDefrag []byte
	if defrag != nil {
		if rawDefrag, err = json.Marshal(defrag); err != nil {
			return fmt.Errorf("recording the defragmentation: %w", err)
		}
	}
	err = retry.RetryOnConflict(retry.DefaultRetry, func() error {
		fresh := &clusterv1.Cluster{}
		if getErr := m.Reader.Get(ctx, client.ObjectKeyFromObject(c), fresh); getErr != nil {
			return fmt.Errorf("reading the cluster: %w", getErr)
		}
		patch := client.MergeFromWithOptions(fresh.DeepCopy(), client.MergeFromWithOptimisticLock{})
		metav1.SetMetaDataAnnotation(&fresh.ObjectMeta, EtcdStatusAnnotation, string(raw))
		if defrag != nil {
			metav1.SetMetaDataAnnotation(&fresh.ObjectMeta, EtcdDefragAnnotation, string(rawDefrag))
		}
		if trigger == defragRequested && fresh.Annotations[EtcdDefragRequestAnnotation] == answered {
			delete(fresh.Annotations, EtcdDefragRequestAnnotation)
		}
		if patchErr := m.Client.Patch(ctx, fresh, patch); patchErr != nil {
			return fmt.Errorf("patching the cluster: %w", patchErr)
		}
		fresh.DeepCopyInto(c)
		return nil
	})
	if err != nil {
		return fmt.Errorf("recording the etcd status: %w", err)
	}
	return nil
}

func (m *EtcdMaintainer) eventf(c *clusterv1.Cluster, kind, reason, format string, args ...any) {
	if m.Events != nil {
		m.Events.Eventf(c, nil, kind, reason, "MaintainEtcd", format, args...)
	}
}

func (m *EtcdMaintainer) now() time.Time {
	if m.Now != nil {
		return m.Now()
	}
	return time.Now()
}

func formatBytes(n int64) string {
	const unit = 1024
	value := float64(n)
	for _, suffix := range []string{"B", "KiB", mebibytes, "GiB"} {
		if value < unit {
			return fmt.Sprintf("%.1f %s", value, suffix)
		}
		value /= unit
	}
	return fmt.Sprintf("%.1f TiB", value)
}

var errNoEtcdMembers = errors.New("no etcd member of the cluster is running and ready")
