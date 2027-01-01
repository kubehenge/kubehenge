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

const (
	SilenceAnnotation     = "kubehenge.dev/silence"
	AutoSilenceAnnotation = "kubehenge.dev/auto-silence"
	SilenceIDAnnotation   = "kubehenge.dev/silence-id"

	SilenceChange = "change"
	MaxSilence    = 7 * 24 * time.Hour

	silenceUnmonitored = "none"
	autoSilenceLimit   = time.Hour
)

type Silence struct {
	Until  time.Time
	Change bool
	Auto   bool
}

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

func ChangeRunning(machines []clusterv1.Machine, now time.Time) bool {
	return slices.ContainsFunc(machines, func(m clusterv1.Machine) bool { return machineChanging(&m, now) })
}

func machineChanging(m *clusterv1.Machine, now time.Time) bool {
	if !m.DeletionTimestamp.IsZero() {
		return now.Sub(m.DeletionTimestamp.Time) < autoSilenceLimit
	}
	return m.Status.NodeRef.Name == "" && now.Sub(m.CreationTimestamp.Time) < autoSilenceLimit
}

func ClusterSilence(c *clusterv1.Cluster, machines []clusterv1.Machine, now time.Time) (Silence, bool) {
	return SilenceOf(c.Annotations, ChangeRunning(machines, now), now)
}

func MachineSilence(c *clusterv1.Cluster, m *clusterv1.Machine, machines []clusterv1.Machine, now time.Time) (Silence, bool) {
	if s, ok := SilenceOf(m.Annotations, ChangeRunning(machines, now), now); ok {
		return s, true
	}
	if c.Annotations[AutoSilenceAnnotation] != "false" && machineChanging(m, now) {
		return Silence{Change: true, Auto: true}, true
	}
	return Silence{}, false
}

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

type MachineAdmission struct {
	Hooks *Hooks
}

var _ admission.Validator[*clusterv1.Machine] = &MachineAdmission{}

func (a *MachineAdmission) ValidateCreate(_ context.Context, m *clusterv1.Machine) (admission.Warnings, error) {
	return nil, a.check(nil, m)
}

func (a *MachineAdmission) ValidateUpdate(_ context.Context, old, m *clusterv1.Machine) (admission.Warnings, error) {
	before := old.Annotations
	if before == nil {
		before = map[string]string{}
	}
	return nil, a.check(before, m)
}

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
