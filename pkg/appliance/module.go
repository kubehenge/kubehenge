package appliance

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/kubehenge/kubehenge/pkg/pve"
)

const (
	lineBuffer = 64 << 10
	maxLine    = 4 << 20
)

const rootConfig = `# Written by Kubehenge's appliance; changes are overwritten.
variable "settings" {
  type = any
}

# Lifted only by a removal that deletes the backup volume too.
variable "backup_volume_protection" {
  type    = bool
  default = true
}

module "management" {
  source = %q

  backup_volume = { protection = var.backup_volume_protection }

  proxmox_endpoint       = var.settings.proxmox_endpoint
  proxmox_apply_endpoint = var.settings.proxmox_apply_endpoint
  proxmox_ca_certificate = var.settings.proxmox_ca_certificate
  proxmox_insecure       = var.settings.proxmox_insecure
  proxmox_nodes          = var.settings.nodes

  proxmox_fallback_endpoints = var.settings.proxmoxFallbackEndpoints

  image_datastore        = var.settings.imageDatastore
  vm_datastore           = var.settings.vmDatastore
  bridge                 = var.settings.bridge
  vlan_id                = try(var.settings.vlan, null)
  mtu                    = try(var.settings.mtu, null)
  ip_families            = try(var.settings.ipFamilies, ["IPv4"])
  node_addresses         = var.settings.nodeAddresses
  node_addresses_ipv6    = try(var.settings.nodeAddressesIPv6, [])
  api_address            = var.settings.apiAddress
  gateway                = var.settings.gateway
  gateway_ipv6           = try(var.settings.gatewayIPv6, null)
  dns_servers            = var.settings.dnsServers
  search_domains         = var.settings.searchDomains
  time_servers           = var.settings.timeServers
  workload_datastores    = var.settings.workloadDatastores
  workload_bridges       = var.settings.workloadBridges
  bootstrap_datastore    = var.settings.bootstrapDatastore
  registry_mirrors       = var.settings.registryMirrors
  chart_repositories     = var.settings.chartRepositories
  release_mirror         = var.settings.releaseMirror
  site_ca                = try(var.settings.siteCA, "")
  time_zone              = try(var.settings.timeZone, "")
  workload_vm_id_range   = try(var.settings.workloadVMIDRange, null)
  controller_image       = var.settings.controllerImage
  vm_id_range            = var.settings.vmIdRange
  pod_subnets            = var.settings.podSubnets
  service_subnets        = var.settings.serviceSubnets
  cluster_oidc           = var.settings.clusterOIDC
  backup_targets         = var.settings.backupTargets
  proxmox_ha             = var.settings.proxmoxHA
  offer_ha_rules         = var.settings.offerHARules
  template_refresh       = var.settings.templateRefresh
  etcd_restore           = var.settings.etcdRestore
  headlamp_sign_in       = var.settings.headlampSignIn
  headlamp_actions       = var.settings.headlampActions

  cluster_sys_audit = var.settings.clusterSysAudit
  node_boot_logs    = var.settings.nodeBootLogs

  extra_cluster_namespaces = var.settings.extraClusterNamespaces
  api_audit_log            = var.settings.apiAuditLog
  version_overrides        = try(var.settings.versionOverrides, {})
  proxy                    = var.settings.proxy
}

output "kubeconfig" {
  value     = module.management.kubeconfig
  sensitive = true
}

output "talosconfig" {
  value     = module.management.talosconfig
  sensitive = true
}

output "api_endpoint" {
  value = module.management.api_endpoint
}
`

func (a *Appliance) run(ctx context.Context, j *Job, s *Settings, passphrase string, ticket *pve.Ticket) ([]byte, error) {
	if err := os.MkdirAll(a.workdir(), privateDir); err != nil {
		return nil, fmt.Errorf("preparing the module's working directory: %w", err)
	}
	was := a.SavedSettings()
	a.refreshFallbacks(ctx, ticket)
	ids, err := a.vmIDRange(ctx, ticket, s)
	if err != nil {
		return nil, err
	}
	change, err := a.checkNodes(ctx, j, ticket, s, was)
	if err != nil {
		return nil, err
	}
	if err = a.writeConfig(s, ids); err != nil {
		return nil, err
	}
	env, err := a.env(passphrase, ticketOrTokenAuth(ticket))
	if err != nil {
		return nil, err
	}
	if err = a.init(ctx, j, env); err != nil {
		return nil, err
	}
	if err = a.claimLease(ctx, j, env); err != nil {
		return nil, err
	}
	if err = a.forgetGone(ctx, j, env, change, was != nil); err != nil {
		return nil, err
	}
	if err = a.freshEtcdStarts(); err != nil {
		return nil, err
	}
	a.keepTalosconfig(ctx, j, env, passphrase)
	if err = a.applyCluster(ctx, j, env, s, ids, ticket, change, a.moveCheck(j, ticket, s, was, change)); err != nil {
		return nil, err
	}
	admin, err := a.output(ctx, env, "kubeconfig")
	if err != nil {
		return nil, err
	}
	endpoint, err := a.output(ctx, env, "api_endpoint")
	if err != nil {
		return nil, err
	}
	j.Add("Fetching the interface's credentials")
	kubeconfig, err := a.InterfaceKubeconfig(ctx, []byte(admin), endpoint, a.TokenPath())
	if err != nil {
		return nil, fmt.Errorf("the interface's kubeconfig: %w", err)
	}
	err = WriteFileAtomic(a.KubeconfigPath(), kubeconfig)
	if err != nil {
		return nil, err
	}
	talos, err := a.output(ctx, env, talosconfigName)
	if err != nil {
		return nil, err
	}
	if err = a.recordApplied(CredentialsExpire([]byte(admin), []byte(talos)), s); err != nil {
		return nil, err
	}
	a.setSiteFault("")
	a.setUpBackups(ctx, j, []byte(admin), []byte(talos), passphrase)
	return kubeconfig, nil
}

func (a *Appliance) applyWatched(ctx context.Context, j *Job, env []string, s *Settings, ticket *pve.Ticket, check moveCheck) error {
	stopWatch := a.watchCertificates(ctx, j, env, s)
	err := a.applyPlanned(ctx, j, env, ticket, check)
	stopWatch()
	if err != nil {
		return a.explainApply(ctx, j, env, s, ticket, err)
	}
	return nil
}

func (a *Appliance) explainApply(ctx context.Context, j *Job, env []string, s *Settings, ticket *pve.Ticket, err error) error {
	reason := a.explainWaits(ctx, j, env)
	if reason != "" && strings.Contains(err.Error(), "BackoffLimitExceeded") {
		err = fmt.Errorf("%w. The hook said: %s", err, reason)
	}
	if strings.Contains(err.Error(), "failed: DeadlineExceeded") {
		if reason != "" {
			err = fmt.Errorf("%w. Last seen: %s", err, reason)
		}
		err = fmt.Errorf("%w. The wait ran out of time, so apply again", err)
	}
	a.explainBlockedNetwork(ctx, j, s, ticket, err)
	return a.explainCertificates(ctx, j, env, s, err)
}

func ticketOrTokenAuth(ticket *pve.Ticket) []string {
	if ticket.Token != "" {
		return tokenAuth(ticket.Token)
	}
	return ticketAuth(ticket)
}

func (a *Appliance) setUpBackups(ctx context.Context, j *Job, admin, talos []byte, passphrase string) {
	if err := a.renewEtcdBackupCredential(ctx, talos); err != nil {
		j.Add("Renewing the credential of the etcd backups failed: " + err.Error())
		a.etcdBackupFailed(err)
	}
	if err := a.setUpVolumeBackups(ctx, talos, admin, passphrase); err != nil {
		j.Add("Setting up the backups on the backup volume failed: " + err.Error())
		a.volumeBackupFailed(err)
	}
	unknown, err := a.labelZones(ctx, admin)
	if err != nil {
		j.Add("Setting the management nodes' zones failed: " + err.Error())
	}
	if len(unknown) > 0 {
		j.Add("Proxmox VE lists no VM for node " + strings.Join(unknown, ", ") + ", whose zone stays as it is")
	}
}

func (a *Appliance) init(ctx context.Context, j *Job, env []string) error {
	lock, err := os.ReadFile(filepath.Join(a.Module, ".terraform.lock.hcl"))
	if err != nil {
		return fmt.Errorf("the module's provider lock: %w", err)
	}
	if err = WriteFileAtomic(filepath.Join(a.workdir(), ".terraform.lock.hcl"), lock); err != nil {
		return err
	}
	j.Add("Preparing OpenTofu")
	return a.tofu(ctx, j, env, plainLine, "init", "-input=false", "-lockfile=readonly", "-no-color") //nolint:misspell // OpenTofu's flag
}

func (a *Appliance) writeConfig(s *Settings, ids VMIDRange) error {
	ranges, err := s.ranges()
	if err != nil {
		return err
	}
	dir := a.workdir()
	// OpenTofu copies a module given by absolute path into .terraform. <package>//<subdir> copies the
	// whole directory, so the module still finds the charts beside it.
	module := filepath.ToSlash(filepath.Dir(a.Module)) + "//" + filepath.Base(a.Module)
	err = WriteFileAtomic(filepath.Join(dir, "main.tf"), fmt.Appendf(nil, rootConfig, module))
	if err != nil {
		return err
	}
	values := map[string]any{
		"proxmox_endpoint":       a.ProxmoxURL,
		"proxmox_apply_endpoint": nilIfEmpty(pve.Fallback(a.ProxmoxURL)),
		"proxmox_ca_certificate": a.ProxmoxCA,
		"proxmox_insecure":       a.ProxmoxInsecure,
		"nodes":                  s.Nodes,
		"imageDatastore":         s.ImageDatastore,
		"vmDatastore":            s.VMDatastore,
		"bridge":                 s.Bridge,
		"vlan":                   s.VLAN,
		"mtu":                    nilIfZero(s.MTU),
		"nodeAddresses":          append([]string{}, s.NodeAddresses...),
		"apiAddress":             s.APIAddress,
		"gateway":                nilIfEmpty(s.Gateway),
		"dnsServers":             s.DNSServers,
		"searchDomains":          append([]string{}, s.SearchDomains...),
		"timeServers":            append([]string{}, s.timeServers(a.HostTimeServers)...),
		"workloadDatastores":     s.WorkloadDatastores,
		"workloadBridges":        s.WorkloadBridges,
		"bootstrapDatastore":     s.BootstrapDatastore,
		"registryMirrors":        nonNilMirrors(s.RegistryMirrors),
		"chartRepositories":      moduleChartRepositories(s.ChartRepositories),
		"releaseMirror":          moduleReleaseMirror(s.ReleaseMirror),
		"controllerImage":        nilIfEmpty(s.ControllerImage),
		"vmIdRange":              ids,
		"podSubnets":             ranges.pods,
		"serviceSubnets":         ranges.services,
		"clusterOIDC":            moduleOIDC(s.ClusterOIDC),
		"backupTargets":          moduleBackupTargets(s.BackupTargets),
		"proxmoxHA":              s.ProxmoxHA,
		"offerHARules":           s.OfferHARules,
		"templateRefresh":        moduleTemplateRefresh(s.TemplateRefresh, s.TimeZone),
		"etcdRestore":            s.RestoresEtcd(),
		"headlampSignIn":         s.SignsInToHeadlamp(),
		"headlampActions":        s.OffersHeadlampActions(),

		"proxmoxFallbackEndpoints": a.FallbackURLs(),
		"clusterSysAudit":          s.GivesClusterSysAudit(),
		"nodeBootLogs":             s.ReadsNodeBootLogs(),
		"apiAuditLog":              s.LogsAPIAudit(),
		"proxy":                    moduleProxy(s, a.Endpoints()...),
		"extraClusterNamespaces":   append([]string{}, s.ExtraClusterNamespaces...),
	}
	if trust := s.siteTrust(); trust != "" {
		values["siteCA"] = trust
	}
	if s.TimeZone != "" {
		values["timeZone"] = s.TimeZone
	}
	if s.WorkloadVMIDRange != nil {
		values["workloadVMIDRange"] = s.WorkloadVMIDRange
	}
	if len(s.held) > 0 {
		values["versionOverrides"] = s.held
	}
	if s.HasIPv6() {
		values["ipFamilies"] = s.Families()
		values["nodeAddressesIPv6"] = append([]string{}, s.NodeAddressesIPv6...)
		values["gatewayIPv6"] = nilIfEmpty(s.GatewayIPv6)
	}
	raw, err := json.MarshalIndent(map[string]any{"settings": values}, "", "  ")
	if err != nil {
		return fmt.Errorf("encoding the module's variables: %w", err)
	}
	err = WriteFileAtomic(filepath.Join(dir, "terraform.tfvars.json"), raw)
	if err != nil {
		return err
	}
	s.ControllerImageRelease = ""
	if s.ControllerImage != "" {
		s.ControllerImageRelease = a.Release
	}
	settings, err := json.MarshalIndent(s, "", "  ")
	if err != nil {
		return fmt.Errorf("encoding the settings: %w", err)
	}
	switch {
	case a.ReleasesHA(s):
		err = WriteFileAtomic(a.haReleasePath(), nil)
	case s.ProxmoxHA:
		err = a.HAReleased()
	}
	if err != nil {
		return fmt.Errorf("recording whether Proxmox VE HA is being switched off: %w", err)
	}
	if err = a.writeHeadlampProxyEnv(s); err != nil {
		return err
	}
	return WriteFileAtomic(filepath.Join(dir, "settings.json"), settings)
}

func (a *Appliance) HeadlampDirect(hosts []string) error {
	a.headlampMu.Lock()
	same := slices.Equal(a.headlampDirect, hosts)
	a.headlampDirect = hosts
	a.headlampMu.Unlock()
	saved := a.SavedSettings()
	if same || saved == nil {
		return nil
	}
	return a.writeHeadlampProxyEnv(saved)
}

func (a *Appliance) writeHeadlampProxyEnv(s *Settings) error {
	var env []byte
	if s.Proxy.Enabled() {
		a.headlampMu.Lock()
		direct := slices.Clone(a.headlampDirect)
		a.headlampMu.Unlock()
		full := s.Proxy.FullURL()
		env = []byte("HTTPS_PROXY=" + full + "\nHTTP_PROXY=" + full + "\nNO_PROXY=" +
			strings.Join(append(s.NoProxyList(a.ProxmoxURL), direct...), ",") + "\n")
		if ca := s.OutboundCA(); ca != "" && a.HeadlampDir != "" {
			path := filepath.Join(a.HeadlampDir, "outbound-ca.pem")
			if err := writeAtomicFrom(path, strings.NewReader(ca), publicFile); err != nil {
				return err
			}
			env = append(env, "SSL_CERT_FILE="+path+"\n"...)
			env = fmt.Appendf(env, "# %x\n", sha256.Sum256([]byte(ca)))
		}
	}
	if old, err := os.ReadFile(filepath.Join(a.Dir, HeadlampProxyEnvFile)); err == nil && bytes.Equal(old, env) {
		return nil
	}
	return WriteFileAtomic(filepath.Join(a.Dir, HeadlampProxyEnvFile), env)
}

func ticketAuth(t *pve.Ticket) []string {
	if t.Token != "" {
		return tokenAuth(t.Token)
	}
	return []string{"PROXMOX_VE_AUTH_TICKET=" + t.Ticket, "PROXMOX_VE_CSRF_PREVENTION_TOKEN=" + t.CSRF}
}

func tokenAuth(token string) []string {
	return []string{"PROXMOX_VE_API_TOKEN=" + token}
}

const cliConfig = `# Written by Kubehenge's appliance; changes are overwritten.
provider_installation {
  filesystem_mirror {
    path    = %q
    include = ["registry.opentofu.org/*/*"]
  }
}
`

func (a *Appliance) providers() string { return filepath.Join(filepath.Dir(a.Module), "providers") }

func (a *Appliance) env(passphrase string, auth []string) ([]string, error) {
	config := filepath.Join(a.Dir, "tofu.tfrc")
	if err := WriteFileAtomic(config, fmt.Appendf(nil, cliConfig, filepath.ToSlash(a.providers()))); err != nil {
		return nil, fmt.Errorf("writing OpenTofu's configuration: %w", err)
	}
	env := []string{
		"PATH=/usr/local/bin:/usr/bin:/bin",
		"HOME=" + a.Dir,
		"TF_IN_AUTOMATION=1",
		"TF_INPUT=0",
		"TF_CLI_CONFIG_FILE=" + config,
		"TF_ENCRYPTION=" + encryption(passphrase),
	}
	env = append(env, auth...)
	out, err := a.OutboundEnv()
	if err != nil {
		return nil, err
	}
	return append(env, out...), nil
}

func (a *Appliance) OutboundEnv() ([]string, error) {
	var env []string
	saved := a.SavedSettings()
	if saved != nil && saved.Proxy.Enabled() {
		env = append(env, saved.Proxy.Env(saved.NoProxyList(a.Endpoints()...))...)
	} else {
		for _, k := range []string{"HTTPS_PROXY", "HTTP_PROXY", "NO_PROXY", "https_proxy", "http_proxy", "no_proxy"} {
			if v, ok := os.LookupEnv(k); ok {
				env = append(env, k+"="+v)
			}
		}
	}
	if saved != nil && saved.OutboundCA() != "" {
		path := filepath.Join(a.workdir(), "outbound-ca.pem")
		if err := WriteFileAtomic(path, []byte(saved.OutboundCA())); err != nil {
			return nil, err
		}
		env = append(env, "SSL_CERT_FILE="+path)
	}
	return env, nil
}

func moduleProxy(s *Settings, proxmoxURLs ...string) map[string]any {
	out := map[string]any{"url": "", "no_proxy": "", moduleCABundle: ""}
	if !s.Proxy.Enabled() {
		return out
	}
	out["url"] = s.Proxy.FullURL()
	out["no_proxy"] = strings.Join(s.NoProxyList(proxmoxURLs...), ",")
	out[moduleCABundle] = s.Proxy.trust()
	return out
}

const tofuGrace = 5 * time.Minute

const (
	tofuApply      = "apply"
	tofuState      = "state"
	diagnosticLine = "diagnostic"
	providersSize  = 256 * mebibyte
	stateMargin    = 64 * mebibyte
)

func (a *Appliance) checkRoom(dir, command string) error {
	switch command {
	case "init", tofuApply, "destroy", tofuState:
	default:
		return nil
	}
	need := uint64(stateMargin)
	if _, err := os.Stat(filepath.Join(dir, ".terraform", "providers")); err != nil {
		need += providersSize
	}
	free := a.FreeSpace
	if free == nil {
		free = diskFree
	}
	return checkRoom(free, dir, need, "OpenTofu")
}

func (a *Appliance) tofu(ctx context.Context, j *Job, env []string, message func(line string) string, args ...string) error {
	return a.tofuIn(ctx, a.workdir(), j, env, message, args...)
}

func (a *Appliance) tofuIn(ctx context.Context, dir string, j *Job, env []string, message func(line string) string, args ...string) error {
	if err := a.checkRoom(dir, args[0]); err != nil {
		return err
	}
	if saved := a.SavedSettings(); saved != nil {
		j.Hide(saved.Proxy.Secrets()...)
	}
	run := ctx
	if deadline, ok := ctx.Deadline(); ok {
		var cancel context.CancelFunc
		run, cancel = context.WithDeadline(ctx, deadline.Add(-tofuGrace))
		defer cancel()
	}
	cmd := exec.CommandContext(run, a.Tofu, append([]string{"-chdir=" + dir}, args...)...) //nolint:gosec // the binary and arguments are the appliance's own
	cmd.Cancel = func() error { return cmd.Process.Signal(os.Interrupt) }
	cmd.WaitDelay = tofuGrace
	cmd.Env = env
	out, err := cmd.StdoutPipe()
	if err != nil {
		return fmt.Errorf("tofu %s: %w", args[0], err)
	}
	cmd.Stderr = cmd.Stdout
	err = cmd.Start()
	if err != nil {
		return fmt.Errorf("tofu %s: %w", args[0], err)
	}
	sc := bufio.NewScanner(out)
	sc.Buffer(make([]byte, lineBuffer), maxLine)
	var failures []string
	for sc.Scan() {
		if d := errorDiagnostic(sc.Text()); d != "" {
			failures = append(failures, d)
		}
		if line := message(sc.Text()); line != "" {
			j.Add(line)
		}
	}
	if scanErr := sc.Err(); scanErr != nil {
		j.Add(fmt.Sprintf("The rest of tofu's output is left out of this log: %v", scanErr))
	}
	_, _ = io.Copy(io.Discard, out)
	err = cmd.Wait()
	switch {
	case err != nil && errors.Is(context.Cause(ctx), ErrServiceStopped):
		return fmt.Errorf("tofu %s: interrupted as %w, so run it again: %w", args[0], ErrServiceStopped, err)
	case err != nil && run.Err() != nil && ctx.Err() == nil:
		return fmt.Errorf("tofu %s: interrupted before the Proxmox VE sign-in expired or this step timed out, so run it again: %w", args[0], err)
	case err != nil && len(failures) > 0:
		return &tofuError{fmt.Errorf("tofu %s: %w: %s", args[0], err, strings.Join(failures, "; ")), failures}
	case err != nil:
		return fmt.Errorf("tofu %s: %w", args[0], err)
	}
	return nil
}

type tofuError struct {
	err         error
	diagnostics []string
}

func (e *tofuError) Error() string { return e.err.Error() }

func (e *tofuError) Unwrap() error { return e.err }

func errorDiagnostic(line string) string {
	var m tofuMessage
	if json.Unmarshal([]byte(line), &m) != nil || m.Type != diagnosticLine || m.Level != "error" {
		return ""
	}
	d := m.Diagnostic
	text := strings.TrimSpace(d.Summary)
	if detail := strings.TrimSpace(d.Detail); detail != "" {
		text += ": " + detail
	}
	if d.Address != "" {
		text = d.Address + ": " + text
	}
	return text
}

func (a *Appliance) output(ctx context.Context, env []string, name string) (string, error) {
	out, err := a.read(ctx, env, "output", "-raw", name)
	return string(out), err
}

func (a *Appliance) read(ctx context.Context, env []string, args ...string) ([]byte, error) {
	return a.readIn(ctx, a.workdir(), env, args...)
}

func (a *Appliance) readIn(ctx context.Context, dir string, env []string, args ...string) ([]byte, error) {
	what := args[0] + " " + args[len(args)-1]
	cmd := exec.CommandContext(ctx, a.Tofu, append([]string{"-chdir=" + dir}, args...)...) //nolint:gosec // the binary and arguments are the appliance's own
	cmd.Env = env
	out, err := cmd.Output()
	if exit, ok := errors.AsType[*exec.ExitError](err); ok {
		stderr := strings.TrimSpace(string(exit.Stderr))
		if saved := a.SavedSettings(); saved != nil {
			j := &Job{}
			j.Hide(saved.Proxy.Secrets()...)
			if j.hidden != nil {
				stderr = j.hidden.Replace(stderr)
			}
		}
		return nil, fmt.Errorf("tofu %s: %s", what, stderr)
	}
	if err != nil {
		return nil, fmt.Errorf("tofu %s: %w", what, err)
	}
	return out, nil
}

func moduleOIDC(providers []OIDCProvider) []map[string]any {
	out := make([]map[string]any, 0, len(providers))
	for i := range providers {
		p := &providers[i]
		var scopes any
		if len(p.Scopes) > 0 {
			scopes = p.Scopes
		}
		out = append(out, map[string]any{
			"issuer_url":            p.IssuerURL,
			"client_id":             p.ClientID,
			"username_claim":        nilIfEmpty(p.UsernameClaim),
			"username_prefix":       p.UsernamePrefix,
			"groups_claim":          nilIfEmpty(p.GroupsClaim),
			"groups_prefix":         p.GroupsPrefix,
			"scopes":                scopes,
			"certificate_authority": nilIfEmpty(p.CertificateAuthority),
			"public_issuer":         p.PublicIssuer,
		})
	}
	return out
}

func nonNilMirrors(m map[string][]string) map[string][]string {
	if m == nil {
		return map[string][]string{}
	}
	return m
}

func nilIfZero(n int) any {
	if n == 0 {
		return nil
	}
	return n
}

func nilIfEmpty(s string) any {
	if s == "" {
		return nil
	}
	return s
}

func encryption(passphrase string) string {
	return fmt.Sprintf(`key_provider "pbkdf2" "passphrase" {
  passphrase = "%s"
}
method "aes_gcm" "passphrase" {
  keys = key_provider.pbkdf2.passphrase
}
state {
  method   = method.aes_gcm.passphrase
  enforced = true
}
plan {
  method   = method.aes_gcm.passphrase
  enforced = true
}
`, hclEscape(passphrase))
}

func hclEscape(s string) string {
	return strings.NewReplacer(`\`, `\\`, `"`, `\"`, "${", "$${", "%{", "%%{").Replace(s)
}

func plainLine(line string) string { return strings.TrimRight(line, " \r") }

type tofuMessage struct {
	Level      string         `json:"@level"`
	Message    string         `json:"@message"`
	Type       string         `json:"type"`
	Diagnostic tofuDiagnostic `json:"diagnostic"`
}

type tofuDiagnostic struct {
	Summary string `json:"summary"`
	Detail  string `json:"detail"`
	Address string `json:"address"`
}

func guestAgentAuditRefused(d *tofuDiagnostic) bool {
	text := d.Summary + " " + d.Detail
	return strings.Contains(text, "network interfaces from QEMU agent") && strings.Contains(text, "403")
}

// Every -target is the appliance's own, so OpenTofu's warnings about it ask nothing of the user.
func ownTargeting(m *tofuMessage) bool {
	s := m.Diagnostic.Summary
	return m.Level == "warn" && (s == "Resource targeting is in effect" || s == "Applied changes may be incomplete")
}

func jsonMessage(line string) string {
	var m tofuMessage
	if json.Unmarshal([]byte(line), &m) != nil {
		return strings.TrimSpace(line)
	}
	if m.Type == diagnosticLine && ownTargeting(&m) {
		return ""
	}
	if m.Type == diagnosticLine && m.Diagnostic.Detail != "" {
		if guestAgentAuditRefused(&m.Diagnostic) {
			return fmt.Sprintf("%s: %s: Proxmox VE refused to list the guest agent's network addresses, since the user lacks VM.GuestAgent.Audit. The setup does not use them.", m.Level, m.Diagnostic.Address)
		}
		if m.Diagnostic.Address != "" {
			return fmt.Sprintf("%s: %s: %s: %s", m.Level, m.Diagnostic.Address, m.Diagnostic.Summary, m.Diagnostic.Detail)
		}
		return fmt.Sprintf("%s: %s: %s", m.Level, m.Diagnostic.Summary, m.Diagnostic.Detail)
	}
	return m.Message
}
