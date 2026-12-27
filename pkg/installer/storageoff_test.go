package installer

import (
	"context"
	"strings"
	"testing"
)

// Proxmox VE leaves a disabled storage, "local" here, out of "pvesm status --enabled 1", as it does
// one without the content asked for.
func storagesWithoutLocal(t *testing.T, content string, rows ...string) *harness {
	t.Helper()
	h := newHarness(t, opts{})
	h.exec.on("pvesm status --content "+content+" --enabled 1", "Name Type Status Total Used Available %\n"+strings.Join(rows, ""))
	return h
}

func TestTheOnlyStorageBesideLocalIsPickedAndATieAsked(t *testing.T) {
	t.Parallel()
	const share, nas = "share nfs active 500000000 1000 400000000 1%\n", "nas cifs active 500000000 1000 300000000 1%\n"
	cfg := Config{IP: "192.0.2.40/24", Gateway: "192.0.2.1", PVEEntry: "no"}

	s := prepared(t, storagesWithoutLocal(t, "vztmpl", share), cfg)
	if err := s.FillStorages(AskTies); err != nil || s.Cfg.TemplateStorage != "share" || s.Questions().TemplateStorage {
		t.Errorf("only one: %q, %v", s.Cfg.TemplateStorage, err)
	}
	s = prepared(t, storagesWithoutLocal(t, "vztmpl", share, nas), cfg)
	if err := s.FillStorages(AskTies); err != nil || s.Cfg.TemplateStorage != "" || !s.Questions().TemplateStorage {
		t.Errorf("tie: %q, %v", s.Cfg.TemplateStorage, err)
	}
}

func TestNoStorageSaysWhatToSwitchOnBeforeAnythingIsCreated(t *testing.T) {
	t.Parallel()
	for content, want := range map[string]string{"vztmpl": "with Container template under Content", "rootdir": "with Container under Content"} {
		h := storagesWithoutLocal(t, content)
		s := h.session(Config{})
		if err := s.Prepare(context.Background()); err != nil {
			t.Fatal(err)
		}
		err := s.FillStorages(AskTies)
		if err == nil || !strings.Contains(err.Error(), "Datacenter, Storage, Edit") || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: %v", content, err)
		}
		if h.exec.last("pct create") != "" {
			t.Errorf("%s: a container was created", content)
		}
	}
}
