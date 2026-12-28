package cli

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/spf13/cobra"
	"github.com/spf13/pflag"

	"github.com/kubehenge/kubehenge/pkg/appliance"
	"github.com/kubehenge/kubehenge/pkg/provisioner"
)

var (
	errNoAppliance     = errors.New("this interface does not manage its management cluster")
	errSetupNotAllowed = errors.New("the user may not change the management settings")
	errNotSetUp        = errors.New("the management cluster is not set up yet")
	errNothingToSet    = errors.New("give a setting to change: see kubehenge appliance settings set --help")
)

// settingsCommand shows and changes the management settings the interface's Setup and
// Administration pages hold for every cluster: the site CA, the site time zone and the VM ID range.
func (o *applianceOptions) settingsCommand() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "settings",
		Short: "Show every management setting the interface's All settings shows",
		Args:  noArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			return o.signedIn(cmd, func(ctx context.Context, s *applianceSession) error {
				saved, view, err := readSetup(ctx, s)
				if err != nil {
					return err
				}
				if o.output != "" {
					return printAnswer(cmd, view.Settings, o.output)
				}
				return printSettings(cmd, saved, view)
			})
		},
	}
	o.outputFlag(cmd)
	cmd.AddCommand(o.settingsSetCommand(), o.settingsGetCommand(), o.settingsApplyCommand())
	return cmd
}

// printSettings lists the settings in the interface's groups, under its labels.
func printSettings(cmd *cobra.Command, s *appliance.Settings, view setupView) error {
	list := func(v []string, none string) string {
		if len(v) == 0 {
			return none
		}
		return strings.Join(v, ", ")
	}
	on := func(b bool) string {
		if b {
			return "On"
		}
		return "Off"
	}
	onByDefault := func(b *bool) string { return on(b == nil || *b) }
	mtu := "Bridge's"
	if s.MTU > 0 {
		mtu = strconv.Itoa(s.MTU)
	}
	proxy := none
	if s.Proxy != nil {
		proxy = s.Proxy.URL
	}
	oidc := make([]string, 0, len(s.ClusterOIDC))
	for i := range s.ClusterOIDC {
		oidc = append(oidc, s.ClusterOIDC[i].IssuerURL)
	}
	targets := make([]string, 0, len(s.BackupTargets))
	for _, t := range s.BackupTargets {
		targets = append(targets, t.Name)
	}
	groups := []struct {
		name string
		rows [][2]string
	}{
		{"Placement", [][2]string{{"Time zone", orNone(s.TimeZone)}}},
		{"Network", [][2]string{
			{"MTU", mtu},
			{"Search domains", list(s.SearchDomains, none)},
			{"Time servers", list(s.TimeServers, "Talos's")},
			{"Proxy", proxy},
			{"Pod ranges", list(s.PodSubnets, "Automatic")},
			{"Service ranges", list(s.ServiceSubnets, "Automatic")},
		}},
		{"Clusters", [][2]string{
			{"Cluster storages", list(s.WorkloadDatastores, none)},
			{"Cluster bridges", list(s.WorkloadBridges, none)},
			{"VM ID range", vmIDRangeSummary(s.WorkloadVMIDRange)},
			{"Registry mirrors", orNone(strings.Join(slices.Sorted(maps.Keys(s.RegistryMirrors)), ", "))},
			{"Site CA", siteCASummary(s.SiteCA)},
			{"Extra namespaces", list(s.ExtraClusterNamespaces, none)},
		}},
		{"Services", [][2]string{
			{"Proxmox VE HA", on(s.ProxmoxHA)},
			{"etcd restores", restoresSummary(s, view)},
			{"Headlamp sign-in", onByDefault(s.HeadlampSignIn)},
			{"Headlamp actions", onByDefault(s.HeadlampActions)},
			{"HA rule placements", on(s.OfferHARules)},
			{"HA rule labels", onByDefault(s.ClusterSysAudit)},
			{"Nodes' boot logs", onByDefault(s.NodeBootLogs)},
			{"kubectl changes", onByDefault(s.APIAuditLog)},
			{"Identity providers", list(oidc, none)},
			{"Backup targets", list(targets, none)},
		}},
	}
	for _, g := range groups {
		if err := say(cmd, g.name); err != nil {
			return err
		}
		t := table(cmd)
		for _, r := range g.rows {
			row(t, "  "+r[0], r[1])
		}
		if err := flush(t); err != nil {
			return err
		}
	}
	for _, w := range s.EgressWarnings() {
		if err := say(cmd, "Warning: "+w); err != nil {
			return err
		}
	}
	return nil
}

// restoresSummary says whether etcd restores run, and why not where the settings do not choose.
func restoresSummary(s *appliance.Settings, view setupView) string {
	switch {
	case view.EtcdRestoreLeftOff:
		return "Off, needs VM.GuestAgent.Unrestricted on /"
	case view.EtcdRestoreOff:
		return "Off, on with the next apply"
	case s.RestoresEtcd():
		return "On"
	}
	return "Off"
}

func vmIDRangeSummary(r *provisioner.VMIDRange) string {
	if r == nil {
		return orNone("")
	}
	return r.String()
}

func siteCASummary(pem string) string {
	if pem == "" {
		return none
	}
	return fmt.Sprintf("%d bytes of PEM", len(pem))
}

// savedSettings reads the settings of the last apply as the interface shows them.
func savedSettings(ctx context.Context, s *applianceSession) (*appliance.Settings, []byte, error) {
	settings, view, err := readSetup(ctx, s)
	return settings, view.Settings, err
}

// setupView is what the interface's setup page reads.
type setupView struct {
	Appliance    bool            `json:"appliance"`
	Allowed      bool            `json:"allowed"`
	Settings     json.RawMessage `json:"settings"`
	BusyClusters []string        `json:"busyClusters"`
	// EtcdRestoreOff tells that restores do not run although the settings do not switch them off,
	// and EtcdRestoreLeftOff that the user's apply would not switch them on.
	EtcdRestoreOff     bool `json:"etcdRestoreOff"`
	EtcdRestoreLeftOff bool `json:"etcdRestoreLeftOff"`
}

// readSetup reads the saved settings and the rest of the setup page, such as the clusters busy now.
func readSetup(ctx context.Context, s *applianceSession) (*appliance.Settings, setupView, error) {
	var view setupView
	if _, err := s.call(ctx, http.MethodGet, "/api/setup", nil, &view); err != nil {
		return nil, view, err
	}
	switch {
	case !view.Appliance:
		return nil, view, errNoAppliance
	case !view.Allowed:
		return nil, view, errSetupNotAllowed
	case len(view.Settings) == 0 || string(view.Settings) == "null":
		return nil, view, errNotSetUp
	}
	var settings appliance.Settings
	if err := json.Unmarshal(view.Settings, &settings); err != nil {
		return nil, view, fmt.Errorf("the interface's settings: %w", err)
	}
	return &settings, view, nil
}

// settingsChange is what settings set changes in the saved settings. A setting it does not set keeps
// its value.
type settingsChange struct {
	edits      []func(*appliance.Settings)
	passphrase string
	// addRoots adds the roots a refusal names as presented by the hosts and lacking from the site CA,
	// and applies again.
	addRoots bool
	// noWait returns once the apply is started, else it is followed for timeout.
	noWait  bool
	timeout time.Duration
}

// missingRootsError is a save the interface refused over roots the Proxmox VE nodes presented and the site CA
// lacks.
type missingRootsError struct {
	message string
	roots   []appliance.MissingRoot
}

func (e *missingRootsError) Error() string { return e.message }

// rootNames are the roots' names, quoted, for a line to name them by.
func rootNames(roots []appliance.MissingRoot) string {
	names := make([]string, 0, len(roots))
	for _, r := range roots {
		names = append(names, fmt.Sprintf("%q", r.Name))
	}
	return strings.Join(names, ", ")
}

// apply sends the saved settings with the change to the route Setup saves through, which checks them.
// It returns the roots it added to the site CA.
func (c *settingsChange) apply(ctx context.Context, cmd *cobra.Command, s *applianceSession) ([]appliance.MissingRoot, error) {
	settings, view, err := readSetup(ctx, s)
	if err != nil {
		return nil, err
	}
	if busy := view.BusyClusters; len(busy) > 0 {
		if err = say(cmd, fmt.Sprintf("Warning: %d clusters are busy and may be disturbed: %s", len(busy), strings.Join(busy, ", "))); err != nil {
			return nil, err
		}
	}
	for _, edit := range c.edits {
		edit(settings)
	}
	save := func() error {
		_, saveErr := s.call(ctx, http.MethodPost, "/api/setup", map[string]any{"settings": settings, "passphrase": c.passphrase}, nil)
		return saveErr
	}
	err = save()
	refused, ok := errors.AsType[*missingRootsError](err)
	switch {
	case !ok:
		return nil, err
	case !c.addRoots:
		return nil, fmt.Errorf("%w\nGive --add-missing-roots to add %s", err, rootNames(refused.roots))
	}
	settings.SiteCA, settings.SiteBundle = appliance.WithRoots(settings.SiteCA, refused.roots), ""
	if err := save(); err != nil {
		return nil, err
	}
	return refused.roots, nil
}

// applyAndSay applies the change and says which roots it added to the site CA.
func (c *settingsChange) applyAndSay(ctx context.Context, cmd *cobra.Command, s *applianceSession) error {
	added, err := c.apply(ctx, cmd, s)
	if err != nil {
		return err
	}
	if len(added) > 0 {
		if err = say(cmd, "Added "+rootNames(added)+" to the site CA"); err != nil {
			return err
		}
	}
	if err = say(cmd, "Applying the settings"); err != nil || c.noWait {
		return err
	}
	if err = s.untilJobEnds(ctx, cmd.ErrOrStderr(), c.timeout); err != nil {
		return err
	}
	return say(cmd, "Applied the settings")
}

// listFlags are the settings that are lists, by flag, each with its label and where it lives.
var listFlags = []struct {
	flag, usage string
	field       func(*appliance.Settings) *[]string
}{
	{"nodes", "Proxmox VE nodes the management cluster runs on, in turn", func(s *appliance.Settings) *[]string { return &s.Nodes }},
	{"search-domains", "search domains appended to names without dots", func(s *appliance.Settings) *[]string { return &s.SearchDomains }},
	{"time-servers", "NTP servers the nodes keep their clocks with", func(s *appliance.Settings) *[]string { return &s.TimeServers }},
	{"pod-ranges", "the management cluster's pod ranges", func(s *appliance.Settings) *[]string { return &s.PodSubnets }},
	{"service-ranges", "the management cluster's service ranges", func(s *appliance.Settings) *[]string { return &s.ServiceSubnets }},
	{"cluster-storages", "Proxmox VE storages clusters may use", func(s *appliance.Settings) *[]string { return &s.WorkloadDatastores }},
	{"cluster-bridges", "bridges clusters may use", func(s *appliance.Settings) *[]string { return &s.WorkloadBridges }},
	{"extra-namespaces", "more namespaces clusters are managed in", func(s *appliance.Settings) *[]string { return &s.ExtraClusterNamespaces }},
}

// onOffFlags are the settings that are on or off, by flag. The three that are on unless set are
// pointers.
var onOffFlags = []struct {
	flag, usage string
	field       func(*appliance.Settings) any
}{
	{"proxmox-ha", "keep control-plane VMs on separate nodes through Proxmox VE HA", func(s *appliance.Settings) any { return &s.ProxmoxHA }},
	{"etcd-restore", "restore etcd through the VMs' guest agents (on unless set)", func(s *appliance.Settings) any { return &s.EtcdRestore }},
	{"headlamp-sign-in", "sign those who may download an admin kubeconfig in to Headlamp as cluster-admin (on unless set)", func(s *appliance.Settings) any { return &s.HeadlampSignIn }},
	{"headlamp-actions", "offer Headlamp's Helm app catalog and Prometheus charts (on unless set)", func(s *appliance.Settings) any { return &s.HeadlampActions }},
	{"offer-ha-rules", "offer Proxmox VE's HA rules to those without Sys.Audit", func(s *appliance.Settings) any { return &s.OfferHARules }},
	{"cluster-sys-audit", "give clusters the HA group labels (on unless set)", func(s *appliance.Settings) any { return &s.ClusterSysAudit }},
	{"node-boot-logs", "read nodes' boot logs through their guest agents (on unless set)", func(s *appliance.Settings) any { return &s.NodeBootLogs }},
	{"api-audit-log", "log people's changes in the API server for the activity page (on unless set)", func(s *appliance.Settings) any { return &s.APIAuditLog }},
}

// settingsFlags are the values of settings set's flags.
type settingsFlags struct {
	caFile, zone, vmIDs string
	mtu                 int
	lists               [][]string
	onOff               []bool
}

// edits are the changes the flags that were given make to the saved settings.
func (v *settingsFlags) edits(f *pflag.FlagSet) ([]func(*appliance.Settings), error) {
	edits, err := v.scalarEdits(f)
	if err != nil {
		return nil, err
	}
	for i, l := range listFlags {
		if f.Changed(l.flag) {
			edits = append(edits, func(s *appliance.Settings) { *l.field(s) = v.lists[i] })
		}
	}
	for i, b := range onOffFlags {
		if f.Changed(b.flag) {
			edits = append(edits, func(s *appliance.Settings) {
				switch p := b.field(s).(type) {
				case *bool:
					*p = v.onOff[i]
				case **bool:
					*p = &v.onOff[i]
				}
			})
		}
	}
	return edits, nil
}

func (v *settingsFlags) scalarEdits(f *pflag.FlagSet) ([]func(*appliance.Settings), error) {
	var edits []func(*appliance.Settings)
	if f.Changed("site-ca-file") {
		var pem string
		if v.caFile != "" {
			raw, err := readNamedFile(v.caFile)
			if err != nil {
				return nil, err
			}
			pem = string(raw)
		}
		// The interface derives the bundle from the pasted authority on every save.
		edits = append(edits, func(s *appliance.Settings) { s.SiteCA, s.SiteBundle = pem, "" })
	}
	if f.Changed("time-zone") {
		edits = append(edits, func(s *appliance.Settings) { s.TimeZone = v.zone })
	}
	if f.Changed("mtu") {
		edits = append(edits, func(s *appliance.Settings) { s.MTU = v.mtu })
	}
	if f.Changed("vm-id-range") {
		var r *provisioner.VMIDRange
		if v.vmIDs != "" {
			parsed, err := provisioner.ParseVMIDRange(v.vmIDs)
			if err != nil {
				return nil, fmt.Errorf("--vm-id-range: %w", err)
			}
			r = &parsed
		}
		edits = append(edits, func(s *appliance.Settings) { s.WorkloadVMIDRange = r })
	}
	return edits, nil
}

func (o *applianceOptions) settingsSetCommand() *cobra.Command {
	var passphraseFile string
	var addRoots, noWait bool
	timeout := restoreWait
	v := &settingsFlags{lists: make([][]string, len(listFlags)), onOff: make([]bool, len(onOffFlags))}
	cmd := &cobra.Command{
		Use:   "set",
		Short: "Change management settings and apply them to the management cluster",
		Long: `Change management settings and apply them to the management cluster, as Setup does. A setting left
out keeps its value. --site-ca-file names a PEM file of certificates. An empty file, an empty value or
--vm-id-range "" clears that setting. --vm-id-range is start-end, both included, for the VMs of new
clusters and the VM templates. Lists are comma-separated, and an on-or-off setting is --name=false to
switch it off. The nested settings, such as the identity providers, backup targets, mirrors and proxy, are
changed with "settings get" and "settings apply". The checks are Setup's. A new site CA replaces the nodes of the clusters that inherit
it, a few at a time and inside their upgrade windows. Where the Proxmox VE nodes present a root the site CA lacks,
--add-missing-roots adds it, as Setup's buttons do. A passphrase the appliance requires comes from
--passphrase-file or KUBEHENGE_PASSPHRASE.`,
		Args: noArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			edits, err := v.edits(cmd.Flags())
			if err != nil {
				return err
			}
			if len(edits) == 0 {
				return errNothingToSet
			}
			change := settingsChange{addRoots: addRoots, edits: edits, noWait: noWait, timeout: timeout}
			if change.passphrase, err = secretFrom(passphraseFile, "KUBEHENGE_PASSPHRASE"); err != nil {
				return err
			}
			return o.signedIn(cmd, func(ctx context.Context, s *applianceSession) error { return change.applyAndSay(ctx, cmd, s) })
		},
	}
	f := cmd.Flags()
	f.StringVar(&v.caFile, "site-ca-file", "", "file of PEM certificates every cluster, mirror, backup target and identity provider trusts, empty to clear")
	f.StringVar(&v.zone, "time-zone", "", "IANA time zone schedules use unless they name their own, empty to clear")
	f.StringVar(&v.vmIDs, "vm-id-range", "", "VM IDs of new clusters' VMs and the VM templates, as start-end, empty to clear")
	f.IntVar(&v.mtu, "mtu", 0, "MTU of the management VMs' network interface, 0 for the bridge's")
	for i, l := range listFlags {
		f.StringSliceVar(&v.lists[i], l.flag, nil, l.usage+", empty to clear")
	}
	for i, b := range onOffFlags {
		f.BoolVar(&v.onOff[i], b.flag, false, b.usage)
	}
	f.StringVar(&passphraseFile, "passphrase-file", "", passphraseFileUsage)
	f.BoolVar(&addRoots, "add-missing-roots", false, "add the roots the Proxmox VE nodes present that the site CA lacks, and apply again")
	waitFlags(f, &noWait, &timeout, restoreWait)
	return cmd
}
