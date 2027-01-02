package provisioner

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"encoding/base64"
	"strings"
	"testing"

	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/kubehenge/kubehenge/pkg/plugin"
)

func (w *pluginWorld) outside() PluginStore {
	return PluginStore{Kube: w.kube, Namespace: w.p.R.ClassNamespace}
}

func (w *pluginWorld) releases(name string) int {
	w.t.Helper()
	have, err := outsideReleases(context.Background(), w.kube, w.cluster(name), "acme.web")
	if err != nil {
		w.t.Fatal(err)
	}
	return len(have)
}

// reconcileEast is the part of the cluster reconcile that installs and removes plugins.
func (w *pluginWorld) reconcileEast() int {
	w.t.Helper()
	w.apply(w.cluster("east"))
	return w.releases("east")
}

func TestAPluginFromAnAddedIndex(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	w := newPluginWorld(t, "east")
	w.p.R.Plugins = w.p
	public, key, err := ed25519.GenerateKey(nil)
	if err != nil {
		t.Fatal(err)
	}
	encoded := base64.StdEncoding.EncodeToString(public)
	file := outsideFile("acme.web", "web")
	w.server.set("/web", file)
	index := []byte("apiVersion: kubehenge.dev/v1beta1\nkind: PluginIndexFile\nserial: 1\nexpires: 2090-01-01T00:00:00Z\nplugins:\n" +
		"  - name: acme.web\n    publisher: acme\n    publicKey: " + encoded + "\n    versions:\n" +
		"      - {version: 1.0.0, url: \"" + w.address + "/web\", sha256: " + sha256Of(file) + "}\n")
	w.server.set("/acme.yaml", index)
	w.server.set("/acme.yaml.sig", []byte(plugin.Sign(index, key)))

	if err = w.outside().AddIndex(ctx, "acme", w.address+"/acme.yaml", encoded); err != nil {
		t.Fatal(err)
	}
	w.pass()
	if offers, unread := w.outside().Offers(ctx, "acme"); unread != nil || len(offers) != 1 {
		t.Fatalf("offers: %v, %v", offers, unread)
	}
	if err = w.outside().InstallListed(ctx, "acme", "acme.web", Reviewed{Version: "1.0.0", SHA256: sha256Of(index)}); err == nil {
		t.Error("another file than the reviewed one installs")
	}
	if err = w.outside().InstallListed(ctx, "acme", "acme.web", Reviewed{Version: "1.0.0", SHA256: sha256Of(file)}); err != nil {
		t.Fatal(err)
	}
	w.pass()
	if err = w.outside().SetOnCluster(ctx, client.ObjectKey{Namespace: "team-a", Name: "east"}, "acme.web", &PluginChoice{}); err != nil {
		t.Fatal(err)
	}
	if got := w.reconcileEast(); got != 1 {
		t.Fatalf("releases: %d", got)
	}

	if err = w.outside().Remove(ctx, "acme.web"); err == nil || !strings.Contains(err.Error(), "team-a/east") {
		t.Errorf("a plugin in use: %v", err)
	}
	if err = w.outside().RemoveIndex(ctx, "acme"); err != nil {
		t.Fatal(err)
	}
	w.server.set("/acme.yaml", nil)
	w.tomorrow()
	if got := w.reconcileEast(); got != 1 {
		t.Fatalf("without its index the release went: %d", got)
	}
	if err = w.outside().SetOnCluster(ctx, client.ObjectKey{Namespace: "team-a", Name: "east"}, "acme.web", nil); err != nil {
		t.Fatal(err)
	}
	if got := w.reconcileEast(); got != 0 {
		t.Fatalf("releases after removal: %d", got)
	}
	if err = w.outside().Remove(ctx, "acme.web"); err != nil {
		t.Fatal(err)
	}
	w.pass()
	if _, err = ReadPlugin(ctx, w.kube, w.p.R.ClassNamespace, "acme.web"); err == nil {
		t.Error("the removed plugin stays")
	}
}

func TestOnlyAPatchOfAnOutsidePluginInstallsByItself(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	w := newPluginWorld(t, "east")
	public, key, err := ed25519.GenerateKey(nil)
	if err != nil {
		t.Fatal(err)
	}
	encoded := base64.StdEncoding.EncodeToString(public)
	publish := func(version, serial string) {
		file := bytes.Replace(outsideFile("acme.web", "web"), []byte("\nversion: 1.0.0\n"), []byte("\nversion: "+version+"\n"), 1)
		w.server.set("/web-"+version, file)
		index := []byte("apiVersion: kubehenge.dev/v1beta1\nkind: PluginIndexFile\nserial: " + serial + "\nexpires: 2090-01-01T00:00:00Z\nplugins:\n" +
			"  - name: acme.web\n    publisher: acme\n    publicKey: " + encoded + "\n    versions:\n" +
			"      - {version: " + version + ", url: \"" + w.address + "/web-" + version + "\", sha256: " + sha256Of(file) + "}\n")
		w.server.set("/acme.yaml", index)
		w.server.set("/acme.yaml.sig", []byte(plugin.Sign(index, key)))
	}
	publish("1.0.0", "1")
	if err = w.outside().AddIndex(ctx, "acme", w.address+"/acme.yaml", encoded); err != nil {
		t.Fatal(err)
	}
	w.pass()
	file := outsideFile("acme.web", "web")
	if err = w.outside().InstallListed(ctx, "acme", "acme.web", Reviewed{Version: "1.0.0", SHA256: sha256Of(file)}); err != nil {
		t.Fatal(err)
	}
	w.pass()
	publish("1.1.0", "2")
	w.tomorrow()
	p, err := ReadPlugin(ctx, w.kube, w.p.R.ClassNamespace, "acme.web")
	if err != nil {
		t.Fatal(err)
	}
	if p.Status.Version != "1.0.0" || p.Status.Available != "1.1.0" {
		t.Errorf("a minor version waits: %+v", p.Status)
	}
	w.p.reach = func(_ context.Context, f *plugin.File) (plugin.Reach, error) {
		if f.Version == "1.0.2" {
			return plugin.Reach{Roles: []string{"admin"}}, nil
		}
		return plugin.Reach{}, nil
	}
	read := func() *Plugin {
		got, unread := ReadPlugin(ctx, w.kube, w.p.R.ClassNamespace, "acme.web")
		if unread != nil {
			t.Fatal(unread)
		}
		return got
	}
	publish("1.0.1", "3")
	w.tomorrow()
	if p = read(); p.Status.Version != "1.0.1" {
		t.Errorf("a patch that adds nothing installs: %+v", p.Status)
	}
	publish("1.0.2", "4")
	w.tomorrow()
	p = read()
	if p.Status.Available != "1.0.2" || p.Status.ChangeNote() != "1.0.2 asks for the cluster role admin" {
		t.Errorf("a patch that asks for a role waits: %q %+v", p.Status.ChangeNote(), p.Status)
	}
	if _, err = ChangePlugin(ctx, w.kube, w.p.R.ClassNamespace, "acme.web", UpdatePlugin); err != nil {
		t.Fatal(err)
	}
	w.pass()
	if p = read(); p.Status.Version != "1.0.2" || p.Status.ChangeNote() != "1.0.2 added the cluster role admin" {
		t.Errorf("a click releases it: %q %+v", p.Status.ChangeNote(), p.Status)
	}
}

func TestATriedFileRunsOnItsClusterAloneAndGoesWithItsAddon(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	w := newPluginWorld(t, "east", "west")
	w.p.R.Plugins = w.p
	east := client.ObjectKey{Namespace: "team-a", Name: "east"}
	if _, err := w.outside().Try(ctx, "0.9.0", east, outsideFile("acme.web", "web"), map[string]any{"replicas": 2}); err != nil {
		t.Fatal(err)
	}
	if got := w.reconcileEast(); got != 1 {
		t.Fatalf("releases: %d", got)
	}
	if _, faults := w.p.resolve(ctx, w.cluster("west"), "acme.web", PluginChoice{}, map[string]string{}); len(faults) == 0 {
		t.Error("another cluster takes the tried file")
	}
	if err := w.outside().SetOnCluster(ctx, east, "acme.web", nil); err != nil {
		t.Fatal(err)
	}
	if got := w.reconcileEast(); got != 0 {
		t.Fatalf("releases after removal: %d", got)
	}
	if files, err := w.p.storedFiles(ctx, "acme.web"); err != nil || len(files) != 0 {
		t.Errorf("the tried file stays: %d, %v", len(files), err)
	}
}
