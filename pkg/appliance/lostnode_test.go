package appliance

import (
	"bufio"
	"context"
	"encoding/json"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/kubehenge/kubehenge/pkg/provisioner"
	"github.com/kubehenge/kubehenge/pkg/pve"
)

// appliedVersions are the version_overrides of every apply the fake tofu ran, in order.
func appliedVersions(t *testing.T, a *Appliance) []map[string]string {
	t.Helper()
	f, err := os.Open(filepath.Join(a.Dir, "fake-tofu.log"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = f.Close() }()
	var applies []map[string]string
	sc := bufio.NewScanner(f)
	sc.Buffer(nil, 1<<20)
	for sc.Scan() {
		var rec struct {
			Args      []string          `json:"args"`
			Overrides map[string]string `json:"overrides"`
		}
		if err := json.Unmarshal(sc.Bytes(), &rec); err != nil {
			t.Fatal(err)
		}
		if rec.Args[0] == "apply" {
			applies = append(applies, rec.Overrides)
		}
	}
	return applies
}

func TestALostNodeIsMadeAgainBeforeAVersionChanges(t *testing.T) {
	t.Parallel()
	held := map[string]string{"talos": "v1.0.0", "kubernetes": "v1.1.0"}
	gone, healthy := []bool{true, true, false}, []bool{true, true, true}
	for name, c := range map[string]struct {
		health []bool
		listed []int
		// unnamed is the host of a VM listed without a name, or "".
		unnamed string
		fail    bool
		// applies are the version_overrides of each apply.
		applies []map[string]string
		want    string
	}{
		"one of three gone":    {gone, []int{0, 1}, "", false, []map[string]string{held, nil}, ""},
		"first apply fails":    {gone, []int{0, 1}, "", true, []map[string]string{held}, "kubehenge-cp-2 did not come back"},
		"two of five":          {[]bool{true, true, true, false, false}, []int{0, 1, 2}, "", false, []map[string]string{held, nil}, ""},
		"two of three":         {[]bool{true, false, false}, []int{0}, "", false, []map[string]string{nil}, ""},
		"a removed host's VM":  {gone, []int{0, 1}, "e", false, []map[string]string{held, nil}, ""},
		"an offline host's VM": {gone, []int{0, 1}, "d", false, []map[string]string{nil}, ""},
		"nothing gone":         {healthy, []int{0, 1, 2}, "", false, []map[string]string{nil}, ""},
		"a stopped VM":         {gone, []int{0, 1, 2}, "", false, []map[string]string{nil}, ""},
	} {
		a, _ := newAppliance(t)
		apply := func(s *Settings) *JobView {
			if err := a.Apply(s, nil, "correct horse battery staple", ticket(), func(context.Context, []byte) error { return nil }); err != nil {
				t.Fatal(err)
			}
			return waitFor(t, a)
		}
		apply(threeNodes("a", "b", "d"))
		if err := os.Remove(filepath.Join(a.Dir, "fake-tofu.log")); err != nil {
			t.Fatal(err)
		}
		writeNodeState(t, a, "v1.0.0", "v1.0.0", "v1.0.0")
		reads := &fakeReads{members: []string{"a", "b", "d"}}
		for _, i := range c.listed {
			reads.vms = append(reads.vms, pve.Member{VMID: 100 + i, Node: reads.members[i], Name: MemberName(i)})
		}
		if c.unnamed != "" {
			reads.vms = append(reads.vms, pve.Member{VMID: 109, Node: c.unnamed})
		}
		a.Reads = reads
		a.ManagementEtcd = func(context.Context) (provisioner.EtcdSet, bool, error) { return etcdOf(c.health...), true, nil }
		next := threeNodes("a", "b", "d")
		if c.fail {
			next.ExtraClusterNamespaces = []string{"fail"}
		}
		j := apply(next)
		got := appliedVersions(t, a)
		if !slices.EqualFunc(got, c.applies, maps.Equal) || !strings.Contains(j.Error, c.want) || (j.State == "succeeded") != (c.want == "") {
			t.Errorf("%s: job %s %q, applies %v", name, j.State, j.Error, got)
		}
		if remaking := a.Remaking(); (len(remaking) > 0) != c.fail {
			t.Errorf("%s: still making %v again", name, remaking)
		}
	}
}

// writeNodeState writes the state of three nodes on the Talos versions given.
func writeNodeState(t *testing.T, a *Appliance, talos ...string) {
	t.Helper()
	resource := func(kind string, attributes map[string]any) map[string]any {
		return map[string]any{"mode": "managed", "type": kind, "name": "this", "instances": []any{map[string]any{"attributes": attributes}}}
	}
	resources := make([]any, 0, len(talos)+1)
	resources = append(resources, resource("talos_cluster", map[string]any{"kubernetes_version": "v1.1.0"}))
	for _, version := range talos {
		resources = append(resources, resource("talos_machine", map[string]any{"image": "factory.talos.dev/nocloud-installer/abc:" + version}))
	}
	state, err := json.Marshal(map[string]any{"version": 4, "resources": resources})
	if err != nil {
		t.Fatal(err)
	}
	if err = os.WriteFile(filepath.Join(a.Dir, "pulled-state.json"), state, 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestNodesOnDifferentTalosVersionsHoldNone(t *testing.T) {
	t.Parallel()
	a, _ := newAppliance(t)
	writeNodeState(t, a, "v1.0.1", "v1.0.0")
	state, err := os.ReadFile(filepath.Join(a.Dir, "pulled-state.json"))
	if err != nil {
		t.Fatal(err)
	}
	held, err := heldVersions(state)
	if want := map[string]string{"kubernetes": "v1.1.0"}; err != nil || !maps.Equal(held, want) {
		t.Fatalf("held %v, %v, want %v", held, err, want)
	}
}

func TestAListingThatLacksAHealthyNodesVMNamesNoneGone(t *testing.T) {
	t.Parallel()
	for name, vms := range map[string][]pve.Member{
		"empty":    nil,
		"partial":  {{Name: "kubehenge-cp-0"}},
		"another":  {{Name: "web"}},
		"nameless": {{Name: "kubehenge-cp-0"}, {Name: "kubehenge-cp-1"}, {VMID: 102}},
	} {
		if gone := goneNodes(etcdOf(true, true, false), vms); gone != nil {
			t.Errorf("%s: %v", name, gone)
		}
	}
}

func TestTheNodesToMakeAgainAreForgottenOnceAllAreHealthyOrTheClusterIsRemoved(t *testing.T) {
	t.Parallel()
	for name, forget := range map[string]func(*Appliance) error{
		"all healthy": func(a *Appliance) error {
			a.ManagementEtcd = func(context.Context) (provisioner.EtcdSet, bool, error) { return etcdOf(true, true, true), true, nil }
			_, err := a.lostNodes(t.Context(), &foundNodes{})
			return err
		},
		"removed": (*Appliance).forgetRemoved,
	} {
		a, _ := newAppliance(t)
		if err := os.MkdirAll(a.workdir(), privateDir); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(a.remakingPath(), []byte("kubehenge-cp-2"), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := forget(a); err != nil || a.Remaking() != nil {
			t.Errorf("%s: %v, still making %v again", name, err, a.Remaking())
		}
	}
}
