package provisioner

import (
	"context"
	"fmt"
	"slices"
	"time"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/util/validation/field"
	clusterv1 "sigs.k8s.io/cluster-api/api/core/v1beta2"
	"sigs.k8s.io/controller-runtime/pkg/webhook/admission"
)

// The annotations that silence a cluster's health warnings and its monitoring alerts, on a Cluster
// for the whole cluster or on a Machine for its node.
const (
	// SilenceAnnotation holds an RFC 3339 end time, or SilenceChange for as long as the cluster's
	// change run lasts.
	SilenceAnnotation = "kubehenge.dev/silence"
	// AutoSilenceAnnotation on a Cluster is "false" to keep the machines a change run creates or
	// deletes from being silenced for it.
	AutoSilenceAnnotation = "kubehenge.dev/auto-silence"
	// SilenceIDAnnotation is the controller's: the ID of the Alertmanager silence it keeps for the
	// object, or silenceUnmonitored where the cluster has no Alertmanager.
	SilenceIDAnnotation = "kubehenge.dev/silence-id"

	// SilenceChange is the value of SilenceAnnotation for a silence that ends with the change run.
	SilenceChange = "change"
	// MaxSilence is how far ahead a silence's end time may be.
	MaxSilence = 7 * 24 * time.Hour

	silenceUnmonitored = "none"
	// autoSilenceLimit bounds how long a machine counts as being created or deleted, so that one
	// stuck for longer shows as the fault it is.
	autoSilenceLimit = time.Hour
)

// Silence is how long an object's health warnings and alerts are muted.
type Silence struct {
	// Until is when it ends. It is zero while Change is set.
	Until time.Time
	// Change is a silence that lasts while the cluster's change run does.
	Change bool
	// Auto is a silence of the machines a change run creates or deletes, which no annotation sets.
	Auto bool
}

// parseSilence reads the value of SilenceAnnotation.
func parseSilence(value string) (Silence, error) {
	if value == SilenceChange {
		return Silence{Change: true}, nil
	}
	until, err := time.Parse(time.RFC3339, value)
	if err != nil {
		return Silence{}, fmt.Errorf("give an end time in RFC 3339, such as 2026-01-02T15:04:05Z, or %q", SilenceChange)
	}
	return Silence{Until: until}, nil
}

// CheckSilence refuses a value of SilenceAnnotation that is neither SilenceChange nor an end time
// at most MaxSilence ahead. An end time in the past is no error: it is ignored.
func CheckSilence(value string, now time.Time) error {
	s, err := parseSilence(value)
	if err != nil {
		return err
	}
	if s.Until.After(now.Add(MaxSilence)) {
		return fmt.Errorf("a silence lasts at most %d days", int(MaxSilence/(hoursPerDay*time.Hour)))
	}
	return nil
}

// SilenceOf is the silence the annotations set, while it is on. changing says whether the cluster's
// change run is under way.
func SilenceOf(annotations map[string]string, changing bool, now time.Time) (Silence, bool) {
	value, ok := annotations[SilenceAnnotation]
	if !ok {
		return Silence{}, false
	}
	s, err := parseSilence(value)
	switch {
	case err != nil:
		return Silence{}, false
	case s.Change:
		return s, changing
	default:
		return s, now.Before(s.Until)
	}
}

// ChangeRunning tells whether the cluster is replacing machines: one is being created or deleted.
func ChangeRunning(machines []clusterv1.Machine, now time.Time) bool {
	return slices.ContainsFunc(machines, func(m clusterv1.Machine) bool { return machineChanging(&m, now) })
}

// machineChanging tells whether a machine is being created or deleted, for no longer than
// autoSilenceLimit.
func machineChanging(m *clusterv1.Machine, now time.Time) bool {
	if !m.DeletionTimestamp.IsZero() {
		return now.Sub(m.DeletionTimestamp.Time) < autoSilenceLimit
	}
	return m.Status.NodeRef.Name == "" && now.Sub(m.CreationTimestamp.Time) < autoSilenceLimit
}

// ClusterSilence is the silence of the whole cluster, while it is on.
func ClusterSilence(c *clusterv1.Cluster, machines []clusterv1.Machine, now time.Time) (Silence, bool) {
	return SilenceOf(c.Annotations, ChangeRunning(machines, now), now)
}

// MachineSilence is the silence of one machine's node while it is on: its own annotation, or the
// change run that creates or deletes it, unless the cluster opted out of that.
func MachineSilence(c *clusterv1.Cluster, m *clusterv1.Machine, machines []clusterv1.Machine, now time.Time) (Silence, bool) {
	if s, ok := SilenceOf(m.Annotations, ChangeRunning(machines, now), now); ok {
		return s, true
	}
	if c.Annotations[AutoSilenceAnnotation] != "false" && machineChanging(m, now) {
		return Silence{Change: true, Auto: true}, true
	}
	return Silence{}, false
}

// ValidateSilence holds the silence annotations of a Cluster or a Machine that changed to their
// rules. old is nil for a new object.
func ValidateSilence(old, annotations map[string]string, now time.Time) field.ErrorList {
	var errs field.ErrorList
	path := field.NewPath("metadata", "annotations")
	if value, set := annotations[SilenceAnnotation]; set && (old == nil || old[SilenceAnnotation] != value) {
		if err := CheckSilence(value, now); err != nil {
			errs = append(errs, field.Invalid(path.Key(SilenceAnnotation), value, err.Error()))
		}
	}
	if value, set := annotations[AutoSilenceAnnotation]; set && (old == nil || old[AutoSilenceAnnotation] != value) && value != "true" && value != "false" {
		errs = append(errs, field.Invalid(path.Key(AutoSilenceAnnotation), value, "give true or false"))
	}
	return errs
}

// validateClusterSilence holds a Cluster's silence annotations to ValidateSilence.
func validateClusterSilence(old, c *clusterv1.Cluster, now time.Time) field.ErrorList {
	var before map[string]string
	if old != nil {
		before = old.Annotations
		if before == nil {
			before = map[string]string{}
		}
	}
	return ValidateSilence(before, c.Annotations, now)
}

// MachineAdmission is what the API server asks about the silence annotations of a Machine.
type MachineAdmission struct {
	Hooks *Hooks
}

var _ admission.Validator[*clusterv1.Machine] = &MachineAdmission{}

// ValidateCreate implements admission.Validator.
func (a *MachineAdmission) ValidateCreate(_ context.Context, m *clusterv1.Machine) (admission.Warnings, error) {
	return nil, a.check(nil, m)
}

// ValidateUpdate implements admission.Validator.
func (a *MachineAdmission) ValidateUpdate(_ context.Context, old, m *clusterv1.Machine) (admission.Warnings, error) {
	before := old.Annotations
	if before == nil {
		before = map[string]string{}
	}
	return nil, a.check(before, m)
}

// ValidateDelete implements admission.Validator.
func (*MachineAdmission) ValidateDelete(context.Context, *clusterv1.Machine) (admission.Warnings, error) {
	return nil, nil
}

func (a *MachineAdmission) check(old map[string]string, m *clusterv1.Machine) error {
	errs := ValidateSilence(old, m.Annotations, a.Hooks.now())
	if len(errs) == 0 {
		return nil
	}
	return apierrors.NewInvalid(clusterv1.GroupVersion.WithKind("Machine").GroupKind(), m.Name, errs) //nolint:wrapcheck // made here, not passed on
}
