package appliance

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"github.com/kubehenge/kubehenge/pkg/provisioner"
	"github.com/kubehenge/kubehenge/pkg/pve"
)

const (
	locationSettingsFile = "settings.json"
	locationStateFile    = "terraform.tfstate"
)

// LocationRecord is what the appliance keeps of a further Proxmox VE whose accounts it made.
type LocationRecord struct {
	ID              string                   `json:"id"`
	Spec            provisioner.LocationSpec `json:"spec"`
	Defaults        LocationDefaults         `json:"defaults"`
	TemplateBuilder LocationBuilder          `json:"templateBuilder"`
	ClusterSysAudit bool                     `json:"clusterSysAudit"`
	NodeBootLogs    bool                     `json:"nodeBootLogs"`
	// Applied is the digest of the account module the last finished run used, empty while none has finished.
	Applied string `json:"applied,omitempty"`
	made    bool
}

type LocationDefaults struct {
	Bridge     string     `json:"bridge,omitempty"`
	Gateway    string     `json:"gateway,omitempty"`
	DNSServers []string   `json:"dnsServers,omitempty"`
	VMIDRange  *VMIDRange `json:"vmidRange,omitempty"`
}

type LocationBuilder struct {
	Enabled bool   `json:"enabled"`
	Node    string `json:"node"`
	Storage string `json:"storage"`
	Import  string `json:"import"`
	ISO     string `json:"iso"`
}

// LocationTokens are the API tokens made on a further Proxmox VE, each as user@realm!name=secret.
type LocationTokens struct {
	ClusterAPI, Provisioner, HA, Restore, Builder string
}

func (a *Appliance) locationsDir() string { return filepath.Join(a.workdir(), "locations") }

func (a *Appliance) locationDir(id string) string {
	return filepath.Join(a.locationsDir(), filepath.Base(id))
}

// Location reads the record of one further Proxmox VE, fs.ErrNotExist where there is none.
func (a *Appliance) Location(id string) (*LocationRecord, error) {
	return readJSONFile[LocationRecord](filepath.Join(a.locationDir(id), locationSettingsFile))
}

// Locations lists the records, by ID.
func (a *Appliance) Locations() ([]LocationRecord, error) {
	entries, err := os.ReadDir(a.locationsDir())
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("listing the locations: %w", err)
	}
	var out []LocationRecord
	for _, e := range entries {
		r, err := a.Location(e.Name())
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err != nil {
			return nil, fmt.Errorf("location %s: %w", e.Name(), err)
		}
		out = append(out, *r)
	}
	return out, nil
}

// SaveLocation records a further Proxmox VE before anything is made there, so a run that stops can be finished or removed.
func (a *Appliance) SaveLocation(r *LocationRecord) error {
	if err := os.MkdirAll(a.locationDir(r.ID), privateDir); err != nil {
		return fmt.Errorf("preparing the location's folder: %w", err)
	}
	return writeJSONFile(filepath.Join(a.locationDir(r.ID), locationSettingsFile), r)
}

// ForgetLocation drops the record and the state of a Proxmox VE.
func (a *Appliance) ForgetLocation(id string) error {
	if err := os.RemoveAll(a.locationDir(id)); err != nil {
		return fmt.Errorf("clearing the location's state: %w", err)
	}
	return nil
}

// NewLocationRecord takes from the first Proxmox VE's settings what a further one has the same.
func (a *Appliance) NewLocationRecord(id string) (*LocationRecord, error) {
	s := a.SavedSettings()
	if s == nil {
		return nil, errors.New("there is no management cluster yet")
	}
	r := &LocationRecord{ID: id, ClusterSysAudit: s.GivesClusterSysAudit(), NodeBootLogs: s.ReadsNodeBootLogs()}
	r.Spec.WorkloadPool, r.Spec.TemplatePool = modulePools[1], modulePools[2]
	r.Spec.HA, r.Spec.EtcdRestore = s.ProxmoxHA, s.RestoresEtcd()
	r.TemplateBuilder.Enabled = s.RefreshesTemplates()
	return r, nil
}

// Objects names every user, role, group and pool a run makes on the location's Proxmox VE.
func (r *LocationRecord) Objects() []string {
	s := &Settings{ProxmoxHA: r.Spec.HA, EtcdRestore: &r.Spec.EtcdRestore, ClusterSysAudit: &r.ClusterSysAudit, WorkloadBridges: r.Spec.Bridges}
	if !r.TemplateBuilder.Enabled {
		s.TemplateRefresh = &TemplateRefresh{}
	}
	made := s.moduleNames()
	out := []string{"pool " + r.Spec.WorkloadPool, "pool " + r.Spec.TemplatePool}
	for _, kind := range []struct {
		what  string
		names []string
	}{{"user", made.users}, {"group", made.groups}, {"role", made.roles}} {
		for _, name := range kind.names {
			if !strings.HasPrefix(name, moduleName+"-management-") {
				out = append(out, kind.what+" "+name)
			}
		}
	}
	return out
}

func (a *Appliance) accountModule() string {
	return filepath.Join(a.Module, "modules", "proxmox-account")
}

// AccountsBehind reports whether this release makes other accounts than the location's last finished run did.
func (a *Appliance) AccountsBehind(r *LocationRecord) bool {
	return r.Applied != a.accountModuleDigest()
}

func (a *Appliance) accountModuleDigest() string {
	files, err := filepath.Glob(filepath.Join(a.accountModule(), "*.tf"))
	if err != nil {
		return ""
	}
	h := sha256.New()
	for _, f := range files {
		raw, err := os.ReadFile(filepath.Clean(f))
		if err != nil {
			return ""
		}
		_, _ = h.Write(raw)
	}
	return hex.EncodeToString(h.Sum(nil))
}

const locationConfig = `# Written by Kubehenge's appliance. Changes are overwritten.
terraform {
  required_providers {
    proxmox = {
      source = "bpg/proxmox"
    }
  }
}

variable "settings" {
  type = any
}

provider "proxmox" {
  endpoint = var.settings.endpoint
  insecure = var.settings.insecure
}

module "account" {
  source = %q

  cluster_name        = var.settings.clusterName
  workload_pool       = var.settings.workloadPool
  template_pool       = var.settings.templatePool
  workload_datastores = var.settings.storages
  workload_bridges    = var.settings.bridges
  bootstrap_datastore = var.settings.bootstrapStorage
  proxmox_ha          = var.settings.ha
  etcd_restore        = var.settings.etcdRestore
  cluster_sys_audit   = var.settings.clusterSysAudit
  node_boot_logs      = var.settings.nodeBootLogs
  template_builder    = var.settings.templateBuilder
}

output "cluster_api" {
  value     = module.account.cluster_api_token
  sensitive = true
}

output "provisioner" {
  value     = module.account.provisioner_token
  sensitive = true
}

output "ha" {
  value     = module.account.ha_token
  sensitive = true
}

output "restore" {
  value     = module.account.restore_token
  sensitive = true
}

output "builder" {
  value     = module.account.builder_token
  sensitive = true
}
`

func (a *Appliance) writeLocationConfig(r *LocationRecord) error {
	dir := a.locationDir(r.ID)
	// OpenTofu reads a relative module path in place and copies an absolute one.
	module, err := filepath.Rel(dir, a.accountModule())
	if err != nil {
		return fmt.Errorf("the account module: %w", err)
	}
	if err = WriteFileAtomic(filepath.Join(dir, "main.tf"), fmt.Appendf(nil, locationConfig, filepath.ToSlash(module))); err != nil {
		return err
	}
	err = writeJSONFile(filepath.Join(dir, "terraform.tfvars.json"), map[string]any{"settings": map[string]any{
		"endpoint": r.Spec.URL, fieldInsecure: r.Spec.Insecure, "clusterName": moduleName,
		"workloadPool": r.Spec.WorkloadPool, "templatePool": r.Spec.TemplatePool,
		"storages": r.Spec.Storages, "bridges": r.Spec.Bridges, "bootstrapStorage": r.Spec.BootstrapStorage,
		"ha": r.Spec.HA, fieldEtcdRestore: r.Spec.EtcdRestore, "clusterSysAudit": r.ClusterSysAudit,
		"nodeBootLogs": r.NodeBootLogs, "templateBuilder": r.TemplateBuilder,
	}})
	if err != nil {
		return err
	}
	lock, err := os.ReadFile(filepath.Join(a.Module, ".terraform.lock.hcl"))
	if err != nil {
		return fmt.Errorf("the module's provider lock: %w", err)
	}
	// A read-only init refuses a lock naming providers the configuration does not use.
	proxmox := proxmoxLock.Find(lock)
	if proxmox == nil {
		return errors.New("the module's provider lock names no Proxmox VE provider")
	}
	return WriteFileAtomic(filepath.Join(dir, ".terraform.lock.hcl"), append(proxmox, '\n'))
}

var proxmoxLock = regexp.MustCompile(`(?ms)^provider "registry\.opentofu\.org/bpg/proxmox" \{.*?\n\}`)

// The bpg provider takes no CA of its own, so the location's goes through Go's SSL_CERT_FILE.
func (a *Appliance) locationEnv(passphrase string, r *LocationRecord, ticket *pve.Ticket) ([]string, error) {
	env, err := a.env(passphrase, ticketOrTokenAuth(ticket))
	if err != nil {
		return nil, err
	}
	if saved := a.SavedSettings(); saved != nil && saved.Proxy.Enabled() {
		env = append(env, saved.Proxy.Env(saved.NoProxyList(append(a.Endpoints(), r.Spec.URL)...))...)
	}
	if r.Spec.CACertificate == "" {
		return env, nil
	}
	trust := r.Spec.CACertificate
	if saved := a.SavedSettings(); saved != nil && saved.OutboundCA() != "" {
		trust = strings.TrimRight(trust, "\n") + "\n" + saved.OutboundCA()
	}
	path := filepath.Join(a.locationDir(r.ID), "ca.pem")
	if err := WriteFileAtomic(path, []byte(trust)); err != nil {
		return nil, err
	}
	return append(env, "SSL_CERT_FILE="+path), nil
}

func (a *Appliance) prepareLocation(ctx context.Context, j *Job, passphrase string, r *LocationRecord, ticket *pve.Ticket) ([]string, error) {
	passphrase, err := a.statePassphrase(ctx, passphrase)
	if err != nil {
		return nil, err
	}
	if err = a.writeLocationConfig(r); err != nil {
		return nil, err
	}
	env, err := a.locationEnv(passphrase, r, ticket)
	if err != nil {
		return nil, err
	}
	j.Add("Preparing OpenTofu")
	return env, a.tofuIn(ctx, a.locationDir(r.ID), j, env, plainLine, "init", "-input=false", "-lockfile=readonly", "-no-color") //nolint:misspell // OpenTofu's flag
}

// ApplyLocation makes or brings up to date the accounts on a location's Proxmox VE and returns their tokens.
func (a *Appliance) ApplyLocation(ctx context.Context, j *Job, passphrase string, r *LocationRecord, ticket *pve.Ticket) (*LocationTokens, error) {
	env, err := a.prepareLocation(ctx, j, passphrase, r, ticket)
	if err != nil {
		return nil, err
	}
	j.Add("Making the accounts")
	dir := a.locationDir(r.ID)
	if err = a.tofuIn(ctx, dir, j, env, jsonMessage, tofuApply, "-input=false", "-auto-approve", "-json"); err != nil {
		return nil, err
	}
	raw, err := a.readIn(ctx, dir, env, "output", "-json")
	if err != nil {
		return nil, err
	}
	return locationTokens(raw)
}

func locationTokens(raw []byte) (*LocationTokens, error) {
	var out map[string]struct {
		Value string `json:"value"`
	}
	if err := json.Unmarshal(raw, &out); err != nil {
		return nil, fmt.Errorf("reading the tokens: %w", err)
	}
	return &LocationTokens{
		ClusterAPI: out["cluster_api"].Value, Provisioner: out["provisioner"].Value, HA: out["ha"].Value,
		Restore: out["restore"].Value, Builder: out["builder"].Value,
	}, nil
}

// LocationApplied records a finished run.
func (a *Appliance) LocationApplied(r *LocationRecord) error {
	r.Applied = a.accountModuleDigest()
	return a.SaveLocation(r)
}

// DestroyLocation removes the accounts and pools. With keep the template pool stays, as Proxmox VE deletes no pool with VMs in it.
func (a *Appliance) DestroyLocation(ctx context.Context, j *Job, passphrase string, r *LocationRecord, ticket *pve.Ticket, keep []string) error {
	dir := a.locationDir(r.ID)
	if _, err := os.Stat(filepath.Join(dir, locationStateFile)); errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	env, err := a.prepareLocation(ctx, j, passphrase, r, ticket)
	if err != nil {
		return err
	}
	if len(keep) > 0 {
		if err = a.tofuIn(ctx, dir, j, env, plainLine, slices.Concat([]string{tofuState, "rm"}, keep)...); err != nil {
			return err
		}
	}
	j.Add("Removing the accounts")
	return a.tofuIn(ctx, dir, j, env, jsonMessage, "destroy", "-input=false", "-auto-approve", "-json")
}

type exportLocation struct {
	ID       string          `json:"id"`
	Settings json.RawMessage `json:"settings"`
	State    []byte          `json:"state,omitempty"`
}

func (a *Appliance) exportLocations() ([]exportLocation, error) {
	records, err := a.Locations()
	if err != nil {
		return nil, err
	}
	var out []exportLocation
	for i := range records {
		id := records[i].ID
		dir := a.locationDir(id)
		settings, err := os.ReadFile(filepath.Clean(filepath.Join(dir, locationSettingsFile)))
		if err != nil {
			return nil, fmt.Errorf("location %s: %w", id, err)
		}
		state, err := os.ReadFile(filepath.Clean(filepath.Join(dir, locationStateFile)))
		if err != nil && !errors.Is(err, fs.ErrNotExist) {
			return nil, fmt.Errorf("location %s: reading the state: %w", id, err)
		}
		out = append(out, exportLocation{ID: id, Settings: settings, State: state})
	}
	return out, nil
}

func (a *Appliance) importLocations(locations []exportLocation) error {
	for _, l := range locations {
		if !ValidLocationID(l.ID) {
			return fmt.Errorf("the export holds a location named %q, which is no location's name", l.ID)
		}
	}
	for _, l := range locations {
		dir := a.locationDir(l.ID)
		if err := os.MkdirAll(dir, privateDir); err != nil {
			return fmt.Errorf("preparing the location's folder: %w", err)
		}
		if err := WriteFileAtomic(filepath.Join(dir, locationSettingsFile), l.Settings); err != nil {
			return err
		}
		if len(l.State) == 0 {
			continue
		}
		if err := WriteFileAtomic(filepath.Join(dir, locationStateFile), l.State); err != nil {
			return err
		}
	}
	return nil
}

// LocationTemplatePool is the address of the template pool in a location's state.
const LocationTemplatePool = "module.account.proxmox_virtual_environment_pool.templates"
