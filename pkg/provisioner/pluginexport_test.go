package provisioner

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"encoding/base64"
	"testing"

	"github.com/kubehenge/kubehenge/pkg/plugin"
)

// signedInstall is an outside plugin installed from a signed file, exported.
func signedInstall(t *testing.T) *plugin.Export {
	t.Helper()
	ctx := context.Background()
	public, key, err := ed25519.GenerateKey(nil)
	if err != nil {
		t.Fatal(err)
	}
	w := newPluginWorld(t)
	file := outsideFile("acme.web", "web")
	if _, err = w.outside().InstallFile(ctx, file, plugin.Sign(file, key), base64.StdEncoding.EncodeToString(public)); err != nil {
		t.Fatal(err)
	}
	e, err := w.outside().Export(ctx, "acme.web", "")
	if err != nil {
		t.Fatal(err)
	}
	return e
}

func roundTrip(t *testing.T, e *plugin.Export) *plugin.Export {
	t.Helper()
	raw, err := e.Marshal()
	if err != nil {
		t.Fatal(err)
	}
	read, ok, err := plugin.ParseExport(raw)
	if err != nil || !ok {
		t.Fatalf("parse: %t, %v", ok, err)
	}
	return read
}

func TestAnExportedPluginInstallsOnAnotherManagementCluster(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	e := roundTrip(t, signedInstall(t))
	w := newPluginWorld(t)
	found, err := w.outside().ReviewExport(ctx, e, plugin.Via{})
	if err != nil || found.NewKey != e.PublicKey || len(found.Unread) == 0 {
		t.Fatalf("review: %+v, %v", found, err)
	}
	if _, err = w.outside().InstallExport(ctx, e); err != nil {
		t.Fatal(err)
	}
	w.pass()
	held, err := w.outside().Export(ctx, "acme.web", "")
	if err != nil || !bytes.Equal(held.File, e.File) || held.Signature != e.Signature {
		t.Fatalf("held: %+v, %v", held, err)
	}
}

func TestTheManifestsOfAnExportNameThePluginAndItsFile(t *testing.T) {
	t.Parallel()
	e := signedInstall(t)
	w := newPluginWorld(t)
	manifests, err := w.outside().Manifests(context.Background(), e)
	if err != nil || !bytes.Contains(manifests, []byte("kind: Plugin\n")) || !bytes.Contains(manifests, []byte("kind: ConfigMap\n")) {
		t.Fatalf("manifests: %s, %v", manifests, err)
	}
}

func TestAChangedByteInAnExportIsRefused(t *testing.T) {
	t.Parallel()
	e := signedInstall(t)
	e.File = bytes.Replace(e.File, []byte("1.0.0"), []byte("1.0.1"), 1)
	if _, err := newPluginWorld(t).outside().InstallExport(context.Background(), e); err == nil {
		t.Error("a changed file installs")
	}
}

func TestAnOfficialExportIsTakenByTheOfficialKeyAlone(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	from := newPluginWorld(t)
	from.publish("1.1.0")
	from.tomorrow()
	source := from.outside()
	source.OfficialKey = from.p.Source.Key
	e, err := source.Export(ctx, testHeadlamp, "1.1.0")
	if err != nil {
		t.Fatal(err)
	}
	e = roundTrip(t, e)
	w := newPluginWorld(t)
	other := w.outside()
	other.OfficialKey = w.p.Source.Key
	if _, err = other.InstallExport(ctx, e); err == nil {
		t.Error("another key passes as the official one")
	}
	other.OfficialKey = from.p.Source.Key
	found, err := other.ReviewExport(ctx, e, plugin.Via{})
	if err != nil || found.NewKey != "" {
		t.Fatalf("review: %+v, %v", found, err)
	}
	if _, err = other.InstallExport(ctx, e); err != nil {
		t.Fatal(err)
	}
	held, err := other.HeldFile(ctx, testHeadlamp, "1.1.0")
	if err != nil || held.Version != "1.1.0" {
		t.Fatalf("held: %v", err)
	}
	obj, err := ReadPlugin(ctx, w.kube, w.p.R.ClassNamespace, testHeadlamp)
	if err != nil || obj.Spec.Index != "" || obj.Spec.PublicKey != "" {
		t.Fatalf("an official version went in as an outside one: %+v, %v", obj, err)
	}
}
