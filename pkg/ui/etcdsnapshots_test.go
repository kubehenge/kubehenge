package ui

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"filippo.io/age"
	corev1 "k8s.io/api/core/v1"
	apiextensionsv1 "k8s.io/apiextensions-apiserver/pkg/apis/apiextensions/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	clusterv1 "sigs.k8s.io/cluster-api/api/core/v1beta2"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/kubehenge/kubehenge/pkg/provisioner"
)

// uiStore is a bucket in memory.
type uiStore struct {
	mu      sync.Mutex
	objects map[string]provisioner.StoredObject
	data    map[string][]byte
}

func (s *uiStore) Put(_ context.Context, key string, r io.Reader, metadata map[string]string) (int64, error) {
	b, err := io.ReadAll(r)
	if err != nil {
		return 0, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.objects[key] = provisioner.StoredObject{Key: key, Size: int64(len(b)), Metadata: metadata}
	s.data[key] = b
	return int64(len(b)), nil
}

func (s *uiStore) List(_ context.Context, prefix string) ([]provisioner.StoredObject, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []provisioner.StoredObject
	for k, o := range s.objects {
		if strings.HasPrefix(k, prefix) {
			out = append(out, o)
		}
	}
	return out, nil
}

func (s *uiStore) Stat(_ context.Context, key string) (provisioner.StoredObject, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	o, ok := s.objects[key]
	if !ok {
		return o, provisioner.ErrNoObject
	}
	return o, nil
}

func (s *uiStore) Get(_ context.Context, key string) (io.ReadCloser, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	b, ok := s.data[key]
	if !ok {
		return nil, provisioner.ErrNoObject
	}
	return io.NopCloser(bytes.NewReader(b)), nil
}

func (s *uiStore) Remove(_ context.Context, key string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.objects, key)
	delete(s.data, key)
	return nil
}

func (*uiStore) PresignGet(context.Context, string, time.Duration) (string, error) {
	return "", nil
}

const uiSnapshotFolder = "default.one/etcd"

type etcdHarness struct {
	*harness

	store *uiStore
	plain []byte
	name  string
	// identity is the key the cluster's snapshots are sealed to.
	identity *age.HybridIdentity
}

// etcdSnapshotting is cluster one with etcd snapshots to the class's target, its credential and
// keys beside it, its control plane on two machines, and one snapshot in the target.
func etcdSnapshotting(t *testing.T) *etcdHarness {
	t.Helper()
	c := cluster("default", "one")
	c.Spec.Topology.Variables = append(c.Spec.Topology.Variables, clusterv1.ClusterVariable{
		Name: "etcdSnapshots", Value: apiextensionsv1.JSON{Raw: []byte(`{"enabled":true,"target":"store","keep":5}`)},
	})
	identity, err := age.GenerateHybridIdentity()
	if err != nil {
		t.Fatal(err)
	}
	controlPlane := func(name string) *clusterv1.Machine {
		return &clusterv1.Machine{
			Namespace: "default", Name: name,
			Labels: map[string]string{clusterv1.ClusterNameLabel: "one", clusterv1.MachineControlPlaneLabel: ""},
			Status: clusterv1.MachineStatus{NodeRef: clusterv1.MachineNodeReference{Name: name}},
		}
	}
	objs := []client.Object{
		c,
		&corev1.Secret{Namespace: "default", Name: provisioner.CredentialName("one", "backup"), Data: map[string][]byte{
			"accessKeyID": []byte("AKID"), "secretAccessKey": []byte("secret"),
		}},
		&corev1.Secret{Namespace: "default", Name: provisioner.BackupKeysSecretName("one"), Data: map[string][]byte{
			provisioner.BackupKeysKeyRepository: []byte("password"), provisioner.BackupKeysKeySSEC: bytes.Repeat([]byte{1}, 32),
			provisioner.BackupKeysKeyEtcd: []byte(identity.String()),
		}},
		controlPlane("one-cp-a"),
		controlPlane("one-cp-b"),
	}
	h := &etcdHarness{harness: newHarness(t, objs...), store: &uiStore{objects: map[string]provisioner.StoredObject{}, data: map[string][]byte{}}}
	h.setClass(map[string]string{provisioner.BackupTargetsAnnotation: `[{"name":"store","endpoint":"https://s3.example.org","bucket":"backups"}]`})
	h.server.OpenStore = func(target *provisioner.BackupTarget, credential map[string][]byte) (provisioner.ObjectStore, error) {
		if target.Name != "store" || string(credential["accessKeyID"]) != "AKID" {
			return nil, fmt.Errorf("opened %s with %q", target.Name, credential["accessKeyID"])
		}
		return h.store, nil
	}
	h.identity = identity
	h.plain = []byte("an etcd database")
	h.name = h.put(identity, "20261013T060000Z-v1.36.5-rke2r1.db.age", "v1.36.5+rke2r1", h.plain)
	h.put(identity, "20261012T060000Z-v1.36.5-rke2r1.db.age", "v1.36.5+rke2r1", []byte("older"))
	h.put(identity, "20261011T060000Z-v1.35.2-rke2r1.db.age", "v1.35.2+rke2r1", []byte("oldest"))
	return h
}

func (h *etcdHarness) setClass(annotations map[string]string) {
	h.t.Helper()
	class := &clusterv1.ClusterClass{}
	if err := h.kube.Get(h.t.Context(), client.ObjectKey{Namespace: "kubehenge-system", Name: "kubehenge-rke2"}, class); err != nil {
		h.t.Fatal(err)
	}
	if class.Annotations == nil {
		class.Annotations = map[string]string{}
	}
	maps.Copy(class.Annotations, annotations)
	if err := h.kube.Update(h.t.Context(), class); err != nil {
		h.t.Fatal(err)
	}
}

func (h *etcdHarness) put(identity *age.HybridIdentity, name, version string, plain []byte) string {
	h.t.Helper()
	var sealed bytes.Buffer
	w, err := age.Encrypt(&sealed, identity.Recipient())
	if err != nil {
		h.t.Fatal(err)
	}
	_, _ = w.Write(plain)
	if err = w.Close(); err != nil {
		h.t.Fatal(err)
	}
	sum := sha256.Sum256(plain)
	_, err = h.store.Put(h.t.Context(), uiSnapshotFolder+"/"+name, &sealed, map[string]string{
		provisioner.SnapshotMetaKubernetes: version, provisioner.SnapshotMetaDistribution: "rke2",
		provisioner.SnapshotMetaSHA256: hex.EncodeToString(sum[:]), provisioner.SnapshotMetaSize: strconv.Itoa(len(plain)),
	})
	if err != nil {
		h.t.Fatal(err)
	}
	return name
}

func (h *etcdHarness) cluster() *clusterv1.Cluster {
	h.t.Helper()
	c := &clusterv1.Cluster{}
	if err := h.kube.Get(h.t.Context(), client.ObjectKey{Namespace: "default", Name: "one"}, c); err != nil {
		h.t.Fatal(err)
	}
	return c
}

func etcdViewOf(t *testing.T, body []byte) etcdSnapshotsView {
	t.Helper()
	var v etcdSnapshotsView
	if err := json.Unmarshal(body, &v); err != nil {
		t.Fatalf("%v: %s", err, body)
	}
	return v
}

func TestEtcdSnapshotsView(t *testing.T) {
	t.Parallel()
	h := etcdSnapshotting(t)
	b := h.browser()
	b.signIn("dev@pve")
	rec := b.do("GET", "/api/clusters/default/one/etcd-snapshots", "")
	expect(t, rec, http.StatusOK)
	v := etcdViewOf(t, rec.Body.Bytes())
	if !v.Enabled || v.Target != "store" || v.Keep != 5 || v.Schedule != "0 */12 * * *" || !v.CanSnapshot || !v.CanRestore || v.Automatic ||
		v.DistributionUpload || v.Message != "" {
		t.Fatalf("view %+v", v)
	}
	names := make([]string, 0, len(v.Snapshots))
	for _, s := range v.Snapshots {
		names = append(names, s.Name)
	}
	if !slices.Equal(names, []string{h.name, "20261012T060000Z-v1.36.5-rke2r1.db.age", "20261011T060000Z-v1.35.2-rke2r1.db.age"}) {
		t.Errorf("snapshots %v", names)
	}
	if v.Snapshots[0].Size != int64(len(h.plain)) || v.Snapshots[0].Distribution != "rke2" {
		t.Errorf("snapshot %+v", v.Snapshots[0])
	}

	viewer := h.browser()
	viewer.signIn("viewer@pve")
	rec = viewer.do("GET", "/api/clusters/default/one/etcd-snapshots", "")
	expect(t, rec, http.StatusOK)
	if v := etcdViewOf(t, rec.Body.Bytes()); v.CanSnapshot || v.CanRestore || len(v.Snapshots) != 3 {
		t.Errorf("a viewer's view %+v", v)
	}
	for _, req := range [][2]string{
		{"POST", "/api/clusters/default/one/etcd-snapshots"},
		{"GET", "/api/clusters/default/one/etcd-snapshots/" + h.name},
		{"GET", "/api/clusters/default/one/etcd-snapshots/" + h.name + "/restore-plan"},
		{"POST", "/api/clusters/default/one/etcd-restores"},
	} {
		expect(t, viewer.do(req[0], req[1], `{"snapshot":"`+h.name+`"}`), http.StatusForbidden)
	}
}

func TestEtcdSnapshotsViewWithTheDistributionsUpload(t *testing.T) {
	t.Parallel()
	h := etcdSnapshotting(t)
	c := &clusterv1.Cluster{}
	if err := h.kube.Get(h.t.Context(), client.ObjectKey{Namespace: "default", Name: "one"}, c); err != nil {
		t.Fatal(err)
	}
	for i := range c.Spec.Topology.Variables {
		if c.Spec.Topology.Variables[i].Name == "etcdSnapshots" {
			c.Spec.Topology.Variables[i].Value.Raw = []byte(`{"enabled":true,"target":"store","distributionUpload":true}`)
		}
	}
	if err := h.kube.Update(h.t.Context(), c); err != nil {
		t.Fatal(err)
	}
	b := h.browser()
	b.signIn("dev@pve")
	rec := b.do("GET", "/api/clusters/default/one/etcd-snapshots", "")
	expect(t, rec, http.StatusOK)
	if v := etcdViewOf(t, rec.Body.Bytes()); !v.DistributionUpload {
		t.Errorf("view %+v", v)
	}
}

func TestEtcdSnapshotsViewWithoutATarget(t *testing.T) {
	t.Parallel()
	h := etcdSnapshotting(t)
	if err := h.kube.Delete(h.t.Context(), &corev1.Secret{Namespace: "default", Name: provisioner.CredentialName("one", "backup")}); err != nil {
		t.Fatal(err)
	}
	b := h.browser()
	b.signIn("dev@pve")
	rec := b.do("GET", "/api/clusters/default/one/etcd-snapshots", "")
	expect(t, rec, http.StatusOK)
	if v := etcdViewOf(t, rec.Body.Bytes()); len(v.Snapshots) != 0 || !strings.Contains(v.Message, "has no key") {
		t.Errorf("view %+v", v)
	}
}

func TestFirstSnapshotOverdue(t *testing.T) {
	t.Parallel()
	made := time.Date(2026, 10, 13, 1, 0, 0, 0, time.UTC)
	c := cluster("default", "one")
	c.CreationTimestamp = metav1.NewTime(made.AddDate(0, -1, 0))
	c.Annotations = map[string]string{provisioner.EtcdSnapshotsSinceAnnotation: made.Format(time.RFC3339)}
	settings := &provisioner.EtcdSnapshots{Enabled: true, Schedule: "0 */12 * * *", TimeZone: "UTC"}
	for name, test := range map[string]struct {
		view etcdSnapshotsView
		age  time.Duration
		want bool
	}{
		"before the first is due":   {view: etcdSnapshotsView{Enabled: true}, age: time.Hour},
		"due, within the margin":    {view: etcdSnapshotsView{Enabled: true}, age: 20 * time.Hour},
		"past the margin":           {view: etcdSnapshotsView{Enabled: true}, age: 25 * time.Hour, want: true},
		"switched off":              {age: 25 * time.Hour},
		"with a snapshot":           {view: etcdSnapshotsView{Enabled: true, Snapshots: []provisioner.EtcdSnapshot{{}}}, age: 25 * time.Hour},
		"with the target not read":  {view: etcdSnapshotsView{Enabled: true, Message: "no"}, age: 25 * time.Hour},
		"with one the cluster took": {view: etcdSnapshotsView{Enabled: true, Last: &provisioner.EtcdSnapshot{}}, age: 25 * time.Hour},
	} {
		if got := firstSnapshotOverdue(c, settings, &test.view, made.Add(test.age)); got != test.want {
			t.Errorf("%s: overdue %v, want %v", name, got, test.want)
		}
	}
	friday := time.Date(2026, 10, 16, 3, 0, 0, 0, time.UTC)
	c.Annotations[provisioner.EtcdSnapshotsSinceAnnotation] = friday.Format(time.RFC3339)
	workdays := &provisioner.EtcdSnapshots{Enabled: true, Schedule: "0 2 * * 1-5", TimeZone: "UTC"}
	for at, want := range map[time.Time]bool{friday.AddDate(0, 0, 2): false, friday.AddDate(0, 0, 4): true} {
		if got := firstSnapshotOverdue(c, workdays, &etcdSnapshotsView{Enabled: true}, at); got != want {
			t.Errorf("on workdays at %s: overdue %v, want %v", at, got, want)
		}
	}
	c.Annotations = nil
	if firstSnapshotOverdue(c, settings, &etcdSnapshotsView{Enabled: true}, made.Add(25*time.Hour)) {
		t.Error("overdue before the controller saw snapshots switched on")
	}
}

// Snapshots switched off stay in the target: they are listed, downloaded and restored as before,
// and only taking a new one is refused.
func TestEtcdSnapshotsSwitchedOffStayRestorable(t *testing.T) {
	t.Parallel()
	h := etcdSnapshotting(t)
	c := h.cluster()
	for i := range c.Spec.Topology.Variables {
		if c.Spec.Topology.Variables[i].Name == "etcdSnapshots" {
			c.Spec.Topology.Variables[i].Value.Raw = []byte(`{"enabled":false,"target":"store"}`)
		}
	}
	if err := h.kube.Update(h.t.Context(), c); err != nil {
		t.Fatal(err)
	}
	h.setClass(map[string]string{provisioner.AutomaticRestoreAnnotation: "true"})
	b := h.browser()
	b.signIn("dev@pve")
	rec := b.do("GET", "/api/clusters/default/one/etcd-snapshots", "")
	expect(t, rec, http.StatusOK)
	if v := etcdViewOf(t, rec.Body.Bytes()); v.Enabled || len(v.Snapshots) != 3 {
		t.Errorf("view %+v", v)
	}
	expect(t, b.do("GET", "/api/clusters/default/one/etcd-snapshots/"+h.name, ""), http.StatusOK)
	expect(t, b.do("POST", "/api/clusters/default/one/etcd-restores", `{"snapshot":"`+h.name+`","confirm":"one"}`), http.StatusAccepted)
	expect(t, b.do("POST", "/api/clusters/default/one/etcd-snapshots", ""), http.StatusConflict)
}

func TestTakeEtcdSnapshot(t *testing.T) {
	t.Parallel()
	h := etcdSnapshotting(t)
	b := h.browser()
	b.signIn("dev@pve")
	expect(t, b.do("POST", "/api/clusters/default/one/etcd-snapshots", ""), http.StatusAccepted)
	raw := h.cluster().Annotations[provisioner.EtcdSnapshotRequestAnnotation]
	var req provisioner.EtcdSnapshotRequest
	if err := json.Unmarshal([]byte(raw), &req); err != nil || req.By != "dev@pve" {
		t.Errorf("request %q: %v", raw, err)
	}
	rec := b.do("GET", "/api/clusters/default/one/etcd-snapshots", "")
	if v := etcdViewOf(t, rec.Body.Bytes()); !v.Requested {
		t.Error("the view does not show the request")
	}
}

func TestDownloadEtcdSnapshot(t *testing.T) {
	t.Parallel()
	h := etcdSnapshotting(t)
	b := h.browser()
	b.signIn("dev@pve")
	rec := b.do("GET", "/api/clusters/default/one/etcd-snapshots/"+h.name, "")
	expect(t, rec, http.StatusOK)
	if !bytes.Equal(rec.Body.Bytes(), h.plain) {
		t.Errorf("downloaded %q", rec.Body)
	}
	if got := rec.Header().Get("Content-Disposition"); got != `attachment; filename="one-20261013T060000Z-v1.36.5-rke2r1.db"` {
		t.Errorf("named %s", got)
	}
	expect(t, b.do("GET", "/api/clusters/default/one/etcd-snapshots/notes.txt", ""), http.StatusNotFound)
	expect(t, b.do("GET", "/api/clusters/default/one/etcd-snapshots/20260101T000000Z-v1.db.age", ""), http.StatusNotFound)
}

// boundStore reads as S3 and the backup volume do: on the context the object was opened with. It
// pauses halfway, and breaks there when told to.
type boundStore struct {
	*uiStore

	pause  time.Duration
	breaks bool
}

func (s boundStore) Get(ctx context.Context, key string) (io.ReadCloser, error) {
	r, err := s.uiStore.Get(ctx, key)
	if err != nil {
		return nil, err
	}
	sealed, err := io.ReadAll(r)
	return &boundReader{ctx: ctx, store: s, sealed: sealed, half: len(sealed) / 2}, err
}

type boundReader struct {
	ctx    context.Context //nolint:containedctx // a body lives on its request's context
	store  boundStore
	sealed []byte
	half   int
	read   int
}

func (r *boundReader) Read(p []byte) (int, error) {
	if err := r.ctx.Err(); err != nil {
		return 0, err
	}
	if r.read == r.half {
		if r.store.breaks {
			return 0, errors.New("the target hung up")
		}
		time.Sleep(r.store.pause)
	}
	end := len(r.sealed)
	if r.read < r.half {
		end = r.half
	}
	if r.read == end {
		return 0, io.EOF
	}
	n := copy(p, r.sealed[r.read:end])
	r.read += n
	return n, nil
}

func (*boundReader) Close() error { return nil }

func TestDownloadEtcdSnapshotOverHTTP(t *testing.T) {
	t.Parallel()
	for name, broken := range map[string]bool{"whole": false, "broken": true} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			h := etcdSnapshotting(t)
			plain := make([]byte, 12<<20)
			_, _ = rand.Read(plain)
			snapshot := h.put(h.identity, "20261014T060000Z-v1.36.5-rke2r1.db.age", "v1.36.5+rke2r1", plain)
			// The pause outlasts the server's write timeout.
			h.server.OpenStore = func(*provisioner.BackupTarget, map[string][]byte) (provisioner.ObjectStore, error) {
				return boundStore{uiStore: h.store, pause: 3 * time.Second, breaks: broken}, nil
			}
			b := h.browser()
			b.address = "127.0.0.1"
			b.signIn("dev@pve")
			srv := httptest.NewUnstartedServer(h.server.Handler())
			srv.Config.WriteTimeout = 2 * time.Second
			srv.Start()
			t.Cleanup(srv.Close)
			req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, srv.URL+"/api/clusters/default/one/etcd-snapshots/"+snapshot, http.NoBody)
			if err != nil {
				t.Fatal(err)
			}
			req.AddCookie(&http.Cookie{Name: sessionCookie, Value: b.cookie, Secure: true, HttpOnly: true, SameSite: http.SameSiteStrictMode})
			res, err := srv.Client().Do(req)
			if err != nil {
				if !broken {
					t.Fatal(err)
				}
				return
			}
			defer func() { _ = res.Body.Close() }()
			sum := sha256.New()
			n, err := io.Copy(sum, res.Body)
			switch {
			case res.StatusCode != http.StatusOK:
				t.Fatalf("status %d", res.StatusCode)
			case broken && err == nil:
				t.Errorf("a broken download ended cleanly after %d bytes", n)
			case !broken && (err != nil || n != int64(len(plain)) || [32]byte(sum.Sum(nil)) != sha256.Sum256(plain)):
				t.Errorf("downloaded %d of %d bytes: %v", n, len(plain), err)
			}
		})
	}
}

func TestEtcdRestorePlan(t *testing.T) {
	t.Parallel()
	h := etcdSnapshotting(t)
	b := h.browser()
	b.signIn("dev@pve")
	rec := b.do("GET", "/api/clusters/default/one/etcd-snapshots/"+h.name+"/restore-plan", "")
	expect(t, rec, http.StatusOK)
	var plan provisioner.EtcdRestorePlan
	if err := json.Unmarshal(rec.Body.Bytes(), &plan); err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(h.plain)
	if len(plan.Steps) != 9 || !strings.Contains(plan.Steps[2].Command, hex.EncodeToString(sum[:])) || !slices.Equal(plan.Replaced, []string{"one-cp-b"}) {
		t.Errorf("plan %+v", plan)
	}
	// The cluster's API server may not read the objects of another Kubernetes minor.
	expect(t, b.do("GET", "/api/clusters/default/one/etcd-snapshots/20261011T060000Z-v1.35.2-rke2r1.db.age/restore-plan", ""), http.StatusConflict)
}

func TestRestoreEtcd(t *testing.T) {
	t.Parallel()
	h := etcdSnapshotting(t)
	b := h.browser()
	b.signIn("dev@pve")
	body := `{"snapshot":"` + h.name + `","confirm":"one"}`
	// Without the opt-in, a restore is done by hand.
	expect(t, b.do("POST", "/api/clusters/default/one/etcd-restores", body), http.StatusConflict)

	h.setClass(map[string]string{provisioner.AutomaticRestoreAnnotation: "true"})
	rec := b.do("GET", "/api/clusters/default/one/etcd-snapshots", "")
	if v := etcdViewOf(t, rec.Body.Bytes()); !v.Automatic {
		t.Error("the view does not say the controller restores")
	}
	expect(t, b.do("POST", "/api/clusters/default/one/etcd-restores", `{"snapshot":"20261011T060000Z-v1.35.2-rke2r1.db.age","confirm":"one"}`), http.StatusConflict)
	expect(t, b.do("POST", "/api/clusters/default/one/etcd-restores", `{"snapshot":"20260101T000000Z-v1.db.age","confirm":"one"}`), http.StatusNotFound)
	// A restore names the cluster it is for, as the dialog has its user type it.
	for _, unconfirmed := range []string{`{"snapshot":"` + h.name + `"}`, `{"snapshot":"` + h.name + `","confirm":"two"}`} {
		expect(t, b.do("POST", "/api/clusters/default/one/etcd-restores", unconfirmed), http.StatusUnprocessableEntity)
	}
	if _, ok, _ := provisioner.EtcdRestoreRequestOf(h.cluster()); ok {
		t.Fatal("an unconfirmed restore was asked for")
	}
	expect(t, b.do("POST", "/api/clusters/default/one/etcd-restores", body), http.StatusAccepted)
	req, ok, err := provisioner.EtcdRestoreRequestOf(h.cluster())
	if !ok || err != nil || req.Snapshot != h.name || req.Target != "store" || req.By != "dev@pve" {
		t.Errorf("request %+v, %v", req, err)
	}
	expect(t, b.do("POST", "/api/clusters/default/one/etcd-restores", body), http.StatusConflict)
	expect(t, b.do("POST", "/api/clusters/default/one/etcd-snapshots", ""), http.StatusConflict)
}
