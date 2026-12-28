package provisioner

import (
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
)

var (
	roleBlock = regexp.MustCompile(`(?s)resource "proxmox_virtual_environment_role" "([a-z_]+)" \{(.*?)\n\}\n`)
	privName  = regexp.MustCompile(`"([A-Z][A-Za-z]+\.[A-Za-z.]+)"`)
)

// moduleRoles reads the privileges of each role resource in the management cluster's module, by the
// resource's name. A privilege behind a condition counts as listed.
func moduleRoles(t *testing.T) map[string][]string {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join("..", "..", "management-cluster", "proxmox.tf"))
	if err != nil {
		t.Fatal(err)
	}
	roles := map[string][]string{}
	for _, m := range roleBlock.FindAllStringSubmatch(string(raw), -1) {
		body := m[2]
		_, list, found := strings.Cut(body, "privileges")
		if !found {
			t.Fatalf("role %s lists no privileges", m[1])
		}
		for _, p := range privName.FindAllStringSubmatch(list, -1) {
			roles[m[1]] = append(roles[m[1]], p[1])
		}
		slices.Sort(roles[m[1]])
	}
	if len(roles) < 10 {
		t.Fatalf("read only %d roles from the module: the pattern no longer fits it", len(roles))
	}
	return roles
}

// The role named for a missing privilege is one of the module's that holds it.
func TestControllerGrantNamesTheModulesRoles(t *testing.T) {
	t.Parallel()
	roles := moduleRoles(t)
	places := testPlaces()
	places.ClusterGroup = "mgmt-clusters"
	places.Bridges = append(places.Bridges, "/sdn/zones/evpn1/web")
	for _, n := range ControllerNeeds(&places) {
		role := strings.ReplaceAll(controllerRole(&places, n), "-", "_")
		if !slices.Contains(roles[role], n.Privilege) {
			t.Errorf("%v: the role %s does not hold it", n, role)
		}
	}
	got := ControllerGrant(&places, []Need{{"/access/realm/pve", PrivRealmAllocateUser}})
	if want := "role mgmt-provisioner-realm on /access/realm/pve to mgmt-provisioner@pve"; got != want {
		t.Errorf("grant %q, want %q", got, want)
	}
	state := TokenState{Name: "Controller", Problem: TokenPrivileges, Missing: []Need{{"/access/realm/pve", PrivRealmAllocateUser}}, Grant: got}
	want := "Controller token lacks Realm.AllocateUser on /access/realm/pve. Grant " + got + " under Datacenter, Permissions. Or apply the management cluster again."
	if msg := state.Message(); msg != want {
		t.Errorf("message %q, want %q", msg, want)
	}
}

// grantedAt lists what the roles hold together on a path.
func grantedAt(roles map[string][]string, names ...string) []string {
	var out []string
	for _, n := range names {
		out = append(out, roles[n]...)
	}
	slices.Sort(out)
	return slices.Compact(out)
}

func privsAt(needs []Need, path string) []string {
	var out []string
	for _, n := range needs {
		if n.Path == path {
			out = append(out, n.Privilege)
		}
	}
	slices.Sort(out)
	return out
}

// What a token is tested for is what the module grants it. Cluster API's bootstrap storage and
// bridges are the only places not compared: the token's places do not name them.
func TestTheTestedPrivilegesAreTheModulesRoles(t *testing.T) {
	t.Parallel()
	roles := moduleRoles(t)
	places := testPlaces()
	vnet := testPlaces()
	vnet.Bridges = []string{"/sdn/zones/evpn1/web"}
	pool, templates, group := pathPool+places.WorkloadPool, pathPool+places.TemplatePool, "/access/groups/"+places.ClusterGroup
	local, node := pathStorage+"local", "/nodes/pve1"
	for name, tc := range map[string]struct {
		needs []Need
		// roles names, for each path, the module's roles the token holds there.
		roles map[string][]string
	}{
		"controller": {ControllerNeeds(&places), map[string][]string{
			pathRoot: {"audit"}, pathNodes: {"audit"}, pool: {"provisioner_pools"}, group: {"provisioner_users"},
			"/access/realm/pve": {"provisioner_realm"}, templates: {"templates_audit"}, pathStorage + "local-lvm": {"cluster_storage"},
			"/sdn/zones/localnetwork/vmbr0": {"cluster_api_network"},
		}},
		"controller with a VNet": {ControllerNeeds(&vnet), map[string][]string{
			pathRoot: {"audit"}, pathNodes: {"audit"}, pool: {"provisioner_pools"}, group: {"provisioner_users"},
			"/access/realm/pve": {"provisioner_realm"}, templates: {"templates_audit"}, pathStorage + "local-lvm": {"cluster_storage"},
			"/sdn/zones/evpn1/web": {"cluster_api_network", "provisioner_network"}, "/sdn/zones/evpn1": {"provisioner_network"},
		}},
		"Cluster API": {CapmoxNeeds(&places), map[string][]string{
			pathRoot: {"audit"}, pathNodes: {"audit"}, pathStorage + "local-lvm": {"allocate_space"},
			pool: {"cluster_api_vms"}, templates: {"cluster_api_templates"},
		}},
		"template builder": {TemplateBuilderNeeds(&places), map[string][]string{
			pathRoot: {"audit"}, pathNodes: {"audit"}, node: {"template_builder_network"}, templates: {"template_builder_vms"},
			local: {"template_builder_files"}, pathStorage + "local-lvm": {"cluster_storage"},
		}},
		"HA":      {HANeeds(), map[string][]string{pathRoot: {"ha"}}},
		"restore": {RestoreNeeds(&places), map[string][]string{pool: {"etcd_restore"}}},
		"cluster": {ClusterNeeds(places.WorkloadPool+"/team-a.web", &places, nil), map[string][]string{
			pathNodes: {"audit"}, pool + "/team-a.web": {"cluster_vms"}, pathStorage + "local-lvm": {"cluster_storage"},
		}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			for path, names := range tc.roles {
				if want, got := grantedAt(roles, names...), privsAt(tc.needs, path); !slices.Equal(got, want) {
					t.Errorf("on %s the code tests %v, the module's roles %v grant %v", path, got, names, want)
				}
			}
			for _, n := range tc.needs {
				if _, listed := tc.roles[n.Path]; !listed && !strings.HasPrefix(n.Path, pool) {
					t.Errorf("%v is tested but no role of the module is compared on %s", n, n.Path)
				}
			}
		})
	}
}
