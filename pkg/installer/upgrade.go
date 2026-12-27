package installer

import (
	"bytes"
	"context"
	"crypto/x509"
	_ "embed" // the in-container upgrade script
	"errors"
	"fmt"
	"io"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/kubehenge/kubehenge/pkg/appliance"
	"github.com/kubehenge/kubehenge/pkg/certfiles"
)

//go:embed upgrade.sh
var upgradeScript string

// Exit statuses of the upgrade script.
const (
	exitBusy       = 75
	exitRolledBack = 76
	exitStuck      = 77
	exitCutOff     = 78
)

const certRenewBefore = 60 * 24 * time.Hour

// requireAppliance stops unless the container is an appliance on this node. Without --ctid the
// cluster's one appliance is the container, and its ID is set.
func (r *Runner) requireAppliance(ctx context.Context) error {
	id := r.S.Cfg.CTID
	found := r.S.Node.ApplianceContainers(ctx)
	if id == "" {
		switch len(found) {
		case 0:
			return userErr("this cluster has no Kubehenge appliance", "Run install.sh without --upgrade or --certificate to install one")
		case 1:
			id = found[0].ID
			r.S.Cfg.CTID = id
		default:
			list := make([]string, len(found))
			for i, a := range found {
				list[i] = a.ID + " on " + a.Node
			}
			return userErr("this cluster has several Kubehenge appliances: "+strings.Join(list, ", "), "Name one with --ctid")
		}
	}
	for _, a := range found {
		if a.ID == id {
			if a.Node != r.S.Node.Hostname {
				return userErr(fmt.Sprintf("container %s runs on node %s", id, a.Node), "Run this there")
			}
			return nil
		}
	}
	conf, _ := r.pct(ctx, "config", id)
	for line := range strings.SplitSeq(conf, "\n") {
		if tags, ok := strings.CutPrefix(line, "tags:"); ok {
			if slices.Contains(strings.FieldsFunc(tags, func(c rune) bool { return c == ';' || c == ' ' }), "kubehenge") {
				return nil
			}
		}
	}
	return userErr(fmt.Sprintf("container %s is not Kubehenge's appliance", id), "")
}

func (r *Runner) startIfStopped(ctx context.Context) error {
	if out, _ := r.pct(ctx, "status", r.S.Cfg.CTID); !strings.Contains(out, "running") {
		if _, err := r.pct(ctx, "start", r.S.Cfg.CTID); err != nil {
			return userErr("container "+r.S.Cfg.CTID+" did not start", "See "+r.LogPath+" for Proxmox VE's message")
		}
	}
	return nil
}

func (*Runner) sayf(out io.Writer, format string, args ...any) {
	_, _ = fmt.Fprintf(out, format+"\n", args...)
}

func (r *Runner) envValue(ctx context.Context, key string) string {
	out, _ := r.inCT(ctx, "cat", "/etc/kubehenge/appliance.env")
	for line := range strings.SplitSeq(out, "\n") {
		if v, ok := strings.CutPrefix(line, key+"="); ok {
			return strings.TrimSpace(v)
		}
	}
	return ""
}

func (r *Runner) currentCertificate(ctx context.Context) *x509.Certificate {
	out, err := r.inCT(ctx, "cat", "/etc/kubehenge/tls.crt")
	if err != nil {
		return nil
	}
	c, err := parseCertFile([]byte(out))
	if err != nil {
		return nil
	}
	return c
}

// storedCertificate is the certificate an administrator gave the interface, nil when there is none
// or it is outside its validity, since the interface then serves the installer's. Only the file's
// certificates are read, never its key, because every command's output goes to the log.
func (r *Runner) storedCertificate(ctx context.Context) *x509.Certificate {
	out, err := r.inCT(ctx, "sed", "-n", "/-BEGIN CERTIFICATE-/,/-END CERTIFICATE-/p", appliance.InterfaceCertificatePath)
	if err != nil {
		return nil
	}
	c, err := parseCertFile([]byte(out))
	if err != nil || r.Now().Before(c.NotBefore) || r.Now().After(c.NotAfter) {
		return nil
	}
	return c
}

// signedHere reports whether this cluster's CA signed the certificate.
func (r *Runner) signedHere(c *x509.Certificate) bool {
	data, err := r.S.Node.readFile(clusterCA)
	if err != nil {
		return false
	}
	_, err = c.Verify(x509.VerifyOptions{Roots: poolOf(data), CurrentTime: c.NotBefore.Add(time.Hour), KeyUsages: []x509.ExtKeyUsage{x509.ExtKeyUsageAny}})
	return err == nil
}

// madeHere reports whether the installer made the certificate: signed by this cluster's CA or by itself.
func (r *Runner) madeHere(c *x509.Certificate) bool {
	return r.signedHere(c) || bytes.Equal(c.RawIssuer, c.RawSubject)
}

var hostLabelRE = regexp.MustCompile(`^[0-9A-Za-z.-]+$`)

// publicName returns the DNS name an installed appliance is reached by, empty when it is its
// address. The address an administrator set on the certificate page comes first. Then a
// certificate this cluster's CA signed carries the name the administrator gave on this node, beside
// the host name. A name from inside the container, whose root can write any, is taken only where
// this node's DNS resolves it to the appliance's address.
func (r *Runner) publicName(ctx context.Context, c *x509.Certificate, address string, out io.Writer) string {
	if set, err := r.inCT(ctx, "cat", appliance.PublicURLPath); err == nil && strings.TrimSpace(set) != "" {
		return r.resolvedName(ctx, hostOfURL(strings.TrimSpace(set)), address, out)
	}
	if c != nil && r.signedHere(c) {
		dns, _ := certNames(c)
		if len(dns) > 1 {
			return dns[1]
		}
		return ""
	}
	return r.resolvedName(ctx, hostOfURL(r.envValue(ctx, "KUBEHENGE_PUBLIC_URL")), address, out)
}

// hostOfURL is the host of an address such as https://kubehenge.example.org, empty when it reads as
// none.
func hostOfURL(s string) string {
	u, err := url.Parse(s)
	if err != nil {
		return ""
	}
	return u.Hostname()
}

// resolvedName is host where it is a DNS name this node's DNS resolves to address, else empty.
func (r *Runner) resolvedName(ctx context.Context, host, address string, out io.Writer) string {
	if host == "" || strings.HasPrefix(host, "[") || dottedRE.MatchString(host) || !hostLabelRE.MatchString(host) {
		return ""
	}
	if addrs, err := r.S.Node.LookupHost(ctx, host); err == nil {
		if slices.Contains(addrs, address) {
			return host
		}
	}
	r.sayf(out, "kubehenge: leaving %s out of the certificate, since this node's DNS does not resolve it to %s. Give it with --name to keep it", host, address)
	return ""
}

var dottedRE = regexp.MustCompile(`^[0-9.]+$`)

// installCertificate puts the staged certificate into an installed appliance and points the
// interface and Headlamp at the address users reach them by. Both read them when they start. The
// files are pushed under other names and renamed together, so that a cut-off leaves the pair whole.
func (r *Runner) installCertificate(ctx context.Context, cert *Certificate, public string) error {
	host := urlHost(public)
	if err := r.pushData(ctx, "tls.crt", cert.CertPEM, "/etc/kubehenge/tls.crt.new", "0644"); err != nil {
		return err
	}
	if err := r.pushData(ctx, "tls.key", cert.KeyPEM, "/etc/kubehenge/tls.key.new", "0600"); err != nil {
		return err
	}
	script := `
set -e
chown kubehenge:kubehenge /etc/kubehenge/tls.key.new
mv /etc/kubehenge/tls.key.new /etc/kubehenge/tls.key
mv /etc/kubehenge/tls.crt.new /etc/kubehenge/tls.crt
env=/etc/kubehenge/appliance.env
{ grep -v "^KUBEHENGE_PUBLIC_URL=" "$env" || true; echo "KUBEHENGE_PUBLIC_URL=https://$1"; } > "$env.new"
chmod 0644 "$env.new" && mv "$env.new" "$env"
echo "HEADLAMP_CONFIG_OIDC_CALLBACK_URL=https://$1:8443/oidc-callback" > /etc/kubehenge/headlamp.env
`
	_, err := r.inCT(ctx, "sh", "-c", script, "sh", host)
	return err
}

// applianceAddresses returns the container's addresses for the certificate, IPv4 first.
func (r *Runner) applianceAddresses(ctx context.Context) []string {
	v4, v6 := r.addresses(ctx)
	var list []string
	for _, a := range []string{v4, v6} {
		if a != "" {
			list = append(list, a)
		}
	}
	return list
}

// ReplaceCertificate replaces the certificate of an installed appliance.
func (r *Runner) ReplaceCertificate(ctx context.Context, out io.Writer) (*Result, error) {
	c := &r.S.Cfg
	r.initDefaults()
	if err := r.requireAppliance(ctx); err != nil {
		return nil, err
	}
	if err := r.startIfStopped(ctx); err != nil {
		return nil, err
	}
	addrs := r.applianceAddresses(ctx)
	if len(addrs) == 0 {
		return nil, userErr("container "+c.CTID+" has no IPv4 or IPv6 address", "")
	}
	name := c.Name
	if name == "" && !c.NoName {
		current := r.currentCertificate(ctx)
		name = r.publicName(ctx, current, addrs[0], out)
	}
	public := name
	if public == "" {
		public = addrs[0]
	}
	var cert *Certificate
	var err error
	if c.CertFile != "" {
		var b *certfiles.Bundle
		if b, err = r.S.Node.readOwn(c, r.Now()); err != nil {
			return nil, plainCertErr(err)
		}
		cert, err = OwnCertificate(b, public, r.Now())
	} else {
		cert, err = r.S.Node.MakeCertificate(r.hostnameOf(ctx), addrs, name, r.Now())
	}
	if err != nil {
		return nil, err
	}
	r.sayf(out, "ok   Certificate for %s", public)
	if err = r.installCertificate(ctx, cert, public); err != nil {
		return nil, userErr("copying the certificate into container "+c.CTID+" failed", "See "+r.LogPath)
	}
	// A certificate an administrator gave the interface is served before the installer's, so asking
	// for the installer's again takes it away, with the CA that may have signed it. The address set
	// on the page is in the appliance's environment from now on.
	if _, err = r.inCT(ctx, "rm", "-f", appliance.InterfaceCertificatePath, appliance.InterfaceCAPath, appliance.PublicURLPath, appliance.HeadlampEnvPath); err != nil {
		return nil, userErr("removing the stored certificate from container "+c.CTID+" failed", "See "+r.LogPath)
	}
	// So that ACME does not replace the certificate chosen here at its next renewal.
	if _, err = r.inCT(ctx, "sh", "-c", "rm -f "+appliance.ACMEFilesPattern); err != nil {
		return nil, userErr("removing the ACME setting from container "+c.CTID+" failed", "See "+r.LogPath)
	}
	if c.ACME.Directory != "" {
		if err = r.putACME(ctx, name); err != nil {
			return nil, err
		}
	}
	// Not while the management cluster is applied or removed: the restart would cut the run off.
	_, err = r.inCT(ctx, "flock", "-n", "-E", "75", "/var/lib/kubehenge", "sh", "-c", "systemctl restart kubehenge.service && systemctl stop kubehenge-headlamp.service")
	var ce *CmdError
	switch {
	case errors.As(err, &ce) && ce.Code == exitBusy:
		return nil, userErr("the certificate is in place but the interface is busy applying or removing the management cluster", "Run this again once that has finished")
	case err != nil:
		return nil, userErr("restarting the interface failed", "See: pct exec "+c.CTID+" -- journalctl -u kubehenge")
	}
	r.updateEntry(ctx, "https://"+urlHost(public), out)
	res := &Result{CTID: c.CTID, URL: "https://" + urlHost(public) + "/", Fingerprint: cert.Fingerprint, ValidUntil: cert.NotAfter, LogPath: r.LogPath}
	if c.ACME.Directory == "" {
		return res, nil
	}
	return r.acmeReplaced(ctx, res, out)
}

// acmeReplaced waits for the first ACME order after a replacement and reports its certificate, or
// why the one made here is still served.
func (r *Runner) acmeReplaced(ctx context.Context, res *Result, out io.Writer) (*Result, error) {
	got, err := r.awaitACME(ctx)
	if err != nil {
		return nil, err
	}
	if got.leaf == nil {
		r.sayf(out, "kubehenge: %s", acmeNote(got))
		return res, nil
	}
	r.sayf(out, "ok   Certificate from %s", acmeServer(r.S.Cfg.ACME.Directory))
	res.Fingerprint, res.ValidUntil = fingerprint(got.leaf), got.leaf.NotAfter
	return res, nil
}

func (r *Runner) initDefaults() {
	if r.Now == nil {
		r.Now = time.Now
	}
	if r.Sleep == nil {
		r.Sleep = time.Sleep
	}
	if r.done == nil {
		r.done = map[string]bool{}
	}
}

func (r *Runner) hostnameOf(ctx context.Context) string {
	conf, _ := r.pct(ctx, "config", r.S.Cfg.CTID)
	for line := range strings.SplitSeq(conf, "\n") {
		if h, ok := strings.CutPrefix(line, "hostname: "); ok {
			return strings.TrimSpace(h)
		}
	}
	return DefaultHostname
}

// updateEntry points this node's Kubernetes entry at the appliance's address when it leads elsewhere.
func (r *Runner) updateEntry(ctx context.Context, address string, out io.Writer) {
	conf, err := r.S.Node.readFile("/etc/kubehenge-pve-entry.conf")
	if err != nil {
		return
	}
	if _, err := os.Stat(r.S.Node.path("/usr/local/sbin/kubehenge-pve-entry")); err != nil {
		return
	}
	current := ""
	for line := range strings.SplitSeq(string(conf), "\n") {
		if v, ok := strings.CutPrefix(line, "url="); ok {
			current = v
		}
	}
	if current == address {
		return
	}
	if _, err := r.Exec.Run(ctx, "/usr/local/sbin/kubehenge-pve-entry", "--url", address); err != nil {
		r.sayf(out, "kubehenge: the entry still leads to %s. See %s", current, r.LogPath)
		return
	}
	r.sayf(out, "On every other node with the entry, run: kubehenge-pve-entry --url %s", address)
}

func (r *Runner) updateAfterUpgrade(ctx context.Context, out io.Writer) {
	r.Emit = func(e Event) {
		if e.State == StepRunning {
			r.sayf(out, "== %s", e.Detail)
		}
	}
	_ = r.stepUpdates(ctx)
}

// stageSoftware pushes the binaries, the module and the service units into the container beside
// their places. The upgrade script, or the swap on install, renames them over the old ones.
func (r *Runner) stageSoftware(ctx context.Context, tofu tofuPlan) error {
	// What a cut-off upgrade staged is gone first: the script applies every .new file it finds.
	if _, err := r.inCT(ctx, "sh", "-c", "rm -f /usr/local/bin/tofu.new /etc/kubehenge/proxmox-ca.pem.new /usr/local/share/ca-certificates/proxmox-ca.crt.new && mkdir -p /etc/kubehenge /usr/local/share/kubehenge /usr/local/share/ca-certificates"); err != nil {
		return err
	}
	share := filepath.Join(r.Dir, "share", "kubehenge")
	shareTar := filepath.Join(r.Work, "share.tar")
	if err := tarDir(share, shareTar); err != nil {
		return err
	}
	if err := r.push(ctx, filepath.Join(r.Dir, "bin", "kubehenge"), "/usr/local/bin/kubehenge.new", "0755"); err != nil {
		return err
	}
	if tofu {
		if err := r.push(ctx, filepath.Join(r.Work, "tofu", "tofu"), "/usr/local/bin/tofu.new", "0755"); err != nil {
			return err
		}
	}
	if err := r.push(ctx, shareTar, "/tmp/share.tar", ""); err != nil {
		return err
	}
	for unit := range strings.FieldsSeq(units) {
		if err := r.push(ctx, filepath.Join(share, "appliance", unit), "/etc/systemd/system/"+unit+".new", "0644"); err != nil {
			return err
		}
	}
	return nil
}

// stageCA pushes the CA of the Proxmox VE API beside its places, for the upgrade script to rename.
func (r *Runner) stageCA(ctx context.Context, ca []byte) error {
	if err := r.pushData(ctx, "proxmox-ca.pem", ca, "/etc/kubehenge/proxmox-ca.pem.new", "0644"); err != nil {
		return err
	}
	return r.pushData(ctx, "proxmox-ca.crt", ca, "/usr/local/share/ca-certificates/proxmox-ca.crt.new", "0644")
}

// Upgrade replaces the software of an installed appliance with a release no older, keeps its
// state, and stops if the management cluster is being applied.
func (r *Runner) Upgrade(ctx context.Context, out io.Writer) (*Result, error) {
	c := &r.S.Cfg
	installed, err := r.beginUpgrade(ctx, out)
	if err != nil {
		return nil, err
	}
	tofu, err := r.prepareTofu(ctx, out)
	if err != nil {
		return nil, err
	}
	plan, err := r.planAPI(ctx)
	if err != nil {
		return nil, err
	}
	if plan.newURL != "" {
		if err = r.checkNewURL(ctx, plan.newURL); err != nil {
			return nil, err
		}
	}
	if err = r.ensureKeyVolume(ctx, out); err != nil {
		return nil, err
	}
	if err = r.stageSoftware(ctx, tofu); err != nil {
		return nil, userErr("copying the software into container "+c.CTID+" failed", "See "+r.LogPath+" for the command's message")
	}
	if plan.newCA {
		if err = r.stageCA(ctx, plan.ca.PEM); err != nil {
			return nil, err
		}
	}
	if err = r.upgradeCertificate(ctx, out); err != nil {
		return nil, err
	}
	if err = r.recordNetwork(ctx); err != nil {
		return nil, userErr("recording container "+c.CTID+"'s network failed", "See "+r.LogPath+" for the command's message")
	}
	r.sayf(out, "== starting Kubehenge %s, and checking that it serves", r.version)
	proxies := strings.Join(c.TrustedProxies, ",")
	if c.NoTrustedProxy {
		proxies = optNone
	}
	timeServers := ""
	if r.S.Facts != nil {
		timeServers = strings.Join(r.S.Facts.TimeServers, ",")
	}
	reason, err := r.inCT(ctx, "flock", "-n", "-E", "75", "/var/lib/kubehenge", "sh", "-c", upgradeScript, "sh", "", c.CTID, plan.insecure, units, plan.newURL, proxies, timeServers)
	if err != nil {
		return nil, r.upgradeFailure(ctx, err, strings.TrimSpace(reason), installed)
	}
	r.address, r.address6 = r.addresses(ctx)
	r.updateAfterUpgrade(ctx, out)
	// An appliance installed before the installer protected it gets its protection here.
	if err = r.Protect(ctx); err != nil {
		r.warnings = append(r.warnings, "container "+c.CTID+" is not protected against deletion ("+err.Error()+"). Protect it with: pct set "+c.CTID+" --protection 1")
	}
	if !c.NoBackupJob {
		r.upgradeBackupJob(ctx, out)
	}
	r.sayf(out, "\nKubehenge %s is running in container %s. Apply the management cluster again from the interface to upgrade it too.", r.version, c.CTID)
	if plan.newURL != "" {
		r.sayf(out, "The appliance reaches the Proxmox VE API at %s. The management cluster and the clusters do from its next apply.", plan.newURL)
	}
	return &Result{CTID: c.CTID, Version: r.version, LogPath: r.LogPath, Warnings: r.warnings}, nil
}

// beginUpgrade unpacks the release and checks that the container takes it, returning the version
// it runs now.
func (r *Runner) beginUpgrade(ctx context.Context, out io.Writer) (string, error) {
	c := &r.S.Cfg
	r.initDefaults()
	if err := r.unpackRelease(); err != nil {
		return "", err
	}
	if err := r.requireAppliance(ctx); err != nil {
		return "", err
	}
	r.sayf(out, "== upgrading container %s to Kubehenge %s", c.CTID, r.version)
	if err := r.startIfStopped(ctx); err != nil {
		return "", err
	}
	// "none" only when the file is missing and no rollback marker is set, so a failed exec never
	// reads as a cut-off install. With a marker the upgrade script undoes the cut-off upgrade.
	installedOut, err := r.inCT(ctx, "sh", "-c", "a=/usr/local/share/.kubehenge-rollback; if [ -f /usr/local/share/kubehenge/VERSION ]; then cat /usr/local/share/kubehenge/VERSION; elif [ -e $a/shell-pending ] || [ -e $a/pending.json ]; then echo rollback; else echo none; fi")
	if err != nil {
		return "", err
	}
	installed := strings.TrimSpace(installedOut)
	if installed == "rollback" {
		installed = ""
	}
	if installed == "none" {
		// An install that was cut off after the container was made, which this run would only fail on.
		return "", userErr(fmt.Sprintf("container %s holds no Kubehenge software, so an install of it was cut off", c.CTID),
			"If it holds nothing you need, remove it with: pct unlock "+c.CTID+"; pct destroy "+c.CTID+" --purge. Then run install.sh again")
	}
	if versionLess(r.version, installed) {
		return "", userErr(fmt.Sprintf("container %s runs Kubehenge %s, newer than %s", c.CTID, installed, r.version), "")
	}
	return installed, r.needUpgradeSpace(ctx)
}

// upgradeFailure turns the exit of the upgrade script into the message that names the fix.
func (r *Runner) upgradeFailure(ctx context.Context, err error, reason, installed string) error {
	c := &r.S.Cfg
	before := installed
	if before == "" {
		before = "the release installed before"
	}
	code := -1
	if ce, ok := errors.AsType[*CmdError](err); ok {
		code = ce.Code
	}
	cleanup := "rm -rf /usr/local/bin/kubehenge.new /usr/local/bin/tofu.new /tmp/share.tar /etc/systemd/system/*.new /etc/kubehenge/proxmox-ca.pem.new /usr/local/share/ca-certificates/proxmox-ca.crt.new"
	switch code {
	case exitBusy:
		_, _ = r.inCT(ctx, "sh", "-c", cleanup)
		return userErr("the management cluster is being applied or removed, or the appliance upgraded, in container "+c.CTID, "Run this again once that has finished")
	case exitCutOff:
		_, _ = r.inCT(ctx, "sh", "-c", cleanup)
		return userErr(reason, "Undo it with: pct exec "+c.CTID+" -- systemctl restart kubehenge.service. Then run this again")
	case exitRolledBack:
		return userErr(fmt.Sprintf("release %s did not start: %s", r.version, reason), "Rolled back to "+before)
	case exitStuck:
		return userErr(fmt.Sprintf("release %s did not start: %s. Rolling back to %s failed too", r.version, reason, before), "See: pct exec "+c.CTID+" -- journalctl -u kubehenge")
	default:
		if reason == "" {
			reason = err.Error()
		}
		return userErr("upgrading container "+c.CTID+" failed: "+reason, "See "+r.LogPath)
	}
}

// tofuPlan says whether the upgrade pushes the installer's OpenTofu.
type tofuPlan bool

// prepareTofu keeps the container's OpenTofu when the appliance's own upgrades brought a newer
// one, since an older one cannot read the state a newer one wrote. Otherwise it fetches the
// installer's.
func (r *Runner) prepareTofu(ctx context.Context, out io.Writer) (tofuPlan, error) {
	if v, _ := r.inCT(ctx, "/usr/local/bin/tofu", "version"); strings.HasPrefix(v, "OpenTofu v") {
		have := strings.TrimPrefix(strings.SplitN(v, "\n", firstLineParts)[0], "OpenTofu v")
		if versionLess(r.TofuV, have) {
			r.sayf(out, "keeping OpenTofu %s, newer than the installer's %s", have, r.TofuV)
			return false, nil
		}
	}
	if err := r.stepTofu(ctx); err != nil {
		return false, err
	}
	return true, nil
}

// apiPlan is what an upgrade changes about the appliance's view of the Proxmox VE API.
type apiPlan struct {
	insecure, newURL string
	newCA            bool
	ca               *CAChoice
}

// planAPI works out the API URL and CA the upgrade sets. --proxmox-url moves the appliance to
// another address of the API, such as once the node it named is gone.
func (r *Runner) planAPI(ctx context.Context) (apiPlan, error) {
	c := &r.S.Cfg
	var plan apiPlan
	currentURL := r.envValue(ctx, "KUBEHENGE_PROXMOX_URL")
	if c.ProxmoxURL != "" && c.ProxmoxURL != currentURL {
		plan.newURL = c.ProxmoxURL
	}
	if c.ProxmoxURL == "" {
		c.ProxmoxURL = currentURL
	}
	switch {
	case c.Insecure:
		plan.insecure = "true"
	case c.ProxmoxCA != "":
		plan.insecure, plan.newCA = "false", true
	case plan.newURL != "" && r.envValue(ctx, "KUBEHENGE_PROXMOX_INSECURE") != "true":
		plan.newCA = true
	}
	if !plan.newCA {
		return plan, nil
	}
	ca, err := r.S.Node.DecideCA(ctx, c, c.ProxmoxURL)
	if err != nil {
		return plan, err
	}
	if ca.NeedsTrust && !c.TrustServedCA {
		return plan, userErr(fmt.Sprintf("the Proxmox VE API at %s serves a certificate from %s (SHA-256 fingerprint %s) that this node does not trust",
			c.ProxmoxURL, ca.Subject, ca.Fingerprint), "Check that it is your CA, then give it with --proxmox-ca <file>")
	}
	plan.ca = ca
	return plan, nil
}

// checkNewURL checks that the container resolves and reaches the API at its new URL.
func (r *Runner) checkNewURL(ctx context.Context, newURL string) error {
	host, port, _ := splitAPI(newURL)
	if !isAddress(host) {
		if _, err := r.inCT(ctx, "getent", "hosts", host); err != nil {
			return userErr("the container cannot resolve any name of the Proxmox VE API (tried "+host+")",
				"Give an address its certificate is valid for with --proxmox-url, or name servers the container reaches with --dns")
		}
	}
	if _, err := r.inCT(ctx, "timeout", "5", "bash", "-c", `exec 3<>"/dev/tcp/$1/$2"`, "bash", host, port); err != nil {
		return userErr(fmt.Sprintf("container %s cannot connect to the Proxmox VE API at %s on port %s", r.S.Cfg.CTID, host, port),
			"Check the node's firewall for that port and pveproxy's LISTEN_IP in /etc/default/pveproxy")
	}
	return nil
}

var (
	keyVolumeRE = regexp.MustCompile(`(?m)^mp\d+: .*mp=` + regexp.QuoteMeta(keyDir) + `(,|$)`)
	rootfsRE    = regexp.MustCompile(`(?m)^rootfs: ([^:]*):`)
)

// ensureKeyVolume adds the volume that holds the key of automatic upgrades, left out of backups.
func (r *Runner) ensureKeyVolume(ctx context.Context, out io.Writer) error {
	c := &r.S.Cfg
	conf, _ := r.pct(ctx, "config", c.CTID)
	if keyVolumeRE.MatchString(conf) {
		return nil
	}
	r.sayf(out, "== a volume for the key of automatic upgrades, left out of backups")
	free := 0
	for strings.Contains(conf, fmt.Sprintf("\nmp%d: ", free)) || strings.HasPrefix(conf, fmt.Sprintf("mp%d: ", free)) {
		free++
	}
	storage := ""
	if m := rootfsRE.FindStringSubmatch(conf); m != nil {
		storage = m[1]
	}
	if _, err := r.pct(ctx, "set", c.CTID, fmt.Sprintf("--mp%d", free), storage+":1,mp="+keyDir+",backup=0"); err != nil {
		return userErr("adding the key volume to container "+c.CTID+" failed", "See "+r.LogPath)
	}
	return nil
}

// upgradeCertificate renews a certificate the installer made once it has less than 60 days left,
// also while the interface serves another, since a reset goes back to it. The upgrade's restart
// puts it into use. An expiry warning is about the certificate served.
func (r *Runner) upgradeCertificate(ctx context.Context, out io.Writer) error {
	soon := r.Now().Add(certRenewBefore)
	current, stored := r.currentCertificate(ctx), r.storedCertificate(ctx)
	if current != nil && current.NotAfter.Before(soon) && (stored == nil || r.madeHere(current)) {
		if err := r.renewCertificate(ctx, current, out); err != nil {
			return err
		}
	}
	if stored != nil && stored.NotAfter.Before(soon) {
		r.sayf(out, "kubehenge: the certificate an administrator gave the interface is valid until %s. Replace it before then",
			stored.NotAfter.UTC().Format(time.RFC1123))
	}
	return nil
}

func (r *Runner) renewCertificate(ctx context.Context, current *x509.Certificate, out io.Writer) error {
	if !r.madeHere(current) {
		r.sayf(out, "kubehenge: the appliance's own certificate is valid until %s. Install a new one with: sh install.sh --certificate --cert <file> --key <file>",
			current.NotAfter.UTC().Format(time.RFC1123))
		return nil
	}
	r.sayf(out, "== renewing the certificate, valid until %s", current.NotAfter.UTC().Format(time.RFC1123))
	addrs := r.applianceAddresses(ctx)
	if len(addrs) == 0 {
		return userErr("container "+r.S.Cfg.CTID+" has no IPv4 or IPv6 address", "")
	}
	name := r.publicName(ctx, current, addrs[0], out)
	cert, err := r.S.Node.MakeCertificate(r.hostnameOf(ctx), addrs, name, r.Now())
	if err != nil {
		return err
	}
	public := name
	if public == "" {
		public = addrs[0]
	}
	return r.installCertificate(ctx, cert, public)
}

// needUpgradeSpace stops unless the container has room for an upgrade. It puts the new release
// beside the installed one and keeps that aside until the new one serves, so it needs about three
// times what is installed, and 64 MiB to spare.
func (r *Runner) needUpgradeSpace(ctx context.Context) error {
	df, _ := r.inCT(ctx, "df", "-Pk", "/usr/local/share")
	du, _ := r.inCT(ctx, "du", "-sk", "/usr/local/share/kubehenge", "/usr/local/bin/kubehenge", "/usr/local/bin/tofu")
	var room, installed int64
	if lines := strings.Split(strings.TrimSpace(df), "\n"); len(lines) > 1 {
		if f := strings.Fields(lines[1]); len(f) > dfAvailable {
			_, _ = fmt.Sscan(f[dfAvailable], &room)
		}
	}
	for line := range strings.SplitSeq(du, "\n") {
		var n int64
		if _, err := fmt.Sscan(line, &n); err == nil {
			installed += n
		}
	}
	want := upgradeFactor*installed + upgradeSlackKiB
	if room != 0 && room < want {
		return userErr(fmt.Sprintf("container %s has %d MiB free and the upgrade needs %d MiB", r.S.Cfg.CTID, room/kibPerMiB, want/kibPerMiB),
			fmt.Sprintf("Free space in it, or grow its disk with: pct resize %s rootfs +4G", r.S.Cfg.CTID))
	}
	return nil
}
