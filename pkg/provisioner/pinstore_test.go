package provisioner

import (
	"context"
	"errors"
	"maps"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	clusterv1 "sigs.k8s.io/cluster-api/api/core/v1beta2"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"
	"sigs.k8s.io/controller-runtime/pkg/webhook/admission"

	"github.com/kubehenge/kubehenge/pkg/templates"
)

const pinnedLater = "v1.99.9+rke2r1"

func pinStore(t *testing.T, objects ...client.Object) *PinStore {
	t.Helper()
	kube := refreshKube(t, objects...)
	return &PinStore{Reader: kube, Writer: kube, Namespace: "kubehenge-system"}
}

func TestPinStoreAddsAPinAndSaysWhoAddedIt(t *testing.T) {
	t.Parallel()
	s := pinStore(t)
	pin := ReleasePin{File: strings.Repeat("a", 64), Script: strings.Repeat("b", 64)}
	if err := s.Add(context.Background(), pinnedLater, pin, "admin@pve", time.Date(2026, 11, 7, 12, 0, 0, 0, time.UTC)); err != nil {
		t.Fatal(err)
	}
	added, err := s.Added(context.Background())
	if err != nil || added[pinnedLater] != pin {
		t.Fatalf("added %v, %v", added, err)
	}
	cm := &corev1.ConfigMap{}
	if err := s.Reader.Get(context.Background(), client.ObjectKey{Namespace: "kubehenge-system", Name: ReleasePinsName}, cm); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(cm.Data["pins"], "# added by admin@pve at 2026-11-07T12:00:00Z") {
		t.Errorf("the pin does not say who added it: %q", cm.Data["pins"])
	}
}

func TestPinStoreRefusesWhatIsNoReleaseOrAlreadyPinned(t *testing.T) {
	t.Parallel()
	s := pinStore(t)
	pin := ReleasePin{File: strings.Repeat("a", 64), Script: strings.Repeat("b", 64)}
	if err := s.Add(context.Background(), "v1.36", pin, "admin", time.Now()); !errors.Is(err, ErrNotARelease) {
		t.Errorf("a bad version gave %v", err)
	}
	var embedded string
	for v := range DefaultReleasePins() {
		if distributionReleaseOf(v) != nil {
			embedded = v
			break
		}
	}
	if err := s.Add(context.Background(), embedded, pin, "admin", time.Now()); !errors.Is(err, ErrPinEmbedded) {
		t.Errorf("a version this build pins gave %v", err)
	}
}

// Only a Kubehenge build pins a Talos release, so a ConfigMap holding one is refused as Added reads
// it and as Add extends it, and Add saves nothing.
func TestThePinStoreAddsBesideALineItDoesNotRead(t *testing.T) {
	t.Parallel()
	var talosLine string
	for line := range strings.Lines(releasePinsFile) {
		if fields := strings.Fields(line); len(fields) == 5 && !strings.HasPrefix(line, "#") {
			talosLine = line
			break
		}
	}
	if talosLine == "" {
		t.Fatal("releasepins.txt holds no Talos line: run make release-pins")
	}
	file := "v1.99.1+rke2r1 " + strings.Repeat("a", 64) + " " + strings.Repeat("b", 64) + " # added by admin\n" + talosLine
	cm := &corev1.ConfigMap{Namespace: "kubehenge-system", Name: ReleasePinsName, Data: map[string]string{"pins": file}}
	s := pinStore(t, cm)
	// A reader leaves the Talos line out and keeps the pin beside it.
	pins, err := s.Added(context.Background())
	if _, kept := pins["v1.99.1+rke2r1"]; err != nil || len(pins) != 1 || !kept {
		t.Errorf("Added gave %v, %v", pins, err)
	}
	pin := ReleasePin{File: strings.Repeat("c", 64), Script: strings.Repeat("d", 64)}
	err = s.Add(context.Background(), "v1.30.9+rke2r1", pin, "admin", time.Now())
	if err != nil {
		t.Fatalf("Add gave %v", err)
	}
	got := &corev1.ConfigMap{}
	if err = s.Reader.Get(context.Background(), client.ObjectKeyFromObject(cm), got); err != nil || !strings.HasPrefix(got.Data["pins"], file+"v1.30.9+rke2r1 ") {
		t.Errorf("the ConfigMap holds %q, %v", got.Data["pins"], err)
	}
	if err = s.Add(context.Background(), "v1.30.9+rke2r1", pin, "admin", time.Now()); !errors.Is(err, errPinned) {
		t.Errorf("adding it twice gave %v", err)
	}
}

func TestAddedLeavesOutALineThatDoesNotRead(t *testing.T) {
	t.Parallel()
	good := "v1.99.9+rke2r1 " + strings.Repeat("a", 64) + " " + strings.Repeat("b", 64)
	file := good + "\nv1.99.8+k3s1 empty \n# a comment\nnot a pin\n"
	s := pinStore(t, &corev1.ConfigMap{Namespace: "kubehenge-system", Name: ReleasePinsName, Data: map[string]string{"pins": file}})
	pins, err := s.Added(context.Background())
	if _, kept := pins["v1.99.9+rke2r1"]; err != nil || len(pins) != 1 || !kept {
		t.Errorf("Added gave %v, %v", pins, err)
	}
}

func TestPinsAdmissionRefusesWhatThePinStoreRefuses(t *testing.T) {
	t.Parallel()
	const used, free = "v1.99.9+rke2r1", "v1.99.8+k3s1"
	line := func(v string) string { return v + " " + strings.Repeat("a", 64) + " " + strings.Repeat("b", 64) + "\n" }
	pinsMap := func(name, file string) *corev1.ConfigMap {
		return &corev1.ConfigMap{Namespace: "kubehenge-system", Name: name, Data: map[string]string{"pins": file}}
	}
	store := pinStore(t, settledCluster("web", used, nil))
	a := &PinsAdmission{Hooks: &Hooks{Releases: &ReleaseChecksums{Store: store}}}
	ctx := context.Background()
	both := pinsMap(ReleasePinsName, line(used)+line(free))
	var talosLine string
	for l := range strings.Lines(releasePinsFile) {
		if fields := strings.Fields(l); len(fields) == 5 && !strings.HasPrefix(l, "#") {
			talosLine = l
			break
		}
	}
	for name, tc := range map[string]struct {
		run  func() error
		want error
		text string
	}{
		"a line that does not read": {func() error { _, err := a.ValidateCreate(ctx, pinsMap(ReleasePinsName, "not a pin\n")); return err }, nil, "not an RKE2 or k3s version"},
		"a Talos pin":               {func() error { _, err := a.ValidateUpdate(ctx, both, pinsMap(ReleasePinsName, talosLine)); return err }, nil, "is a Talos release"},
		"a pin a cluster runs, dropped": {func() error {
			_, err := a.ValidateUpdate(ctx, both, pinsMap(ReleasePinsName, line(free)))
			return err
		}, ErrPinInUse, used},
		"the ConfigMap deleted": {func() error { _, err := a.ValidateDelete(ctx, both); return err }, ErrPinInUse, used},
		"an unused pin dropped": {func() error { _, err := a.ValidateUpdate(ctx, both, pinsMap(ReleasePinsName, line(used))); return err }, nil, ""},
		"a pin added":           {func() error { _, err := a.ValidateUpdate(ctx, pinsMap(ReleasePinsName, line(used)), both); return err }, nil, ""},
		"another ConfigMap":     {func() error { _, err := a.ValidateCreate(ctx, pinsMap("other", "not a pin\n")); return err }, nil, ""},
		"a bad file mended":     {func() error { _, err := a.ValidateUpdate(ctx, pinsMap(ReleasePinsName, "bad\n"), both); return err }, nil, ""},
		"a label edit beside a bad line": {func() error {
			old := pinsMap(ReleasePinsName, "bad\n")
			edited := old.DeepCopy()
			edited.Labels = map[string]string{"edited": "yes"}
			_, err := a.ValidateUpdate(ctx, old, edited)
			return err
		}, nil, ""},
		"a pin added beside a bad line": {func() error {
			_, err := a.ValidateUpdate(ctx, pinsMap(ReleasePinsName, "bad\n"+line(free)), pinsMap(ReleasePinsName, "bad\n"+line(free)+line(used)))
			return err
		}, nil, ""},
		"a bad line added": {func() error {
			_, err := a.ValidateUpdate(ctx, pinsMap(ReleasePinsName, line(used)), pinsMap(ReleasePinsName, line(used)+"bad\n"))
			return err
		}, nil, "line 2"},
		"a bad file left, none used": {func() error { _, err := a.ValidateDelete(ctx, pinsMap(ReleasePinsName, "bad\n")); return err }, nil, ""},
	} {
		err := tc.run()
		switch {
		case tc.text == "" && err != nil:
			t.Errorf("%s: refused: %v", name, err)
		case tc.text != "" && (err == nil || !strings.Contains(err.Error(), tc.text) || tc.want != nil && !errors.Is(err, tc.want)):
			t.Errorf("%s: gave %v, want it to say %q", name, err, tc.text)
		}
	}
}

func TestPinStoreRemovesAPinOnlyWhileNoClusterRunsIt(t *testing.T) {
	t.Parallel()
	const version = "v1.99.9+rke2r1"
	pins := version + " " + strings.Repeat("a", 64) + " " + strings.Repeat("b", 64) + "\n"
	pinsMap := &corev1.ConfigMap{Namespace: "kubehenge-system", Name: ReleasePinsName, Data: map[string]string{"pins": pins}}
	running := settledCluster("web", version, nil)
	s := pinStore(t, pinsMap, running)
	if err := s.Remove(context.Background(), version); !errors.Is(err, ErrPinInUse) {
		t.Fatalf("a release a cluster runs gave %v", err)
	}
	if err := s.Reader.Get(context.Background(), client.ObjectKeyFromObject(running), running); err != nil {
		t.Fatal(err)
	}
	if err := s.Writer.Delete(context.Background(), running); err != nil {
		t.Fatal(err)
	}
	if err := s.Remove(context.Background(), version); err != nil {
		t.Fatalf("removing an unused pin: %v", err)
	}
	if added, _ := s.Added(context.Background()); len(added) != 0 {
		t.Errorf("still pinned: %v", added)
	}
	if err := s.Remove(context.Background(), version); !errors.Is(err, ErrNoPin) {
		t.Errorf("removing it twice gave %v", err)
	}
}

func TestReleaseChecksumsDigestsRefuseABadVersionAndAMissingChecksumFile(t *testing.T) {
	t.Parallel()
	r, _ := newReleaseChecksums(t)
	if _, err := r.Digests(context.Background(), "1.36.6"); !errors.Is(err, ErrNotARelease) {
		t.Errorf("a bad version gave %v", err)
	}
	if _, err := r.Digests(context.Background(), "v1.99.9+rke2r1"); !errors.Is(err, errUnlisted) {
		t.Errorf("a release without a checksum file gave %v", err)
	}
}

func TestANewPatchIsPinnedOnFirstUseAndHeldToThatPin(t *testing.T) {
	t.Parallel()
	const newer = "v1.37.88+rke2r1"
	r, f := newReleaseChecksums(t)
	r.Store = pinStore(t)
	maps.Copy(f.files, releaseFiles(rke2Release, newer, rke2Listing))
	want := f.pin(rke2Release, newer)
	item := releaseItem(t, "RKE2ControlPlaneTemplate", newer, newer)
	for _, listed := range []string{rke2Listing, rke2Listing + "replaced\n"} {
		maps.Copy(f.files, releaseFiles(rke2Release, newer, listed))
		patch, err := r.patch(t.Context(), item, cluster())
		if err != nil || !strings.Contains(string(patch), want.File+" "+want.Script) {
			t.Fatalf("got %s, %v, want the digests of the first use", patch, err)
		}
	}
	if added, err := r.Store.Added(t.Context()); err != nil || added[newer] != want {
		t.Errorf("stored %v, %v", added, err)
	}
}

// The check before keeps the checksums, so that the nodes need no second read, and a dry run keeps none.
func TestTheValidatorKeepsTheChecksumsOfANewPatch(t *testing.T) {
	t.Parallel()
	const newer = "v1.37.88+k3s1"
	r, f := newReleaseChecksums(t)
	r.Store = pinStore(t)
	h, _ := hooksFor(t)
	h.Releases = r
	v := &ClusterValidator{Hooks: h}
	c := cluster()
	c.Spec.Topology.Version = newer
	maps.Copy(f.files, releaseFiles(k3sRelease, newer, k3sListing))
	want := f.pin(k3sRelease, newer)
	dry := admission.NewContextWithRequest(t.Context(), admission.Request{DryRun: new(true)})
	if errs := v.validatePinned(dry, nil, c)(); len(errs) != 0 {
		t.Fatalf("a dry run: %v", errs)
	}
	if added, err := r.Store.Added(t.Context()); err != nil || len(added) != 0 {
		t.Errorf("a dry run stored %v, %v", added, err)
	}
	if errs := v.validatePinned(t.Context(), nil, c)(); len(errs) != 0 {
		t.Fatalf("a create: %v", errs)
	}
	clear(f.files)
	patch, err := r.patch(t.Context(), releaseItem(t, "KThreesControlPlaneTemplate", newer, newer), cluster())
	if err != nil || !strings.Contains(string(patch), want.File+" "+want.Script) {
		t.Errorf("without the release's files: %s, %v", patch, err)
	}
}

func TestSlowProxmoxVEAndASlowReleaseNeverLeaveThePinUnstorable(t *testing.T) {
	t.Parallel()
	const newer = "v1.37.88+rke2r1"
	for name, tc := range map[string]struct {
		each    time.Duration
		fails   int32
		refusal string
	}{
		"both slow":                 {each: time.Second},
		"a release slower than all": {each: 1500 * time.Millisecond, refusal: "did not answer in time. The read goes on, so try again"},
		"a pin that does not store": {fails: 1, refusal: "Try again, as the read is done"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r, f := newReleaseChecksums(t)
			maps.Copy(f.files, releaseFiles(rke2Release, newer, rke2Listing))
			var reads, fails atomic.Int32
			fails.Store(tc.fails)
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
				reads.Add(1)
				time.Sleep(tc.each)
				f.ServeHTTP(w, req)
			}))
			t.Cleanup(srv.Close)
			watching, ok := refreshKube(t).(client.WithWatch)
			if !ok {
				t.Fatal("the fake client does not watch")
			}
			kube := interceptor.NewClient(watching, interceptor.Funcs{
				Create: func(ctx context.Context, c client.WithWatch, obj client.Object, opts ...client.CreateOption) error {
					if fails.Add(-1) >= 0 {
						return errors.New("etcd is away")
					}
					select {
					case <-ctx.Done():
						return ctx.Err()
					case <-time.After(600 * time.Millisecond):
						return c.Create(ctx, obj, opts...)
					}
				},
			})
			r.Store = &PinStore{Reader: kube, Writer: kube, Namespace: "kubehenge-system"}
			r.HTTP, r.GitHub, r.Raw = srv.Client(), srv.URL, srv.URL
			h, _ := hooksFor(t)
			h.Releases, h.Nodes, h.Sites = r, &lateNodes{}, lateSites{}
			v := &ClusterValidator{Hooks: h}
			c := cluster()
			c.Spec.Topology.ControlPlane.Replicas = new(int32(1))
			c.Spec.Topology.Workers.MachineDeployments = []clusterv1.MachineDeploymentTopology{{Class: "worker", Name: "md-0", Replicas: new(int32(1))}}
			c.Spec.Topology.Version = newer
			_, err := v.ValidateCreate(t.Context(), c)
			if tc.refusal != "" {
				if err == nil || !strings.Contains(err.Error(), tc.refusal) {
					t.Fatalf("got %v, want %q", err, tc.refusal)
				}
				time.Sleep(tc.each)
				_, err = v.ValidateCreate(t.Context(), c)
			}
			if err != nil {
				t.Fatal(err)
			}
			if added, addErr := r.Store.Added(t.Context()); addErr != nil || added[newer] != f.pin(rke2Release, newer) {
				t.Errorf("stored %v, %v", added, addErr)
			}
			if got := reads.Load(); got != 2 {
				t.Errorf("the release was read in %d requests, want its two files once", got)
			}
		})
	}
}

func TestAStoredPinWinsOverTheOneThisBuildShips(t *testing.T) {
	t.Parallel()
	r, _ := newReleaseChecksums(t)
	const version = "v1.37.1+k3s1"
	line := version + " " + strings.Repeat("a", 64) + " " + strings.Repeat("b", 64) + "\n"
	r.Store = pinStore(t, &corev1.ConfigMap{Namespace: "kubehenge-system", Name: ReleasePinsName, Data: map[string]string{"pins": line}})
	patch, err := r.patch(t.Context(), releaseItem(t, "KThreesControlPlaneTemplate", version, version), cluster())
	if err != nil || !strings.Contains(string(patch), strings.TrimSpace(strings.TrimPrefix(line, version))) {
		t.Errorf("got %s, %v, want the stored digests", patch, err)
	}
}

func TestDigestsRefuseWhatIsNoRelease(t *testing.T) {
	t.Parallel()
	const newer = "v1.37.88+k3s1"
	const page = "<!DOCTYPE html><html><body>Sign in</body></html>"
	script := "/" + k3sRelease.repository + "/" + newer + "/install.sh"
	sums := "/" + k3sRelease.repository + "/releases/download/" + newer + "/sha256sum-amd64.txt"
	for name, tc := range map[string]struct{ path, content, want string }{
		"a web page for the checksums": {sums, page, "is a web page"},
		"a web page for the script":    {script, page, "is a web page"},
		"no shell script":              {script, "404: not here\n", "is no shell script"},
		"short checksums":              {sums, "abc  k3s\n", "list no k3s"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r, f := newReleaseChecksums(t)
			maps.Copy(f.files, releaseFiles(k3sRelease, newer, k3sListing))
			f.set(tc.path, tc.content)
			if _, err := r.Digests(t.Context(), newer); err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Errorf("got %v, want %q", err, tc.want)
			}
		})
	}
}

func TestAReleaseThatDoesNotAnswerIsRefusedInTime(t *testing.T) {
	t.Parallel()
	srv := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) { <-r.Context().Done() }))
	defer srv.Close()
	defer srv.CloseClientConnections()
	r := &ReleaseChecksums{Store: pinStore(t), HTTP: srv.Client(), GitHub: srv.URL, Raw: srv.URL}
	start := time.Now()
	_, err := r.pinned(t.Context(), "v1.37.88+k3s1")
	if err == nil || !strings.Contains(err.Error(), "did not answer in time") || time.Since(start) > 4*time.Second {
		t.Errorf("after %s: %v", time.Since(start), err)
	}
}

// The patch hook installs a release only an administrator pinned, with the digests they pinned.
func TestThePatchHookReadsThePinsAnAdministratorAdded(t *testing.T) {
	t.Parallel()
	pin := ReleasePin{File: strings.Repeat("a", 64), Script: strings.Repeat("b", 64)}
	store := pinStore(t)
	r := &ReleaseChecksums{Pins: ReleasePins{}, Store: store}
	item := releaseItem(t, "RKE2ControlPlaneTemplate", pinnedLater, pinnedLater)
	if err := store.Add(t.Context(), pinnedLater, pin, "admin", time.Now()); err != nil {
		t.Fatal(err)
	}
	patch, err := r.patch(t.Context(), item, cluster())
	if err != nil {
		t.Fatalf("the release an administrator pinned: %v", err)
	}
	if !strings.Contains(string(patch), pin.File+" "+pin.Script) {
		t.Errorf("the patch does not carry the pinned digests: %s", patch)
	}
}

func TestChannelsAndTheValidatorAdmitAReleaseAnAdministratorPinned(t *testing.T) {
	t.Parallel()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`{"data":[{"id":"stable","latest":"v1.36.88+rke2r1"},{"id":"v1.36","latest":"v1.36.88+rke2r1"}]}`))
	}))
	defer srv.Close()
	// A release no build pins, however far the pins file has come.
	const newer = "v1.36.88+rke2r1"
	store := pinStore(t)
	embedded := ReleasePins{"v1.36.5+rke2r1": {}}
	s := &ChannelServer{HTTP: srv.Client(), URLs: map[string]string{"rke2": srv.URL}, Pins: embedded, Store: store}
	ch, err := s.Channels(context.Background(), "rke2", templates.DefaultNodeOS)
	if err != nil || ch.Latest[36].Raw != "v1.36.5+rke2r1" {
		t.Fatalf("before the pin: %+v, %v", ch, err)
	}
	pin := ReleasePin{File: strings.Repeat("a", 64), Script: strings.Repeat("b", 64)}
	if err = store.Add(context.Background(), newer, pin, "admin", time.Now()); err != nil {
		t.Fatal(err)
	}
	if ch, err = s.Channels(context.Background(), "rke2", templates.DefaultNodeOS); err != nil || ch.Latest[36].Raw != newer {
		t.Errorf("after the pin the channel offers %+v, %v", ch, err)
	}
	h, _ := hooksFor(t)
	h.Releases = &ReleaseChecksums{Pins: embedded, Store: store, HTTP: srv.Client(), GitHub: srv.URL, Raw: srv.URL}
	v := &ClusterValidator{Hooks: h}
	c := cluster()
	c.Spec.Topology.Version = newer
	if errs := v.validatePinned(context.Background(), nil, c)(); len(errs) != 0 {
		t.Errorf("the validator refused the pinned release: %v", errs)
	}
	c.Spec.Topology.Version = "v1.36.7+rke2r1"
	if errs := v.validatePinned(context.Background(), nil, c)(); len(errs) != 1 {
		t.Errorf("the validator admitted a release nobody pinned: %v", errs)
	}
}

// The admission check and the patch hook go by the pins in the ConfigMap as well as this build's.
func TestAnAddedPinIsPinnedForTheNodesOfAReleaseThisBuildLacks(t *testing.T) {
	t.Parallel()
	pin := ReleasePin{File: strings.Repeat("a", 64), Script: strings.Repeat("b", 64)}
	store := pinStore(t)
	r := &ReleaseChecksums{Pins: ReleasePins{}, Store: store}
	before, err := r.pins(context.Background())
	if err != nil || before.pinned(pinnedLater) {
		t.Fatalf("before: %v, %v", before, err)
	}
	if err = store.Add(context.Background(), pinnedLater, pin, "admin", time.Now()); err != nil {
		t.Fatal(err)
	}
	after, err := r.pins(context.Background())
	if err != nil || !after.pinned(pinnedLater) {
		t.Fatalf("after: %v, %v", after, err)
	}
}

// racingPins is a pin store whose first write meets another administrator's: just before it, that
// administrator's edit lands, so a write that does not read again conflicts or finds the ConfigMap made.
func racingPins(t *testing.T, rival func(client.Client), objects ...client.Object) *PinStore {
	t.Helper()
	inner := refreshKube(t, objects...)
	raced := false
	race := func() {
		if !raced {
			raced = true
			rival(inner)
		}
	}
	watching, ok := inner.(client.WithWatch)
	if !ok {
		t.Fatal("the fake client does not watch")
	}
	kube := interceptor.NewClient(watching, interceptor.Funcs{
		Create: func(ctx context.Context, c client.WithWatch, obj client.Object, opts ...client.CreateOption) error {
			race()
			return c.Create(ctx, obj, opts...)
		},
		Update: func(ctx context.Context, c client.WithWatch, obj client.Object, opts ...client.UpdateOption) error {
			race()
			return c.Update(ctx, obj, opts...)
		},
	})
	return &PinStore{Reader: kube, Writer: kube, Namespace: "kubehenge-system"}
}

func pinLine(version, fill string) string {
	return version + " " + strings.Repeat(fill, 64) + " " + strings.Repeat(fill, 64) + "\n"
}

func TestPinStoreAddKeepsThePinOfAnAdministratorAddingAtOnce(t *testing.T) {
	t.Parallel()
	const first, second = "v1.99.8+rke2r1", "v1.99.9+rke2r1"
	for name, existing := range map[string][]client.Object{
		"the ConfigMap made meanwhile":    nil,
		"the ConfigMap changed meanwhile": {&corev1.ConfigMap{Namespace: "kubehenge-system", Name: ReleasePinsName, Data: map[string]string{"pins": pinLine("v1.99.7+rke2r1", "c")}}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			s := racingPins(t, func(kube client.Client) {
				cm := &corev1.ConfigMap{}
				err := kube.Get(t.Context(), client.ObjectKey{Namespace: "kubehenge-system", Name: ReleasePinsName}, cm)
				if err != nil {
					cm = &corev1.ConfigMap{Namespace: "kubehenge-system", Name: ReleasePinsName}
					err = kube.Create(t.Context(), cm)
				}
				if err != nil {
					t.Error(err)
					return
				}
				cm.Data = map[string]string{"pins": cm.Data["pins"] + pinLine(first, "a")}
				if err := kube.Update(t.Context(), cm); err != nil {
					t.Error(err)
				}
			}, existing...)
			pin := ReleasePin{File: strings.Repeat("b", 64), Script: strings.Repeat("b", 64)}
			if err := s.Add(t.Context(), second, pin, "admin", time.Now()); err != nil {
				t.Fatalf("adding beside another administrator's pin: %v", err)
			}
			added, err := s.Added(t.Context())
			if err != nil || len(added) < 2 || added[first].File == "" || added[second] != pin {
				t.Errorf("pinned %v, %v: want both administrators' pins", added, err)
			}
		})
	}
}

func TestPinStoreRemoveKeepsThePinOfAnAdministratorAddingAtOnce(t *testing.T) {
	t.Parallel()
	const gone, added = "v1.99.8+rke2r1", "v1.99.9+rke2r1"
	s := racingPins(t, func(kube client.Client) {
		cm := &corev1.ConfigMap{}
		if err := kube.Get(t.Context(), client.ObjectKey{Namespace: "kubehenge-system", Name: ReleasePinsName}, cm); err != nil {
			t.Error(err)
			return
		}
		cm.Data = map[string]string{"pins": cm.Data["pins"] + pinLine(added, "b")}
		if err := kube.Update(t.Context(), cm); err != nil {
			t.Error(err)
		}
	}, &corev1.ConfigMap{Namespace: "kubehenge-system", Name: ReleasePinsName, Data: map[string]string{"pins": pinLine(gone, "a")}})
	if err := s.Remove(t.Context(), gone); err != nil {
		t.Fatalf("removing beside another administrator's write: %v", err)
	}
	if pins, err := s.Added(t.Context()); err != nil || len(pins) != 1 || pins[added].File == "" {
		t.Errorf("pinned %v, %v: want only the one added meanwhile", pins, err)
	}
}
