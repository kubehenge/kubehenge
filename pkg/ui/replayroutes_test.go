package ui

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	apiextensionsv1 "k8s.io/apiextensions-apiserver/pkg/apis/apiextensions/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	clusterv1 "sigs.k8s.io/cluster-api/api/core/v1beta2"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/kubehenge/kubehenge/pkg/appliance"
	"github.com/kubehenge/kubehenge/pkg/assist"
	"github.com/kubehenge/kubehenge/pkg/backupstore"
	"github.com/kubehenge/kubehenge/pkg/notify"
	"github.com/kubehenge/kubehenge/pkg/provisioner"
	"github.com/kubehenge/kubehenge/pkg/pve"
	"github.com/kubehenge/kubehenge/pkg/templates"
)

// routeCase is calls of one person's: all but the last make the state the last one needs.
type routeCase struct {
	name, user string
	setup      func(*testing.T) (*harness, []routeCall)
}

type routeCall struct {
	action string
	args   *assist.Args
	// enter is what a person types on the request's card.
	enter map[string]string
}

func entering(c routeCall, enter map[string]string) routeCall {
	c.enter = enter
	return c
}

func call(action string, args *assist.Args) routeCall { return routeCall{action: action, args: args} }

func onOne(args *assist.Args) *assist.Args {
	args.Namespace, args.Cluster = "default", "one"
	return args
}

func bodied(body string) *assist.Args { return &assist.Args{Body: json.RawMessage(body)} }

func marshalled(t *testing.T, v any) json.RawMessage {
	t.Helper()
	raw, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

func previewing(calls ...routeCall) func(*testing.T) (*harness, []routeCall) {
	return func(t *testing.T) (*harness, []routeCall) {
		t.Helper()
		h, _ := previewHarness(t, nil)
		return h, calls
	}
}

func onHealth(calls ...routeCall) func(*testing.T) (*harness, []routeCall) {
	return func(t *testing.T) (*harness, []routeCall) {
		t.Helper()
		h, _ := healthHarness(t)
		return h, calls
	}
}

func onEtcd(prepare func(*etcdHarness), c routeCall) func(*testing.T) (*harness, []routeCall) {
	return func(t *testing.T) (*harness, []routeCall) {
		t.Helper()
		h := etcdSnapshotting(t)
		if prepare != nil {
			prepare(h)
		}
		return h.harness, []routeCall{c}
	}
}

func onBackups(body string) func(*testing.T) (*harness, []routeCall) {
	return func(t *testing.T) (*harness, []routeCall) {
		t.Helper()
		h, v := backupsHarness(t)
		v.settled(t)
		return h, []routeCall{call("restore_backup", onOne(bodied(body)))}
	}
}

func templated(t *testing.T, objects ...client.Object) *harness {
	t.Helper()
	h := newHarness(t, objects...)
	withTemplates(t, h)
	h.server.MakeTemplate = func(context.Context, *pve.Ticket, templates.Builder, *templates.Template) (int, error) { return 0, nil }
	return h
}

func onTemplates(c routeCall) func(*testing.T) (*harness, []routeCall) {
	return func(t *testing.T) (*harness, []routeCall) {
		t.Helper()
		return templated(t), []routeCall{c}
	}
}

func rollingABuild(t *testing.T) (*harness, []routeCall) {
	t.Helper()
	one := cluster("default", "one")
	one.Annotations = map[string]string{"kubehenge.dev/node-image": "2026-10-10T00:00:00Z"}
	settled(one, time.Date(2026, 10, 13, 8, 0, 0, 0, time.UTC))
	one.Status.ControlPlane = &clusterv1.ClusterControlPlaneStatus{DesiredReplicas: new(int32), UpToDateReplicas: new(int32)}
	h := templated(t, one)
	class := &clusterv1.ClusterClass{}
	if err := h.kube.Get(t.Context(), client.ObjectKey{Namespace: "kubehenge-system", Name: "kubehenge-rke2"}, class); err != nil {
		t.Fatal(err)
	}
	builds, err := provisioner.NodeImageBuilds{templates.LineKey([]string{"kubehenge", "rke2-almalinux-10"}): {
		time.Date(2026, 10, 1, 0, 0, 0, 0, time.UTC), time.Date(2026, 10, 15, 0, 0, 0, 0, time.UTC),
	}}.Encode()
	if err != nil {
		t.Fatal(err)
	}
	class.Annotations[provisioner.NodeImageBuildsAnnotation] = builds
	if err = h.kube.Update(t.Context(), class); err != nil {
		t.Fatal(err)
	}
	return h, []routeCall{call("roll_out_template", &assist.Args{VMID: 9004})}
}

func rotatingKey(t *testing.T) (*harness, []routeCall) {
	t.Helper()
	c := cluster("default", "one")
	c.Spec.Topology.Variables = append(c.Spec.Topology.Variables, clusterv1.ClusterVariable{Name: gitopsVariable, Value: apiextensionsv1.JSON{
		Raw: []byte(`{"enabled":true,"auth":"deployKey","repository":{"url":"ssh://git@git.example.org/a/b.git"}}`),
	}})
	keys := &corev1.Secret{
		Namespace: "default", Name: "one-gitops",
		Data: map[string][]byte{
			"identity":     []byte("PRIVATE"),
			"identity.pub": []byte("ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIOMqqnkVzrm0SdG6UOoqKLsabgH5C9okWi0dh2l9GKJl kubehenge default/one\n"),
		},
	}
	h := newHarness(t, c, keys)
	h.server.ProbeDeployKey = func(context.Context, *provisioner.GitOps, []byte) (bool, error) { return false, nil }
	return h, []routeCall{call("rotate_deploy_key", onOne(&assist.Args{}))}
}

// onManagement is an appliance with its management cluster and backups of it set up.
func onManagement(c routeCall) func(*testing.T) (*harness, []routeCall) {
	return func(t *testing.T) (*harness, []routeCall) {
		t.Helper()
		h := newHarness(t)
		a := withManagementCluster(t, h)
		a.Talos = &managementTalos{}
		store := &uiStore{objects: map[string]provisioner.StoredObject{}, data: map[string][]byte{}}
		a.OpenStore = func(*provisioner.BackupTarget, map[string][]byte) (provisioner.ObjectStore, error) { return store, nil }
		saved := a.SavedSettings()
		saved.BackupTargets = []appliance.BackupTarget{{Name: "minio", Endpoint: "https://minio.lab.internal", Bucket: "backups"}}
		if err := os.WriteFile(filepath.Join(a.Dir, "management", "settings.json"), marshalled(t, saved), 0o600); err != nil {
			t.Fatal(err)
		}
		requireStatePassphrase(t, a)
		b := h.browser()
		b.signIn("admin@pve")
		expect(t, b.do("PUT", "/api/appliance/etcd-backups",
			`{"target":"minio","everyHours":6,"keep":3,"accessKeyID":"AKID","secretAccessKey":"secret","passphrase":"`+statePassphrase+`"}`), http.StatusOK)
		t.Cleanup(func() {
			for h.server.managementBackupsOf(context.WithoutCancel(t.Context())).Taking {
				time.Sleep(10 * time.Millisecond)
			}
		})
		return h, []routeCall{c}
	}
}

// changingSettings changes a DNS server, which applying the management cluster would take on.
func changingSettings(t *testing.T) (*harness, []routeCall) {
	t.Helper()
	h := newHarness(t)
	a := withManagementCluster(t, h)
	settings := a.SavedSettings()
	// A documentation address, which no server answers, so the DNS check only warns.
	settings.DNSServers = []string{"192.0.2.2"}
	return h, []routeCall{call("change_management_cluster", &assist.Args{Body: marshalled(t, settings)})}
}

func pinning(then ...routeCall) func(*testing.T) (*harness, []routeCall) {
	return func(t *testing.T) (*harness, []routeCall) {
		t.Helper()
		h, _ := pinHarness(t)
		b := h.browser()
		b.signIn("admin@pve")
		rec := b.do("POST", "/api/release-pins/check", `{"version":"`+pinnedK3s+`"}`)
		expect(t, rec, http.StatusOK)
		var shown releasePinView
		if err := json.Unmarshal(rec.Body.Bytes(), &shown); err != nil {
			t.Fatal(err)
		}
		return h, append([]routeCall{call("set_release_pin", bodied(fmt.Sprintf(`{"version":%q,"file":%q,"script":%q}`, pinnedK3s, shown.File, shown.Script)))}, then...)
	}
}

func stated(step string, args *assist.Args) *assist.Args {
	args.Step = step
	return args
}

var passphrased = map[string]string{cardPassphrase: statePassphrase}

func certificateCase(t *testing.T) (*harness, []routeCall) {
	t.Helper()
	h, _, _ := administered(t)
	b := goodCertificate(t, h)
	change := func(step, body string) routeCall {
		return call("change_certificate", stated(step, bodied(body)))
	}
	return h, []routeCall{
		change("self_signed", ""), change("appliance_ca", ""), change("installer", ""),
		change("address", fmt.Sprintf(`{"name":%q}`, certificateHost)),
		entering(call("change_certificate", &assist.Args{Step: "upload", Body: marshalled(t, uploadedCertificate{Certificate: string(b.CertPEM)})}),
			map[string]string{cardPrivateKey: string(b.KeyPEM)}),
	}
}

func orderingCase(t *testing.T) (*harness, []routeCall) {
	t.Helper()
	r := administeredWithACME(t)
	dns := `{"directory":"letsencrypt","proof":"dns-01","dnsProvider":"fake","dnsCredentials":{"FAKE_TOKEN":""}}`
	return r.h, []routeCall{
		entering(call("change_certificate", stated("acme", bodied(dns))), map[string]string{cardDNSCredential + "FAKE_TOKEN": "t0ken"}),
	}
}

// reordering is an issued ACME certificate, ordered once more.
func reordering(t *testing.T) (*harness, []routeCall) {
	t.Helper()
	r := administeredWithACME(t)
	acmeView(t, r.a.do("PUT", "/api/appliance/certificate/acme", stagingRequest), http.StatusAccepted)
	waitFor(t, "the issued state", func() bool {
		v := acmeView(t, r.a.do("GET", "/api/appliance/certificate", ""), http.StatusOK)
		return v != nil && v.State == "issued"
	})
	return r.h, []routeCall{call("change_certificate", &assist.Args{Step: "order"})}
}

func credentialCase(t *testing.T) (*harness, []routeCall) {
	t.Helper()
	h, _ := previewHarness(t, nil)
	gitops := func() *assist.Args { return onOne(&assist.Args{Purpose: "gitops"}) }
	keyed := gitops()
	keyed.Body = json.RawMessage(`{}`)
	return h, []routeCall{
		entering(call(assist.ActionCredential, keyed), map[string]string{"gitops.username": "u", "gitops.password": "p"}),
		call(assist.ActionCredential, &assist.Args{Namespace: "default", Cluster: "one", Purpose: "gitops", Undo: true}),
		entering(call(assist.ActionCredential, &assist.Args{Purpose: "dns01", Body: json.RawMessage(`{}`)}),
			map[string]string{"dns01.token": "tok-entered"}),
		call(assist.ActionCredential, &assist.Args{Purpose: "dns01", Undo: true}),
	}
}

func targetKeyCase(t *testing.T) (*harness, []routeCall) {
	t.Helper()
	h := withTarget(t, "offsite")
	return h, []routeCall{
		entering(call(assist.ActionCredential, &assist.Args{Target: "offsite", Body: json.RawMessage(`{}`)}),
			map[string]string{"backup.accessKeyID": "AKID", "backup.secretAccessKey": "s"}),
		call(assist.ActionCredential, &assist.Args{Target: "offsite", Undo: true}),
	}
}

// unattended is an appliance whose management cluster upgrades can be kept automatic.
func unattended(t *testing.T) (*harness, []routeCall) {
	t.Helper()
	h := newHarness(t)
	h.clock = time.Now()
	withUpgrades(t, h)
	a := withManagementCluster(t, h)
	applyAs(t, a, h.server)
	return h, []routeCall{
		call("set_appliance_upgrades", &assist.Args{Step: "management"}),
		call("set_appliance_upgrades", &assist.Args{Step: "management_token"}),
	}
}

func managing(calls ...routeCall) func(*testing.T) (*harness, []routeCall) {
	return func(t *testing.T) (*harness, []routeCall) {
		t.Helper()
		h, _ := onManagement(routeCall{})(t)
		return h, calls
	}
}

func cancelling(t *testing.T) (*harness, []routeCall) {
	t.Helper()
	h, _ := onManagement(routeCall{})(t)
	before := func(ctx context.Context, _ *appliance.Job) error {
		<-ctx.Done()
		return ctx.Err()
	}
	ticket := &pve.Ticket{Username: "admin@pve", Ticket: "PVE:admin@pve:1", CSRF: "csrf", Issued: time.Now()}
	if err := h.server.Appliance.Remove(statePassphrase, appliance.KeepBackups, ticket, before, func(context.Context, *appliance.Job) {}); err != nil {
		t.Fatal(err)
	}
	return h, []routeCall{call("change_management_cluster", &assist.Args{Step: "cancel"})}
}

// recovering is an appliance with backups of its management cluster on the cluster's own volume.
func recovering(t *testing.T) (*harness, []routeCall) {
	t.Helper()
	h := newHarness(t)
	h.clock = time.Now()
	a := withManagementCluster(t, h)
	a.Talos = &managementTalos{}
	volume := backupstore.Dir{Root: t.TempDir()}
	a.OpenVolume = func(context.Context) (provisioner.ObjectStore, error) { return volume, nil }
	applyAs(t, a, h.server)
	if a.VolumeBackups() == nil {
		t.Fatal("no backups on the volume")
	}
	return h, []routeCall{call("recover_management_cluster", &assist.Args{Step: "recover"})}
}

// importing is a new appliance that imports another's export and then recovers its management cluster.
func importing(step string) func(*testing.T) (*harness, []routeCall) {
	return func(t *testing.T) (*harness, []routeCall) {
		t.Helper()
		h := newHarness(t)
		a, _, store := managementWithTarget(t, h)
		admin := h.browser()
		admin.signIn("admin@pve")
		setUpBackups(t, admin)
		expect(t, admin.do("POST", "/api/appliance/etcd-backups/snapshots", ""), http.StatusAccepted)
		var snapshot string
		for deadline := time.Now().Add(30 * time.Second); snapshot == ""; time.Sleep(10 * time.Millisecond) {
			if time.Now().After(deadline) {
				t.Fatal("no snapshot was taken")
			}
			if v := managementBackupsOf(t, admin); !v.Taking && v.Last != nil {
				snapshot = v.Last.Name
			}
		}
		rec := admin.do("POST", "/api/appliance/export", `{"passphrase":"`+statePassphrase+`","exportPassphrase":"`+exportSecret+`"}`)
		expect(t, rec, http.StatusOK)
		fresh := newHarness(t)
		fresh.server.Appliance = &appliance.Appliance{
			Dir: t.TempDir(), KeyDir: t.TempDir(), Tofu: fakeTofu, Log: slog.New(slog.DiscardHandler), KeyWorkFactor: 10,
			Talos:     &managementTalos{},
			OpenStore: func(*provisioner.BackupTarget, map[string][]byte) (provisioner.ObjectStore, error) { return store, nil },
		}
		// The fake tofu opens a state with the key its first apply was given, which it noted there.
		key, err := os.ReadFile(filepath.Join(a.Dir, "state-key"))
		if err != nil {
			t.Fatal(err)
		}
		if err = os.WriteFile(filepath.Join(fresh.server.Appliance.Dir, "state-key"), key, 0o600); err != nil { //nolint:gosec // the test's own temporary folder
			t.Fatal(err)
		}
		t.Cleanup(fresh.server.finishing.Wait)
		recovery := &assist.Args{Step: step, Snapshot: snapshot}
		return fresh, []routeCall{
			entering(call("change_management_cluster", &assist.Args{Step: "import", Body: marshalled(t, map[string][]byte{"bundle": rec.Body.Bytes()})}),
				map[string]string{cardExportPassphrase: exportSecret}),
			// The import keeps the key, so no passphrase is asked for.
			call("recover_management_cluster", recovery),
		}
	}
}

const plainSpec = `apiVersion: cluster.x-k8s.io/v1beta2
kind: Cluster
metadata:
  name: web
  namespace: default
spec:
  topology:
    classRef:
      name: kubehenge-rke2
    version: v1.36.5+rke2r1
    controlPlane:
      replicas: 3
    workers:
      machineDeployments:
      - class: worker
        name: md-0
        replicas: 2
    variables:
    - name: controlPlaneEndpoint
      value: 10.0.0.20
    - name: storage
      value: local-lvm
    - name: network
      value: {bridge: vmbr0, addresses: [10.0.0.21-10.0.0.29], prefix: 24, gateway: 10.0.0.1, dnsServers: [10.0.0.1]}
`

func routeCases() []routeCase {
	worker := onOne(&assist.Args{Machine: "one-w-1"})
	undoWorker := onOne(&assist.Args{Machine: "one-w-1", Undo: true})
	node := onOne(&assist.Args{Machine: "one-md-0-a"})
	undoNode := onOne(&assist.Args{Machine: "one-md-0-a", Undo: true})
	return []routeCase{
		{name: "create", setup: func(t *testing.T) (*harness, []routeCall) {
			t.Helper()
			return newHarness(t), []routeCall{call("create_cluster", bodied(createBody))}
		}},
		{name: "create from a spec", setup: func(t *testing.T) (*harness, []routeCall) {
			t.Helper()
			spec := marshalled(t, map[string]string{"spec": plainSpec})
			return newHarness(t), []routeCall{call("create_cluster", bodied(string(spec)))}
		}},
		{name: "change", setup: previewing(call("add_nodes", onOne(bodied(`{"workerPools":{"md-0":4}}`))))},
		{name: "remove a machine", setup: previewing(call("remove_nodes", worker))},
		{name: "cordon", setup: onHealth(call("cordon_machine", node))},
		{name: "uncordon", setup: onHealth(call("cordon_machine", node), call("cordon_machine", undoNode))},
		{name: "silence", setup: func(t *testing.T) (*harness, []routeCall) {
			t.Helper()
			h, _ := previewHarness(t, nil)
			until := marshalled(t, silenceRequest{Until: h.clock.Add(time.Hour)})
			return h, []routeCall{
				call("silence_alerts", onOne(&assist.Args{Body: until})),
				call("silence_alerts", onOne(&assist.Args{Undo: true})),
				call("silence_alerts", onOne(&assist.Args{Machine: "one-w-1", Body: until})),
				call("silence_alerts", undoWorker),
			}
		}},
		{name: "defragment", setup: onEtcd(nil, call("defragment_etcd", onOne(&assist.Args{})))},
		{name: "test notifications", setup: func(t *testing.T) (*harness, []routeCall) {
			t.Helper()
			h := newHarness(t)
			notifyTarget(t, h, notify.PurposeWebhook, map[string]string{"url": newHook(t).URL})
			return h, []routeCall{call("test_notifications", &assist.Args{})}
		}},
		{name: "back up", setup: previewing(call("back_up_cluster", onOne(&assist.Args{})))},
		{name: "etcd snapshot", setup: onEtcd(nil, call("take_etcd_snapshot", onOne(&assist.Args{})))},
		{name: "management snapshot", setup: onManagement(call("snapshot_management_cluster", &assist.Args{}))},
		{name: "stop management backups", setup: onManagement(call("change_lossy_settings", &assist.Args{Undo: true}))},
		{name: "retry a Talos upgrade", setup: func(t *testing.T) (*harness, []routeCall) {
			t.Helper()
			c := talosCluster("one")
			c.Annotations = map[string]string{
				provisioner.TalosImageAnnotation: "v1.14.3", provisioner.TalosUpgradeFailedAnnotation: "one-cp-1: not Ready",
			}
			return newHarness(t, talosClass("v1.14.3", "v1.14.4"), c), []routeCall{call("continue_upgrade", onOne(&assist.Args{}))}
		}},
		{name: "add-on changes", setup: previewing(call("continue_upgrade", onOne(&assist.Args{Step: "addon-changes"})))},
		{name: "reboot", setup: onHealth(call("reboot_machine", onOne(&assist.Args{Machine: "one-md-0-a"})))},
		{name: "replace and keep", setup: previewing(call("replace_machine", worker), call("replace_machine", undoWorker))},
		{name: "delete a cluster", setup: previewing(call("delete_cluster", onOne(&assist.Args{})))},
		{name: "delete a backup", setup: previewing(call("delete_backup", onOne(&assist.Args{Backup: "kept"})))},
		{name: "delete removed snapshots", setup: func(t *testing.T) (*harness, []routeCall) {
			t.Helper()
			h, _ := onTheVolume(t)
			if err := h.kube.Delete(t.Context(), h.cluster()); err != nil {
				t.Fatal(err)
			}
			return h.harness, []routeCall{call("delete_backup", onOne(&assist.Args{Step: "removed-snapshots"}))}
		}},
		{name: "restore", user: "dev@pve", setup: onBackups(`{"backup":"velero-scheduled-20261012020000","namespaces":["shop","web"]}`)},
		{name: "restore without volume data", user: "dev@pve", setup: onBackups(`{"backup":"shop-20261011","namespaces":["shop"],"volumeData":false}`)},
		{name: "restore etcd", setup: func(t *testing.T) (*harness, []routeCall) {
			t.Helper()
			h := etcdSnapshotting(t)
			h.setClass(map[string]string{provisioner.AutomaticRestoreAnnotation: "true"})
			return h.harness, []routeCall{call("restore_etcd", onOne(&assist.Args{Snapshot: h.name}))}
		}},
		{name: "recover the control plane", setup: onEtcd(func(h *etcdHarness) {
			h.setClass(map[string]string{provisioner.AutomaticRestoreAnnotation: "true"})
			h.stall(provisioner.RollStalledUnreachable)
		}, call("recover_control_plane", onOne(&assist.Args{Machine: "one-cp-a"})))},
		{name: "forget a machine", setup: func(t *testing.T) (*harness, []routeCall) {
			t.Helper()
			stuck := clusterMachine("one", "one-cp-1")
			stuck.Finalizers = []string{clusterv1.MachineFinalizer}
			stuck.DeletionTimestamp = &metav1.Time{Time: time.Now().Add(-time.Hour)}
			h := newHarness(t, cluster("default", "one"), stuck, clusterMachine("one", "one-cp-2"))
			return h, []routeCall{call("forget_machine", onOne(&assist.Args{Machine: "one-cp-1"}))}
		}},
		{name: "abandon a deletion", setup: onEtcd((*etcdHarness).deleting, call("abandon_deletion", onOne(&assist.Args{})))},
		{name: "rotate a deploy key", setup: rotatingKey},
		{name: "pin a release", setup: pinning()},
		{name: "remove a pin", setup: pinning(call("set_release_pin", &assist.Args{Version: pinnedK3s, Undo: true}))},
		{name: "upgrade the appliance", setup: func(t *testing.T) (*harness, []routeCall) {
			t.Helper()
			h := newHarness(t)
			withUpgrades(t, h)
			return h, []routeCall{call("upgrade_appliance", &assist.Args{Version: "0.3.0"})}
		}},
		{name: "upgrade settings", setup: func(t *testing.T) (*harness, []routeCall) {
			t.Helper()
			h := newHarness(t)
			withUpgrades(t, h)
			return h, []routeCall{call("set_appliance_upgrades", bodied(`{"policy":"minor","hour":4}`))}
		}},
		{name: "stop automatic upgrades", setup: func(t *testing.T) (*harness, []routeCall) {
			t.Helper()
			h := newHarness(t)
			withUpgrades(t, h)
			a := withManagementCluster(t, h)
			applyAs(t, a, h.server)
			return h, []routeCall{call("set_appliance_upgrades", &assist.Args{Undo: true})}
		}},
		{name: "management settings", setup: changingSettings},
		{name: "certificate", setup: certificateCase},
		{name: "order a certificate", setup: orderingCase},
		{name: "order again", setup: reordering},
		{name: "management backups", setup: onManagement(entering(call("change_management_cluster", &assist.Args{
			Step: "backups", Body: json.RawMessage(`{"target":"minio","everyHours":6,"keep":3}`),
		}), passphrased))},
		{name: "credentials", setup: credentialCase},
		{name: "a backup target's key", setup: targetKeyCase},
		{name: "accept upgrade findings", setup: onHealth(call("continue_upgrade", onOne(&assist.Args{Step: "accept", Version: "v1.38.1"})))},
		{name: "unattended upgrades", setup: unattended},
		{name: "take over", setup: managing(entering(call("change_management_cluster", &assist.Args{Step: "take_over"}), passphrased))},
		{name: "cancel a run", setup: cancelling},
		{name: "state passphrase", setup: managing(
			entering(call("change_management_cluster", &assist.Args{Step: "state_passphrase", Body: json.RawMessage(`{"required":false}`)}), passphrased),
			entering(call("change_management_cluster", &assist.Args{Step: "state_passphrase", Body: json.RawMessage(`{"required":true}`)}),
				map[string]string{cardNewPassphrase: statePassphrase}),
		)},
		{name: "rotate the spec key", setup: managing(call("change_management_cluster", &assist.Args{Step: "spec_key"}))},
		{name: "import and restore", setup: importing("restore")},
		{name: "import and recreate", setup: importing("recreate")},
		{name: "recover", setup: recovering},
		{name: "remove the management cluster", setup: managing(entering(call("remove_management_cluster", &assist.Args{}), passphrased))},
		{name: "build a template", setup: onTemplates(call("build_template", bodied(
			`{"distribution":"kubeadm","kubernetesVersion":"v1.37.1","nodeOS":"rocky-10","node":"pve1","storage":"ceph","importStorage":"local"}`)))},
		{name: "refresh templates", setup: func(t *testing.T) (*harness, []routeCall) {
			t.Helper()
			h := templated(t, refreshConfigMap("false", map[string]string{"state": "failed", "lines": "kubehenge-rke2-almalinux-10"}), requestsConfigMap())
			return h, []routeCall{call("build_template", &assist.Args{Step: "refresh"})}
		}},
		{name: "roll out a template", setup: rollingABuild},
		{name: "delete a template", setup: onTemplates(call("delete_template", &assist.Args{VMID: 9004}))},
		{name: "back up the appliance", setup: func(t *testing.T) (*harness, []routeCall) {
			t.Helper()
			h := newHarness(t)
			h.server.Appliance = &appliance.Appliance{Dir: t.TempDir()}
			h.server.ApplianceVMID = 151
			return h, []routeCall{call("add_appliance_backup", &assist.Args{})}
		}},
		{name: "change access", setup: func(t *testing.T) (*harness, []routeCall) {
			t.Helper()
			a := newAsking(t, assist.Allowed, "silence_alerts")
			one := func(change *assist.Access) routeCall {
				return call(assist.ActionChangeAccess, onOne(&assist.Args{Grant: a.grant.ID, Body: marshalled(t, change)}))
			}
			return a.harness, []routeCall{
				one(&assist.Access{Right: &assist.Right{Name: "silence_alerts", State: assist.Off}}),
				one(&assist.Access{ReadOnly: new(true)}),
				one(&assist.Access{APIToken: &assist.TokenOrder{Create: "ci"}}),
				one(&assist.Access{APIToken: &assist.TokenOrder{Delete: "ci"}}),
			}
		}},
	}
}

// idle waits for the jobs a call started, which write below the test's folders.
func idle(s *Server) {
	a := s.Appliance
	if a == nil {
		return
	}
	for j := a.Current(); j != nil && j.State == appliance.StateRunning; j = a.Current() {
		time.Sleep(10 * time.Millisecond)
	}
	templateBuildEnded(a)
}

// What a person approves must run: every route's handler takes the body its preview took.
func TestEveryPreviewedCallIsOneItsHandlerTakes(t *testing.T) {
	t.Parallel()
	var mu sync.Mutex
	var ran []string
	t.Cleanup(func() {
		slices.Sort(ran)
		if got, want := slices.Compact(ran), assist.ReplayRoutes(); !t.Failed() && !slices.Equal(got, want) {
			t.Errorf("routes run:\n%s\nwant:\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
		}
	})
	for _, c := range routeCases() {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			h, calls := c.setup(t)
			name := c.user
			if name == "" {
				name = "admin@pve"
			}
			for _, one := range calls {
				u := previewUser(t, h, name)
				u.ticket = &pve.Ticket{Username: name, Ticket: "PVE:" + name + ":1", CSRF: "csrf", Issued: h.clock}
				rep, err := assist.ReplayOf(one.action, one.args)
				if err != nil {
					t.Fatal(err)
				}
				p, secrets, no := h.server.previewReplay(t.Context(), u, one.action, &rep)
				if no != nil || (secrets == nil) != (one.enter == nil) {
					t.Fatalf("%s: preview refused: %+v, secrets %v", rep.Route, no, secrets)
				}
				if secrets != nil {
					h.server.approvers.Store(t.Name(), approval{secrets: one.enter})
					q := &assist.Request{ID: t.Name(), Action: one.action, Secrets: secrets}
					if err = h.server.storeSecrets(t.Context(), u, q, &rep); err != nil {
						t.Fatalf("%s: %v", rep.Route, err)
					}
				}
				a, err := h.server.serve(t.Context(), u, &rep, p.generation)
				if err != nil {
					t.Fatal(err)
				}
				idle(h.server)
				if a.status >= http.StatusMultipleChoices {
					t.Fatalf("%s %s: %d %s", rep.Route, rep.Body, a.status, a.refusal())
				}
				mu.Lock()
				ran = append(ran, rep.Route)
				mu.Unlock()
			}
		})
	}
}

// refusedPreview is the refusal of a call's preview, as admin@pve.
func refusedPreview(t *testing.T, h *harness, c routeCall) (assist.Replay, user, *previewRefusal) {
	t.Helper()
	u := previewUser(t, h, "admin@pve")
	u.ticket = &pve.Ticket{Username: "admin@pve", Ticket: "PVE:admin@pve:1", CSRF: "csrf", Issued: h.clock}
	rep, err := assist.ReplayOf(c.action, c.args)
	if err != nil {
		t.Fatal(err)
	}
	_, _, no := h.server.previewReplay(t.Context(), u, c.action, &rep)
	return rep, u, no
}

func TestManagementSettingsApplyOnlyAsPreviewed(t *testing.T) {
	t.Parallel()
	h, calls := changingSettings(t)
	rep, u, no := refusedPreview(t, h, calls[0])
	if no != nil || rep.Stamp == "" {
		t.Fatalf("stamp %q, refused %+v", rep.Stamp, no)
	}
	rep.Stamp = "stale"
	a, err := h.server.serve(t.Context(), u, &rep, 0)
	if err != nil || a.status != http.StatusPreconditionFailed {
		t.Fatalf("a stale stamp: %v %d %s", err, a.status, a.refusal())
	}
	requireStatePassphrase(t, h.server.Appliance)
	if _, _, no = refusedPreview(t, h, calls[0]); no != nil {
		t.Fatalf("with a required passphrase: %+v", no)
	}
}

func TestAPinWithOtherDigestsIsRefusedBeforeApproval(t *testing.T) {
	t.Parallel()
	h, _ := pinHarness(t)
	zeros := strings.Repeat("0", 64)
	body := fmt.Sprintf(`{"version":%q,"file":%q,"script":%q}`, pinnedK3s, zeros, zeros)
	if _, _, no := refusedPreview(t, h, call("set_release_pin", bodied(body))); no == nil {
		t.Fatal("previewed")
	}
}

func TestARequestSendsItsInputAndNoRawArguments(t *testing.T) {
	t.Parallel()
	a := newAsking(t, assist.Approval, "silence_alerts")
	q := a.silence(t)
	rec := a.admin.do("GET", "/api/assistants/requests/"+q.ID, "")
	expect(t, rec, http.StatusOK)
	var v struct {
		Args  json.RawMessage `json:"args"`
		Input []assist.Input  `json:"input"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &v); err != nil {
		t.Fatal(err)
	}
	if string(v.Args) != "null" || len(v.Input) != 1 || v.Input[0].Field != "until" {
		t.Fatalf("view = %s", rec.Body)
	}
}
