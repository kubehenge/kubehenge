package provisioner

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"

	"golang.org/x/sync/singleflight"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/client-go/util/retry"
	clusterv1 "sigs.k8s.io/cluster-api/api/core/v1beta2"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/webhook/admission"

	"github.com/kubehenge/kubehenge/pkg/templates"
)

// ReleasePinsName is the ConfigMap, in the namespace of Kubehenge's ClusterClasses, that holds the
// release pins kept on a release's first use or added by an administrator. Its key "pins" is a pins
// file: a line "<version> <checksum file's SHA-256> <install script's SHA-256>" for each release,
// which may end in a comment saying who added it.
const ReleasePinsName = "kubehenge-release-pins"

const releasePinsKey = "pins"

// Errors a pin change is refused with.
var (
	ErrNotARelease = errors.New("not an RKE2 or k3s release")
	ErrPinInUse    = errors.New("a cluster runs it")
	ErrPinEmbedded = errors.New("this Kubehenge release carries it")
	ErrNoPin       = errors.New("not pinned by an administrator")
	errPinned      = errors.New("already pinned")
)

// PinStore reads and changes the stored pins.
type PinStore struct {
	Reader client.Reader
	// Writer is needed only to add or remove a pin.
	Writer    client.Writer
	Namespace string
}

// Added are the stored pins, none when the ConfigMap is not there.
func (s *PinStore) Added(ctx context.Context) (ReleasePins, error) {
	cm := &corev1.ConfigMap{}
	if err := s.Reader.Get(ctx, client.ObjectKey{Namespace: s.Namespace, Name: ReleasePinsName}, cm); err != nil {
		if apierrors.IsNotFound(err) {
			return ReleasePins{}, nil
		}
		return nil, fmt.Errorf("reading ConfigMap %s/%s: %w", s.Namespace, ReleasePinsName, err)
	}
	return addedLeniently(ctx, cm.Data[releasePinsKey]), nil
}

// addedLeniently reads the stored pins line by line and leaves out, with a log line, each
// one parseAdded refuses, so that one bad line holds up no cluster.
func addedLeniently(ctx context.Context, file string) ReleasePins {
	pins := ReleasePins{}
	for line := range strings.Lines(file) {
		one, err := parseAdded(line)
		if err != nil {
			ctrl.LoggerFrom(ctx).Error(err, "leaving out a release pin that does not read", "configMap", ReleasePinsName)
			continue
		}
		for version, pin := range one {
			if _, dup := pins[version]; !dup {
				pins[version] = pin
			}
		}
	}
	return pins
}

// parseAdded reads the stored pins. A Talos pin is refused, as the template bake reads only
// the pins a Kubehenge build carries and would ignore it.
func parseAdded(file string) (ReleasePins, error) {
	pins, err := ParseReleasePins(file)
	if err != nil {
		return nil, err
	}
	for version, pin := range pins {
		if pin.Talos != (templates.TalosPin{}) {
			return nil, fmt.Errorf("%s is a Talos release, which only a Kubehenge build pins", version)
		}
	}
	return pins, nil
}

// PinsAdmission is what the API server asks about the ConfigMap ReleasePinsName: what PinStore.Add and
// Remove refuse is refused when the ConfigMap is written or deleted by any other way. The chart's
// webhook sends it that ConfigMap alone.
type PinsAdmission struct {
	Hooks *Hooks
}

var _ admission.Validator[*corev1.ConfigMap] = &PinsAdmission{}

// ValidatePinsPath is where the controller serves PinsAdmission.
const ValidatePinsPath = "/validate-release-pins"

// ValidateCreate implements admission.Validator.
func (a *PinsAdmission) ValidateCreate(ctx context.Context, cm *corev1.ConfigMap) (admission.Warnings, error) {
	return nil, a.check(ctx, nil, cm)
}

// ValidateUpdate implements admission.Validator.
func (a *PinsAdmission) ValidateUpdate(ctx context.Context, old, cm *corev1.ConfigMap) (admission.Warnings, error) {
	return nil, a.check(ctx, old, cm)
}

// ValidateDelete implements admission.Validator.
func (a *PinsAdmission) ValidateDelete(ctx context.Context, cm *corev1.ConfigMap) (admission.Warnings, error) {
	return nil, a.check(ctx, cm, nil)
}

// changedLines is file with each line that old has too left empty, so that only what an update added
// or changed is read, and the line numbers in an error stay those of file.
func changedLines(old, file string) string {
	had := map[string]bool{}
	for line := range strings.Lines(old) {
		had[strings.TrimSpace(line)] = true
	}
	var out strings.Builder
	for line := range strings.Lines(file) {
		if !had[strings.TrimSpace(line)] {
			out.WriteString(line)
		} else {
			out.WriteString("\n")
		}
	}
	return out.String()
}

// check refuses a pins file parseAdded refuses in the lines a write adds, and the loss of a pin a cluster runs. old is nil
// for a new ConfigMap and cm for a deleted one.
func (a *PinsAdmission) check(ctx context.Context, old, cm *corev1.ConfigMap) error {
	var store *PinStore
	if a.Hooks.Releases != nil {
		store = a.Hooks.Releases.Store
	}
	here := cm
	if here == nil {
		here = old
	}
	if store == nil || here.Namespace != store.Namespace || here.Name != ReleasePinsName {
		return nil
	}
	if old != nil && cm != nil && old.Data[releasePinsKey] == cm.Data[releasePinsKey] {
		return nil
	}
	kept := ReleasePins{}
	if cm != nil {
		file := cm.Data[releasePinsKey]
		if old != nil {
			file = changedLines(old.Data[releasePinsKey], file)
		}
		if _, err := parseAdded(file); err != nil {
			return fmt.Errorf("ConfigMap %s/%s: %w", here.Namespace, ReleasePinsName, err)
		}
		kept = addedLeniently(ctx, cm.Data[releasePinsKey])
	}
	if old == nil {
		return nil
	}
	for _, version := range slices.Sorted(maps.Keys(addedLeniently(ctx, old.Data[releasePinsKey]))) {
		if _, ok := kept[version]; ok {
			continue
		}
		running, err := store.RunningCluster(ctx, version)
		if err != nil {
			return err
		}
		if running != "" {
			return fmt.Errorf("%s: %w (%s)", version, ErrPinInUse, running)
		}
	}
	return nil
}

// PinRecord is a stored pin, with who added it and when, as its comment says.
type PinRecord struct {
	Version, File, Script, By string
	At                        time.Time
}

// Records are the stored pins, oldest first.
func (s *PinStore) Records(ctx context.Context) ([]PinRecord, error) {
	cm := &corev1.ConfigMap{}
	if err := s.Reader.Get(ctx, client.ObjectKey{Namespace: s.Namespace, Name: ReleasePinsName}, cm); err != nil {
		if apierrors.IsNotFound(err) {
			return nil, nil
		}
		return nil, fmt.Errorf("reading ConfigMap %s/%s: %w", s.Namespace, ReleasePinsName, err)
	}
	var out []PinRecord
	for line := range strings.Lines(cm.Data[releasePinsKey]) {
		entry, comment, _ := strings.Cut(strings.TrimSpace(line), " #")
		fields := strings.Fields(entry)
		if len(fields) != 3 || strings.HasPrefix(entry, "#") {
			continue
		}
		rec := PinRecord{Version: fields[0], File: fields[1], Script: fields[2]}
		if by, at, ok := strings.Cut(strings.TrimPrefix(strings.TrimSpace(comment), "added by "), " at "); ok {
			rec.By = by
			rec.At, _ = time.Parse(time.RFC3339, at)
		}
		out = append(out, rec)
	}
	return out, nil
}

// Add records the pin of version with who added it and when. It is refused for a version that is
// no RKE2 or k3s release and for one this build already pins.
func (s *PinStore) Add(ctx context.Context, version string, pin ReleasePin, by string, at time.Time) error { //nolint:gocritic // a pin is a value its callers hold
	if err := checkPinVersion(version); err != nil {
		return err
	}
	// Another administrator's write, or the ConfigMap's creation, is read again rather than reported.
	racing := func(err error) bool { return apierrors.IsConflict(err) || apierrors.IsAlreadyExists(err) }
	return retry.OnError(retry.DefaultRetry, racing, func() error { return s.addOnce(ctx, version, pin, by, at) }) //nolint:wrapcheck // wrapped where it is made
}

func checkPinVersion(version string) error {
	if distributionReleaseOf(version) == nil {
		return fmt.Errorf("%q: %w such as v1.36.6+rke2r1 or v1.36.6+k3s1", version, ErrNotARelease)
	}
	if DefaultReleasePins().pinned(version) {
		return fmt.Errorf("%s: %w", version, ErrPinEmbedded)
	}
	return nil
}

// CheckAdd answers what Add would refuse, without writing.
func (s *PinStore) CheckAdd(ctx context.Context, version string, pin ReleasePin) error { //nolint:gocritic // a pin is a value its callers hold
	if err := checkPinVersion(version); err != nil {
		return err
	}
	_, _, err := s.withPin(ctx, version, pin, "", time.Time{})
	return err
}

// CheckRemove answers what Remove would refuse, without writing.
func (s *PinStore) CheckRemove(ctx context.Context, version string) error {
	_, err := s.withoutPin(ctx, version)
	return err
}

// Remove deletes the pin of version, unless a cluster runs the release.
func (s *PinStore) Remove(ctx context.Context, version string) error {
	return retry.RetryOnConflict(retry.DefaultRetry, func() error { return s.removeOnce(ctx, version) }) //nolint:wrapcheck // wrapped where it is made
}

// RunningCluster names a cluster that runs version, as its topology or any of its machines, or "".
func (s *PinStore) RunningCluster(ctx context.Context, version string) (string, error) {
	var clusters clusterv1.ClusterList
	if err := s.Reader.List(ctx, &clusters); err != nil {
		return "", fmt.Errorf("listing the clusters: %w", err)
	}
	for i := range clusters.Items {
		c := &clusters.Items[i]
		versions := []string{c.Spec.Topology.Version}
		if cp := c.Status.ControlPlane; cp != nil {
			for _, v := range cp.Versions {
				versions = append(versions, v.Version)
			}
		}
		if w := c.Status.Workers; w != nil {
			for _, v := range w.Versions {
				versions = append(versions, v.Version)
			}
		}
		if slices.Contains(versions, version) {
			return c.Namespace + "/" + c.Name, nil
		}
	}
	return "", nil
}

func (s *PinStore) addOnce(ctx context.Context, version string, pin ReleasePin, by string, at time.Time) error { //nolint:gocritic // a pin is a value its callers hold
	cm, create, err := s.withPin(ctx, version, pin, by, at)
	if err != nil {
		return err
	}
	if create {
		err = s.Writer.Create(ctx, cm)
	} else {
		err = s.Writer.Update(ctx, cm)
	}
	if err != nil {
		return fmt.Errorf("saving ConfigMap %s/%s: %w", s.Namespace, ReleasePinsName, err)
	}
	return nil
}

// withPin is the pins ConfigMap with the pin added, and whether it is new.
func (s *PinStore) withPin(ctx context.Context, version string, pin ReleasePin, by string, at time.Time) (*corev1.ConfigMap, bool, error) { //nolint:gocritic // a pin is a value its callers hold
	cm := &corev1.ConfigMap{}
	err := s.Reader.Get(ctx, client.ObjectKey{Namespace: s.Namespace, Name: ReleasePinsName}, cm)
	create := apierrors.IsNotFound(err)
	if err != nil && !create {
		return nil, false, fmt.Errorf("reading ConfigMap %s/%s: %w", s.Namespace, ReleasePinsName, err)
	}
	file := cm.Data[releasePinsKey]
	if addedLeniently(ctx, file).pinned(version) {
		return nil, false, fmt.Errorf("%s: %w", version, errPinned)
	}
	if file != "" && !strings.HasSuffix(file, "\n") {
		file += "\n"
	}
	line := fmt.Sprintf("%s %s %s # added by %s at %s\n", version, pin.File, pin.Script, strings.Join(strings.Fields(by), "_"), at.UTC().Format(time.RFC3339))
	if _, err = ParseReleasePins(line); err != nil {
		return nil, false, err
	}
	file += line
	cm.Namespace, cm.Name = s.Namespace, ReleasePinsName
	cm.Data = map[string]string{releasePinsKey: file}
	return cm, create, nil
}

func (s *PinStore) removeOnce(ctx context.Context, version string) error {
	cm, err := s.withoutPin(ctx, version)
	if err != nil {
		return err
	}
	if err := s.Writer.Update(ctx, cm); err != nil {
		return fmt.Errorf("saving ConfigMap %s/%s: %w", s.Namespace, ReleasePinsName, err)
	}
	return nil
}

// withoutPin is the pins ConfigMap without the pin of version.
func (s *PinStore) withoutPin(ctx context.Context, version string) (*corev1.ConfigMap, error) {
	cm := &corev1.ConfigMap{}
	if err := s.Reader.Get(ctx, client.ObjectKey{Namespace: s.Namespace, Name: ReleasePinsName}, cm); err != nil {
		if apierrors.IsNotFound(err) {
			return nil, fmt.Errorf("%s: %w", version, ErrNoPin)
		}
		return nil, fmt.Errorf("reading ConfigMap %s/%s: %w", s.Namespace, ReleasePinsName, err)
	}
	var kept []string
	found := false
	for line := range strings.Lines(cm.Data[releasePinsKey]) {
		if fields := strings.Fields(line); len(fields) > 0 && fields[0] == version {
			found = true
			continue
		}
		kept = append(kept, line)
	}
	if !found {
		return nil, fmt.Errorf("%s: %w", version, ErrNoPin)
	}
	running, err := s.RunningCluster(ctx, version)
	if err != nil {
		return nil, err
	}
	if running != "" {
		return nil, fmt.Errorf("%s: %w (%s)", version, ErrPinInUse, running)
	}
	cm.Data = map[string]string{releasePinsKey: strings.Join(kept, "")}
	return cm, nil
}

// Digests reads the checksum file and install script of an RKE2 or k3s release as they are now,
// for an administrator to see before pinning them. It is refused for a version that is no release
// and for one whose checksum file is missing or lists a file its nodes install.
func (r *ReleaseChecksums) Digests(ctx context.Context, version string) (ReleasePin, error) {
	release := distributionReleaseOf(version)
	if release == nil {
		return ReleasePin{}, fmt.Errorf("%q: %w such as v1.36.6+rke2r1 or v1.36.6+k3s1", version, ErrNotARelease)
	}
	sums, err := r.read(ctx, release, version)
	if err != nil {
		if errors.Is(err, errUnlisted) {
			return ReleasePin{}, fmt.Errorf("%s has no usable checksum file: %w", version, err)
		}
		return ReleasePin{}, fmt.Errorf("the checksums of %s could not be read: %w", version, err)
	}
	return sums, nil
}

// pinned is the release's pin, read on its first use and then stored, except while a dry run is admitted.
func (r *ReleaseChecksums) pinned(ctx context.Context, version string) (ReleasePin, error) {
	return r.pinning(ctx, version)()
}

// pinning starts the read pinned needs, so that it runs beside other reads, and returns the rest of it.
func (r *ReleaseChecksums) pinning(ctx context.Context, version string) func() (ReleasePin, error) {
	stored, err := r.pins(ctx)
	if err != nil {
		return func() (ReleasePin, error) { return ReleasePin{}, fmt.Errorf("%w. Try again", err) }
	}
	if sums, ok := stored[version]; ok {
		return func() (ReleasePin, error) { return sums, nil }
	}
	deadline := time.Now().Add(releaseReadTimeout)
	if end, ok := ctx.Deadline(); ok && end.Add(-pinStoreTime).Before(deadline) {
		deadline = end.Add(-pinStoreTime)
	}
	read := r.reading.DoChan(version, func() (any, error) {
		if sums, ok := r.unstored.Load(version); ok {
			return sums, nil
		}
		fetchCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), releaseFetchTimeout)
		defer cancel()
		sums, err := r.Digests(fetchCtx, version)
		if err == nil && r.Store != nil {
			r.unstored.Store(version, sums)
		}
		return sums, err
	})
	return func() (ReleasePin, error) {
		var result singleflight.Result
		select {
		case result = <-read:
		default:
			select {
			case result = <-read:
			case <-time.After(time.Until(deadline)):
				return ReleasePin{}, fmt.Errorf("the checksums of %s could not be read yet, as the release did not answer in time. The read goes on, so try again in a moment", version)
			}
		}
		sums, ok := result.Val.(ReleasePin)
		if result.Err != nil || !ok || r.Store == nil {
			return sums, result.Err
		}
		return r.keep(ctx, version, &sums)
	}
}

// keep stores a release's pin as it was read on first use.
func (r *ReleaseChecksums) keep(ctx context.Context, version string, sums *ReleasePin) (ReleasePin, error) {
	if req, reqErr := admission.RequestFromContext(ctx); reqErr == nil && req.DryRun != nil && *req.DryRun {
		return *sums, nil
	}
	addErr := r.Store.Add(ctx, version, *sums, "kubehenge", time.Now())
	if addErr == nil {
		r.unstored.Delete(version)
		return *sums, nil
	}
	pins, err := r.pins(ctx)
	if kept, ok := pins[version]; err == nil && ok {
		r.unstored.Delete(version)
		return kept, nil
	}
	return ReleasePin{}, fmt.Errorf("the checksums of %s were read but could not be stored: %w. Try again, as the read is done", version, addErr)
}

// pins are the pins a node may install: this build's, overridden by the stored ones, so that an
// upgrade of Kubehenge replaces no node.
func (r *ReleaseChecksums) pins(ctx context.Context) (ReleasePins, error) {
	if r.Store == nil {
		return r.Pins, nil
	}
	added, err := r.Store.Added(ctx)
	if err != nil {
		return nil, err
	}
	all := ReleasePins{}
	maps.Copy(all, r.Pins)
	maps.Copy(all, added)
	return all, nil
}
