package ui

import (
	"cmp"
	"context"
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/netip"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"k8s.io/apimachinery/pkg/api/meta"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	clientgoscheme "k8s.io/client-go/kubernetes/scheme"
	clusterv1 "sigs.k8s.io/cluster-api/api/core/v1beta2"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"

	"github.com/kubehenge/kubehenge/pkg/appliance"
	"github.com/kubehenge/kubehenge/pkg/provisioner"
	"github.com/kubehenge/kubehenge/pkg/pve"
	"github.com/kubehenge/kubehenge/pkg/templates"
)

const (
	demoDirMode  = 0o700
	demoFileMode = 0o600
)

//go:embed demo-classes.json
var demoClassesJSON []byte

const demoHeader = "X-Kubehenge-Demo"

const demoUser = "admin@pve"

const demoName = "demo"

const demoSessionMaxAge = 8 * time.Hour

var errDemo = errors.New("the demo changes nothing")

func SetUpDemo(ctx context.Context, s *Server, clock func() time.Time) (func(), error) {
	return demoFrom(ctx, s, clock, demoFleetJSON)
}

func demoFrom(ctx context.Context, s *Server, clock func() time.Time, raw []byte) (func(), error) {
	if s.Appliance != nil || s.Headlamp != nil || s.Upgrades != nil {
		return nil, errors.New("the demo runs without the appliance, Headlamp or upgrades")
	}
	dir, err := os.MkdirTemp("", "kubehenge-demo-")
	if err != nil {
		return nil, fmt.Errorf("the demo's appliance: %w", err)
	}
	ctx, stop := context.WithCancel(ctx)
	var running sync.WaitGroup
	cleanup := func() {
		stop()
		running.Wait()
		_ = os.RemoveAll(dir)
	}
	err = fillDemo(s, clock, dir, raw)
	if err == nil {
		err = s.fillDemoAssistants(ctx, dir)
	}
	if err != nil {
		cleanup()
		return nil, err
	}
	if s.Certificate != nil && s.Certificate.acme != nil {
		running.Go(func() { s.Certificate.acme.Run(ctx) })
	}
	running.Go(func() {
		tick := time.NewTicker(demoEtcdLook)
		defer tick.Stop()
		runs := time.NewTicker(demoRunTakes)
		defer runs.Stop()
		snapshots := map[string]demoAsked{}
		for {
			select {
			case <-ctx.Done():
				return
			case <-runs.C:
				_ = finishDemoSnapshots(ctx, s.Kube, s.Volume, clock(), snapshots)
			case <-tick.C:
				_ = refreshEtcdHealth(ctx, s.Kube, clock())
			}
		}
	})
	return cleanup, nil
}

func fillDemo(s *Server, clock func() time.Time, dir string, raw []byte) error {
	fleet, err := newDemoFleet(clock().UTC(), raw)
	if err != nil {
		return err
	}
	fleet.clock = clock
	scheme, mapper, err := demoScheme()
	if err != nil {
		return err
	}
	if err = os.MkdirAll(filepath.Join(dir, "management"), demoDirMode); err != nil {
		return fmt.Errorf("the demo's appliance: %w", err)
	}
	settings, err := fleet.managementSettings()
	if err != nil {
		return err
	}
	if err = os.WriteFile(filepath.Join(dir, "management", "settings.json"), settings, demoFileMode); err != nil {
		return fmt.Errorf("the demo's appliance: %w", err)
	}
	s.Appliance = &appliance.Appliance{Dir: dir, Release: demoName, Now: clock}
	if err = os.WriteFile(s.Appliance.KubeconfigPath(), nil, demoFileMode); err != nil {
		return fmt.Errorf("the demo's appliance: %w", err)
	}
	s.Kube = withDemoWebhook(fake.NewClientBuilder().WithScheme(scheme).WithRESTMapper(mapper).WithObjects(fleet.objects...).Build())
	s.Accounts = &demoAccounts{fleet: fleet}
	s.LocationAccounts = func(pve.Config) (Accounts, error) {
		return &demoAccounts{fleet: fleet, location: fleet.data.Site.ID}, nil
	}
	s.ConnectWorkload = fleet.connect
	s.Probe = func(context.Context, []netip.Addr) map[netip.Addr]bool { return map[netip.Addr]bool{} }
	s.OpenStore = func(*provisioner.BackupTarget, map[string][]byte) (provisioner.ObjectStore, error) {
		return nil, errors.New("the demo has no backup target")
	}
	s.Volume = &demoVolume{}
	s.NewKube = func([]byte) (client.Client, error) { return nil, errDemo }
	s.NewClientset = nil
	s.MakeTemplate = func(context.Context, *pve.Ticket, templates.Builder, *templates.Template) (int, error) {
		return 0, errDemo
	}
	s.PinChecks = &provisioner.ReleaseChecksums{
		HTTP: &http.Client{Transport: demoChannels{}}, GitHub: "https://github.com", Raw: "https://raw.githubusercontent.com",
	}
	s.Releases = &provisioner.ChannelServer{
		HTTP: &http.Client{Transport: demoChannels{}}, URLs: provisioner.DefaultChannelURLs, Pins: provisioner.DefaultReleasePins(),
		Checksums: s.PinChecks,
	}
	s.TalosClock = func(_ context.Context, _ []byte, address string) (bool, error) {
		return address != demoUnsyncedAddress, nil
	}
	s.TalosReleases = func(context.Context) ([]string, error) {
		return []string{templates.DefaultTalosVersion}, nil
	}
	s.ProxmoxURL, s.WorkloadPool, s.ClassNamespace, s.Namespace = "", demoPool, demoClassNamespace, demoNamespace
	if s.SessionMaxAge == 0 {
		s.SessionMaxAge = demoSessionMaxAge
	}
	if err = s.fillDemoCertificate(clock()); err != nil {
		return err
	}
	s.demo = &demoState{}
	s.clock = clock
	s.init()
	for i := range fleet.activity {
		if err = s.activityLog.add(&fleet.activity[i]); err != nil {
			return fmt.Errorf("the demo's activity: %w", err)
		}
	}
	return nil
}

func withDemoWebhook(c client.WithWatch) client.WithWatch {
	check := func(ctx context.Context, obj client.Object, old *clusterv1.Cluster) error {
		cluster, ok := obj.(*clusterv1.Cluster)
		if !ok {
			return nil
		}
		return cmp.Or(provisioner.ValidateNodeCustomisation(ctx, c, old, cluster), provisioner.ValidateAddresses(ctx, c, old, cluster))
	}
	return &demoKube{WithWatch: interceptor.NewClient(c, interceptor.Funcs{
		Create: func(ctx context.Context, kube client.WithWatch, obj client.Object, opts ...client.CreateOption) error {
			if err := check(ctx, obj, nil); err != nil {
				return err
			}
			return kube.Create(ctx, obj, opts...)
		},
		Update: func(ctx context.Context, kube client.WithWatch, obj client.Object, opts ...client.UpdateOption) error {
			var old clusterv1.Cluster
			if err := kube.Get(ctx, client.ObjectKeyFromObject(obj), &old); err != nil {
				return kube.Update(ctx, obj, opts...)
			}
			if err := check(ctx, obj, &old); err != nil {
				return err
			}
			return kube.Update(ctx, obj, opts...)
		},
	})}
}

type demoKube struct{ client.WithWatch }

func demoScheme() (*runtime.Scheme, *meta.DefaultRESTMapper, error) {
	scheme := runtime.NewScheme()
	for _, add := range []func(*runtime.Scheme) error{clientgoscheme.AddToScheme, clusterv1.AddToScheme} {
		if err := add(scheme); err != nil {
			return nil, nil, fmt.Errorf("the demo's scheme: %w", err)
		}
	}
	kinds := []schema.GroupVersionKind{demoHelmReleaseProxy, provisioner.NewLocationObject().GroupVersionKind()}
	for _, cp := range demoControlPlanes {
		kinds = append(kinds, cp)
	}
	versions := make([]schema.GroupVersion, 0, len(kinds))
	for _, gvk := range kinds {
		versions = append(versions, gvk.GroupVersion())
	}
	mapper := meta.NewDefaultRESTMapper(versions)
	for _, gvk := range kinds {
		scheme.AddKnownTypeWithName(gvk, &unstructured.Unstructured{})
		scheme.AddKnownTypeWithName(gvk.GroupVersion().WithKind(gvk.Kind+"List"), &unstructured.UnstructuredList{})
		mapper.Add(gvk, meta.RESTScopeNamespace)
	}
	return scheme, mapper, nil
}

type demoState struct {
	mu      sync.Mutex
	session *session
}

func (s *Server) demoGuard(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set(demoHeader, "1")
		signingIn := r.URL.Path == "/api/session" && r.Method != http.MethodGet
		if strings.HasPrefix(r.URL.Path, "/api/") && !signingIn && s.sessions.lookup(r) == nil {
			var err error
			if r, err = s.demoSignIn(w, r); err != nil {
				s.proxmoxError(w, r, err)
				return
			}
		}
		if r.Method == http.MethodGet || r.Method == http.MethodHead || demoRead(r) || demoAssistantRoute(r.URL.Path) {
			next.ServeHTTP(w, r)
			return
		}
		writeError(w, http.StatusForbidden, "the demo changes nothing. Install Kubehenge to manage clusters")
	})
}

func demoAssistantRoute(p string) bool {
	return p == "/mcp" || p == "/api/assistants" || strings.HasPrefix(p, "/oauth/") || strings.HasPrefix(p, "/api/assistants/") ||
		strings.HasPrefix(p, "/api/clusters/") && strings.HasSuffix(p, "/assistants")
}

func demoRead(r *http.Request) bool {
	p := r.URL.Path
	switch {
	case p == "/api/session", p == "/api/session/token", p == "/api/session/second-factor":
		return true
	case r.Method != http.MethodPost:
		return false
	case p == "/api/release-pins/check", p == "/api/setup/time-zone", p == "/api/setup/site-ca-roll",
		p == "/api/setup/check", p == "/api/clusters/proposal":
		return true
	case p == "/api/clusters":
		return r.URL.Query().Get("dryRun") == "All"
	case strings.HasPrefix(p, "/api/proxmox/nodes/") && strings.HasSuffix(p, "/free"):
		return true
	case strings.HasPrefix(p, "/api/clusters/") && (strings.HasSuffix(p, "/plan") || strings.HasSuffix(p, "/problem")):
		return true
	case p == "/api/setup/problem":
		return true
	}
	return false
}

func (s *Server) demoSignIn(w http.ResponseWriter, r *http.Request) (*http.Request, error) {
	d := s.demo
	d.mu.Lock()
	defer d.mu.Unlock()
	ctx := r.Context()
	if d.session != nil && s.sessions.lookup(withSession(ctx, r, d.session.id)) != nil {
		setSessionCookie(w, d.session.id)
		return withSession(ctx, r, d.session.id), nil
	}
	ticket, _, err := s.Accounts.SignIn(ctx, demoUser, demoName)
	if err != nil {
		return r, fmt.Errorf("signing in the demo's administrator: %w", err)
	}
	d.session = s.sessions.start(w, ticket, nil, false)
	return withSession(ctx, r, d.session.id), nil
}

func withSession(ctx context.Context, r *http.Request, id string) *http.Request {
	in := r.Clone(ctx)
	in.Header.Del("Cookie")
	in.AddCookie(&http.Cookie{Name: sessionCookie, Value: id, Path: "/", Secure: true, HttpOnly: true, SameSite: http.SameSiteStrictMode})
	return in
}

type demoChannels struct{}

func (demoChannels) RoundTrip(r *http.Request) (*http.Response, error) {
	body, ok := "", false
	switch {
	case r.URL.Host == "update.rke2.io":
		body, ok = demoChannelList("rke2r1"), true
	case r.URL.Host == "update.k3s.io":
		body, ok = demoChannelList("k3s1"), true
	case r.URL.Host == "github.com" && strings.HasSuffix(r.URL.Path, "/sha256sum-amd64.txt"):
		body, ok = demoChecksumFile(r.URL.Path), true
	case r.URL.Host == "raw.githubusercontent.com" && strings.HasSuffix(r.URL.Path, "/install.sh"):
		body, ok = "#!/bin/sh\n# install.sh of "+r.URL.Path+"\n", true
	case r.URL.Host == "dl.k8s.io" && strings.HasPrefix(r.URL.Path, "/release/stable-1."):
		minor := strings.TrimSuffix(strings.TrimPrefix(r.URL.Path, "/release/stable-1."), ".txt")
		body, ok = "v1."+minor+".2\n", true
	}
	status := http.StatusOK
	if !ok {
		status = http.StatusNotFound
	}
	return &http.Response{
		StatusCode: status, Status: http.StatusText(status), Proto: "HTTP/1.1", ProtoMajor: 1, ProtoMinor: 1,
		Header: http.Header{}, Body: io.NopCloser(strings.NewReader(body)), Request: r,
	}, nil
}

var demoReleaseFiles = []string{
	"rke2.linux-amd64.tar.gz", "rke2-images-core.linux-amd64.tar.zst", "rke2-images-canal.linux-amd64.tar.zst",
	"rke2-images-calico.linux-amd64.tar.zst", "rke2-images-cilium.linux-amd64.tar.zst",
	string(templates.K3s), "k3s-airgap-images-amd64.tar.zst",
}

func demoChecksumFile(path string) string {
	var b strings.Builder
	for _, f := range demoReleaseFiles {
		b.WriteString(demoDigest(path, f))
		b.WriteString("  ")
		b.WriteString(f)
		b.WriteString("\n")
	}
	return b.String()
}

func demoChannelList(suffix string) string {
	var list struct {
		Data []map[string]string `json:"data"`
	}
	for minor := 33; minor <= 37; minor++ {
		list.Data = append(list.Data, map[string]string{"id": fmt.Sprintf("v1.%d", minor), "latest": fmt.Sprintf("v1.%d.0+%s", minor, suffix)})
	}
	list.Data = append(list.Data, map[string]string{"id": "stable", "latest": "v1.36.0+" + suffix})
	raw, _ := json.Marshal(list) //nolint:errchkjson // maps of strings always encode
	return string(raw)
}

type demoVolume struct{ objects sync.Map }

const demoVolumeSize = 20 << 30

func (v *demoVolume) Open(context.Context, string) (provisioner.VolumeStore, error) { //nolint:ireturn // BackupVolume's own signature
	return v, nil
}

func (*demoVolume) Done(context.Context, string) error { return nil }

func (*demoVolume) Room(context.Context) (int64, int64, error) {
	return demoVolumeSize, demoVolumeSize, nil
}

func (v *demoVolume) List(_ context.Context, prefix string) ([]provisioner.StoredObject, error) {
	var out []provisioner.StoredObject
	v.objects.Range(func(_, value any) bool {
		if o, ok := value.(provisioner.StoredObject); ok && strings.HasPrefix(o.Key, prefix) {
			out = append(out, o)
		}
		return true
	})
	return out, nil
}

func (v *demoVolume) Put(_ context.Context, key string, _ io.Reader, metadata map[string]string) (int64, error) {
	v.objects.Store(key, provisioner.StoredObject{Key: key, Metadata: metadata})
	return 0, nil
}

func (v *demoVolume) Stat(_ context.Context, key string) (provisioner.StoredObject, error) {
	value, _ := v.objects.Load(key)
	if o, ok := value.(provisioner.StoredObject); ok {
		return o, nil
	}
	return provisioner.StoredObject{}, provisioner.ErrNoObject
}

func (*demoVolume) Get(context.Context, string) (io.ReadCloser, error) {
	return nil, provisioner.ErrNoObject
}

func (*demoVolume) Remove(context.Context, string) error { return errDemo }

func (*demoVolume) PresignGet(context.Context, string, time.Duration) (string, error) {
	return "", errDemo
}
