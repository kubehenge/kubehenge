package appliance

import (
	"context"
	"os"
	"path/filepath"
	"testing"
)

func TestTheExportCarriesEachLocationsState(t *testing.T) {
	t.Parallel()
	a, store, now := backedUp(t)
	ctx := context.Background()
	configure(t, a, *now)
	if _, err := a.TakeEtcdSnapshot(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := a.ExportState(ctx, passphrase, exportPassphrase); err != nil {
		t.Fatal(err)
	}
	r := &LocationRecord{ID: "berlin"}
	r.Spec.URL = "https://berlin.example:8006"
	if err := a.SaveLocation(r); err != nil {
		t.Fatal(err)
	}
	state := filepath.Join(a.locationDir(r.ID), locationStateFile)
	if err := os.WriteFile(state, []byte("sealed state"), 0o600); err != nil {
		t.Fatal(err)
	}
	if due, _ := a.exportDue(a.EtcdBackups()); !due {
		t.Error("no export is due after a location was added")
	}
	bundle, err := a.ExportState(ctx, passphrase, exportPassphrase)
	if err != nil {
		t.Fatal(err)
	}
	fresh, _ := freshAppliance(t, store)
	if _, err = fresh.ImportState(ctx, bundle, exportPassphrase); err != nil {
		t.Fatal(err)
	}
	got, err := fresh.Locations()
	if err != nil || len(got) != 1 || got[0].Spec.URL != r.Spec.URL {
		t.Fatalf("locations after the import = %+v, %v", got, err)
	}
	raw, err := os.ReadFile(filepath.Join(fresh.locationDir(r.ID), locationStateFile))
	if err != nil || string(raw) != "sealed state" {
		t.Errorf("state after the import = %q, %v", raw, err)
	}
}
