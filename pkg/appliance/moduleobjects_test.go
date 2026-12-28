package appliance

import (
	"io/fs"
	"os"
	"regexp"
	"slices"
	"strings"
	"testing"
)

// Every user, group and role the module declares is in its proxmox_objects output and in the
// preflight's names, so that a hand clean and the name check cover it.
func TestModuleObjectsAreListed(t *testing.T) {
	t.Parallel()
	module := os.DirFS("../../management-cluster")
	files, err := fs.Glob(module, "*.tf")
	if err != nil || len(files) == 0 {
		t.Fatalf("no module files: %v", err)
	}
	declared := regexp.MustCompile(`(?m)^resource "proxmox_virtual_environment_(user|group|role)" "(\w+)"`)
	var outputs strings.Builder
	resources := make([][]string, 0, 64)
	for _, f := range files {
		src, err := fs.ReadFile(module, f)
		if err != nil {
			t.Fatal(err)
		}
		if f == "outputs.tf" {
			outputs.Write(src)
		}
		resources = append(resources, declared.FindAllStringSubmatch(string(src), -1)...)
	}
	if len(resources) == 0 {
		t.Fatal("no user, group or role found in the module")
	}
	assertOnlyListed(t, module, files)
	all := &Settings{ProxmoxHA: true, EtcdRestore: new(true), WorkloadBridges: []string{"evpn1/web"}}
	names := all.moduleNames()
	listed := map[string][]string{"user": names.users, "group": names.groups, "role": names.roles}
	for _, r := range resources {
		kind, name := r[1], r[2]
		if !strings.Contains(outputs.String(), "proxmox_virtual_environment_"+kind+"."+name+"[") &&
			!strings.Contains(outputs.String(), "proxmox_virtual_environment_"+kind+"."+name+".") {
			t.Errorf("%s %s is missing from the proxmox_objects output", kind, name)
		}
		id := moduleName + "-" + strings.ReplaceAll(name, "_", "-")
		if kind == "user" {
			id += "@pve"
		}
		if !slices.Contains(listed[kind], id) {
			t.Errorf("%s %s is missing from moduleNames", kind, id)
		}
	}
}

// The module's pools and VMs are checked by name, and by ManagementRuns, so a new one fails here
// until the preflight knows it.
func assertOnlyListed(t *testing.T, module fs.FS, files []string) {
	t.Helper()
	pool := regexp.MustCompile(`(?m)^resource "proxmox_virtual_environment_pool" "\w+"`)
	vm := regexp.MustCompile(`(?m)^resource "proxmox_virtual_environment_vm" "(\w+)"`)
	pools := 0
	for _, f := range files {
		src, err := fs.ReadFile(module, f)
		if err != nil {
			t.Fatal(err)
		}
		pools += len(pool.FindAllString(string(src), -1))
		for _, m := range vm.FindAllStringSubmatch(string(src), -1) {
			if m[1] != "node" && m[1] != "backups" {
				t.Errorf("VM %s is not covered by the preflight's ManagementRuns", m[1])
			}
		}
	}
	if pools != len(modulePools) {
		t.Errorf("the module makes %d pools, modulePools lists %d", pools, len(modulePools))
	}
}
