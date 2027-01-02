package ui

import (
	"crypto/ed25519"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	corev1 "k8s.io/api/core/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/kubehenge/kubehenge/pkg/appliance"
	"github.com/kubehenge/kubehenge/pkg/notify"
	"github.com/kubehenge/kubehenge/pkg/provisioner"
	"github.com/kubehenge/kubehenge/pkg/release"
)

const (
	demoRunning  = "v0.9.0"
	demoNewer    = "v0.10.0"
	demoIndexURL = "https://releases.example.org/index.json"

	demoMiB               = demoGiB >> 10
	demoSnapshotBytes     = 160 * demoMiB
	demoStoredBytes       = 38 * demoMiB
	demoSnapshotEveryHour = 24
	demoSnapshotsKept     = 14
)

type demoSink struct{}

func (demoSink) RoundTrip(r *http.Request) (*http.Response, error) {
	return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader("")), Request: r}, nil
}

type demoIndex struct{ index, signature string }

func (d demoIndex) RoundTrip(r *http.Request) (*http.Response, error) {
	body := d.index
	if strings.HasSuffix(r.URL.Path, ".sig") {
		body = d.signature
	}
	return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(body)), Request: r}, nil
}

func demoUpgrades(dir string, clock func() time.Time) (*Upgrades, error) {
	public, private, err := ed25519.GenerateKey(nil)
	if err != nil {
		return nil, fmt.Errorf("the demo's release key: %w", err)
	}
	ix := release.Index{Expires: clock().AddDate(0, 1, 0).UTC()}
	for _, v := range []string{demoRunning, demoNewer} {
		ix.Releases = append(ix.Releases, release.Release{
			Version: v, URL: "https://releases.example.org/" + v, SHA256: demoDigest(v, "release"), KeepsMachines: v == demoRunning,
		})
	}
	index, err := json.Marshal(ix)
	if err != nil {
		return nil, fmt.Errorf("the demo's releases: %w", err)
	}
	return &Upgrades{
		Spool: appliance.Spool(filepath.Join(dir, "spool")), Index: demoIndexURL, SettingsPath: filepath.Join(dir, "upgrades.json"),
		HTTP: &http.Client{Transport: demoIndex{string(index), release.Sign(index, private)}},
		Now:  clock, Current: demoRunning, Keys: []ed25519.PublicKey{public},
	}, nil
}

func demoTargets() []client.Object {
	targets := map[string]string{
		notify.PurposeWebhook: "https://chat.example.org/hooks/kubehenge",
		notify.PurposeNtfy:    "https://ntfy.example.org/kubehenge",
	}
	objects := make([]client.Object, 0, len(targets))
	for purpose, address := range targets {
		objects = append(objects, &corev1.Secret{
			Namespace: demoNamespace, Name: provisioner.CredentialName("", purpose),
			Type: provisioner.CredentialType, Data: map[string][]byte{"url": []byte(address)},
		})
	}
	return objects
}

func fillDemoAdmin(s *Server, clock func() time.Time, dir string) error {
	s.NotifyClient = &http.Client{Transport: demoSink{}}
	var err error
	if s.Upgrades, err = demoUpgrades(dir, clock); err != nil {
		return err
	}
	if err = fillDemoSendings(dir, clock()); err != nil {
		return err
	}
	return fillDemoEtcdBackups(s.Appliance, "offsite", clock())
}

func fillDemoSendings(dir string, now time.Time) error {
	sent := notifySent{At: now.Add(-20 * time.Hour), Title: "Template refresh succeeded"}
	return writeDemoJSON(filepath.Join(dir, notifyStateFile), notifyState{
		Since: now.AddDate(0, 0, -30), Sent: map[string]notifySent{"webhook": sent, "ntfy": sent},
	})
}

func fillDemoEtcdBackups(a *appliance.Appliance, target string, now time.Time) error {
	store := &demoVolume{}
	var last provisioner.EtcdSnapshot
	for _, days := range []int{2, 1, 0} {
		at := now.AddDate(0, 0, -days).Add(-3 * time.Hour).Truncate(time.Second)
		last = provisioner.EtcdSnapshot{
			Name: provisioner.EtcdSnapshotName(at, "v1.37.1"), Time: at, StoredSize: demoStoredBytes,
			Size: demoSnapshotBytes, KubernetesVersion: "v1.37.1", Distribution: "talos", EtcdVersion: "3.6.5",
		}
		key := provisioner.ManagementEtcdFolder("") + "/" + last.Name
		store.objects.Store(key, provisioner.StoredObject{Key: key, Size: last.StoredSize, Metadata: map[string]string{
			provisioner.SnapshotMetaKubernetes: last.KubernetesVersion, provisioner.SnapshotMetaDistribution: last.Distribution,
			provisioner.SnapshotMetaEtcd: last.EtcdVersion, provisioner.SnapshotMetaSize: strconv.FormatInt(last.Size, 10),
		}})
	}
	a.OpenStore = func(*provisioner.BackupTarget, map[string][]byte) (provisioner.ObjectStore, error) { return store, nil }
	dir := filepath.Join(a.Dir, "etcd-backup")
	if err := os.MkdirAll(dir, demoDirMode); err != nil {
		return fmt.Errorf("the demo's backups: %w", err)
	}
	for name, v := range map[string]any{
		"settings.json": appliance.EtcdBackupSettings{Target: target, EveryHours: demoSnapshotEveryHour, Keep: demoSnapshotsKept, By: demoUser, Since: now.AddDate(0, -2, 0)},
		"keys.json":     map[string]any{"accessKeyID": demoName, "secretAccessKey": demoName, "recipient": demoName},
		"status.json":   map[string]any{"last": last},
	} {
		if err := writeDemoJSON(filepath.Join(dir, name), v); err != nil {
			return err
		}
	}
	return nil
}

func writeDemoJSON(path string, v any) error {
	raw, err := json.Marshal(v)
	if err != nil {
		return fmt.Errorf("the demo's %s: %w", filepath.Base(path), err)
	}
	if err = os.WriteFile(path, raw, demoFileMode); err != nil {
		return fmt.Errorf("the demo's appliance: %w", err)
	}
	return nil
}
