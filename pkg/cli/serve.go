package cli

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"io"
	"math"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode"

	"github.com/spf13/cobra"
	"github.com/spf13/pflag"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/client-go/kubernetes"
	clientgoscheme "k8s.io/client-go/kubernetes/scheme"
	"k8s.io/client-go/rest"
	"k8s.io/client-go/tools/clientcmd"
	clusterv1 "sigs.k8s.io/cluster-api/api/core/v1beta2"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/log"

	"github.com/kubehenge/kubehenge/pkg/acme"
	"github.com/kubehenge/kubehenge/pkg/appliance"
	"github.com/kubehenge/kubehenge/pkg/backupstore"
	"github.com/kubehenge/kubehenge/pkg/provisioner"
	"github.com/kubehenge/kubehenge/pkg/pve"
	"github.com/kubehenge/kubehenge/pkg/release"
	"github.com/kubehenge/kubehenge/pkg/templates"
	"github.com/kubehenge/kubehenge/pkg/ui"
)

const (
	defaultSessionIdleTimeout = 8 * time.Hour
	defaultSessionMaxAge      = 30 * 24 * time.Hour
	// defaultCLISessionMaxAge lets a script signed in once a week keep running.
	defaultCLISessionMaxAge = 7 * 24 * time.Hour
	// releaseChannelTimeout bounds a read of RKE2's and k3s's release channels, which a wizard
	// waits on.
	releaseChannelTimeout = 30 * time.Second
	// interfaceRequestTimeout bounds the interface's own requests. Headlamp's run on.
	interfaceRequestTimeout = 5 * time.Minute
	// shutdownTimeout is how long requests under way may take to finish on shutdown.
	shutdownTimeout = 10 * time.Second
	// jobStopTimeout is how long an interrupted run has to write its state on shutdown. It stays
	// under kubehenge.service's TimeoutStopSec, which stays under the 180 seconds Proxmox VE gives
	// a container to shut down for a migration.
	jobStopTimeout = 150 * time.Second

	readHeaderTimeout = 10 * time.Second
	idleTimeout       = 2 * time.Minute
	maxHeaderBytes    = 64 << 10
	defaultHTTPSPort  = 443
)

// serveOptions are the serve command's flags.
type serveOptions struct {
	s            ui.Server
	a            appliance.Appliance
	updateSpool  string
	releaseIndex string
	listen       string
	httpListen   string
	certFile     string
	keyFile      string
	logs         logOptions
	// stderr takes the logs in place of os.Stderr, for tests that read the bound address.
	stderr io.Writer
	// stdout takes the demo's test key in place of os.Stdout.
	stdout   io.Writer
	demo     bool
	demoTime string
	// listenChanged tells whether --listen was given, which the demo's own default yields to.
	listenChanged bool

	trustedProxies []string

	headlampListen     string
	headlampUpstream   string
	headlampKubeconfig string
}

func newServeCommand(conn *pve.Config) *cobra.Command {
	o := &serveOptions{}
	s, a := &o.s, &o.a
	var useFallbacks func() error
	cmd := &cobra.Command{
		Use:   "serve",
		Short: "Serve Kubehenge's web interface",
		Long: `Serve Kubehenge's web interface.

Users sign in with their Proxmox VE accounts, through any realm. Their privileges on each cluster's
pool decide what they may do. VM.Audit shows a cluster. VM.Allocate creates one (on the workload
pool), scales, upgrades, changes add-ons and deletes. Sys.Modify downloads its admin kubeconfig.
The interface acts in the management cluster with its own kubeconfig.

With --appliance-dir, the management cluster is set up from the interface. Without it, it is the one
in KUBECONFIG. The interface changes only the clusters in --namespace and the namespaces the chart's
interface.extraNamespaces adds. --demo refuses every change but an assistant's, which stays in memory,
and, without --tls-cert, serves plain HTTP on a loopback address only.`,
		Args: noArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			if err := useFallbacks(); err != nil {
				return err
			}
			s.SettingWarnings = sessionTimes(cmd.Flags())
			o.listenChanged = cmd.Flags().Changed("listen")
			o.stdout = cmd.OutOrStdout()
			return o.run(cmd.Context(), conn)
		},
	}
	f := cmd.Flags()
	useFallbacks = proxmoxFlags(f, conn)
	f.StringVar(&o.listen, "listen", ":8443", "address to serve on")
	f.StringVar(&o.httpListen, "http-listen", "", "with --appliance-dir, an address to serve HTTP on, such as :80")
	f.StringVar(&o.certFile, "tls-cert", "", "PEM file with the interface's certificate and intermediates")
	f.StringVar(&o.keyFile, "tls-key", "", "PEM file with the certificate's private key")
	f.StringVar(&s.WorkloadPool, "workload-pool", "kubehenge", "Proxmox VE pool the clusters' own pools nest under")
	f.StringVar(&s.ClassNamespace, "class-namespace", "kubehenge-system", "namespace of Kubehenge's ClusterClasses")
	f.StringVar(&s.Namespace, "namespace", provisioner.InterfaceNamespace,
		"namespace clusters are created in")
	f.DurationVar(&s.SessionIdleTimeout, "session-idle-timeout", defaultSessionIdleTimeout,
		"how long a sign-in lasts unused (env KUBEHENGE_SESSION_IDLE_TIMEOUT)")
	f.DurationVar(&s.SessionMaxAge, "session-max-age", defaultSessionMaxAge,
		"how long a sign-in lasts, however much it is used (env KUBEHENGE_SESSION_MAX_AGE)")
	f.DurationVar(&s.CLISessionMaxAge, "cli-session-max-age", defaultCLISessionMaxAge, "how long a password sign-in by kubehenge login lasts, however active the user")
	f.StringVar(&s.PublicURL, "public-url", os.Getenv("KUBEHENGE_PUBLIC_URL"),
		"address users reach the interface at, such as https://kubehenge.example (env KUBEHENGE_PUBLIC_URL)")
	f.StringSliceVar(&o.trustedProxies, "trusted-proxy", trustedProxiesDefault(),
		"address or CIDR range of a reverse proxy in front of the interface, repeatable (env KUBEHENGE_TRUSTED_PROXIES)")
	f.StringSliceVar(&o.a.HostTimeServers, "time-server", timeServersDefault(),
		"with --appliance-dir, a time server of the Proxmox VE host, repeatable (env KUBEHENGE_TIME_SERVERS)")
	f.StringVar(&o.a.HostProxy, "host-proxy", os.Getenv("KUBEHENGE_HOST_PROXY"),
		"with --appliance-dir, the proxy address of the Proxmox VE host, without credentials (env KUBEHENGE_HOST_PROXY)")
	f.StringVar(&a.Dir, "appliance-dir", "", "run as Kubehenge's appliance, keeping its state in this directory")
	f.StringVar(&a.KeyDir, "key-dir", "", "with --appliance-dir, a directory on a volume that backups leave out, for the keys")
	f.StringVar(&o.headlampListen, "headlamp-listen", "", "address to serve the shared Headlamp on, behind the interface's sign-in, or empty for none")
	f.StringVar(&o.headlampUpstream, "headlamp-upstream", "", "the Headlamp server, such as http://127.0.0.1:4466")
	f.StringVar(&o.headlampKubeconfig, "headlamp-kubeconfig", "", "file the Headlamp server reads its clusters from, written by the interface")
	f.IntVar(&s.ApplianceVMID, "appliance-vmid", applianceVMIDDefault(), "the appliance's guest ID in Proxmox VE (env KUBEHENGE_APPLIANCE_VMID)")
	f.StringVar(&a.Module, "module", "/usr/share/kubehenge/management-cluster", "the management-cluster module the appliance applies")
	f.StringVar(&a.Tofu, "tofu", "/usr/local/bin/tofu", "the OpenTofu binary the appliance runs")
	f.StringVar(&o.updateSpool, "update-spool", defaultUpdateSpool, "the appliance updater's spool, where upgrades are requested")
	f.StringVar(&o.releaseIndex, "release-index", releaseIndexDefault(), "URL of the signed index of Kubehenge's releases (env KUBEHENGE_RELEASE_INDEX)")
	f.BoolVar(&o.demo, "demo", false, "serve sample clusters, with no Proxmox VE or management cluster behind them")
	f.StringVar(&o.demoTime, "demo-time", "", "with --demo, stop the demo's clock at this RFC 3339 time, for screenshots that come out the same every run")
	o.logs.addFlags(f, "log in development mode, naming the code of each line")
	return cmd
}

// demoListen is where the demo serves unless --listen says otherwise: plain HTTP stays on the
// machine it runs on.
const demoListen = "127.0.0.1:8443"

// timeServersDefault is the list KUBEHENGE_TIME_SERVERS holds, split at commas and spaces.
func timeServersDefault() []string {
	return strings.FieldsFunc(os.Getenv("KUBEHENGE_TIME_SERVERS"), func(r rune) bool { return r == ',' || unicode.IsSpace(r) })
}

// trustedProxiesDefault is the list KUBEHENGE_TRUSTED_PROXIES holds, split at commas and spaces.
func trustedProxiesDefault() []string {
	return strings.FieldsFunc(os.Getenv("KUBEHENGE_TRUSTED_PROXIES"), func(r rune) bool { return r == ',' || unicode.IsSpace(r) })
}

func (o *serveOptions) parseTrustedProxies() error {
	proxies, err := ui.ParseTrustedProxies(o.trustedProxies)
	if err != nil {
		return fmt.Errorf("--trusted-proxy: %w", err)
	}
	o.s.TrustedProxies = proxies
	return nil
}

func (o *serveOptions) run(ctx context.Context, conn *pve.Config) error {
	s := &o.s
	if err := o.parseTrustedProxies(); err != nil {
		return err
	}
	if o.demo {
		return o.runDemo(ctx)
	}
	if err := o.checkServeFlags(); err != nil {
		return err
	}
	if o.a.Dir != "" {
		knowTheAppliance(s, o.a.Dir)
	}
	accounts, err := pve.NewAccounts(*conn)
	if err != nil {
		return fmt.Errorf("the Proxmox VE API: %w", err)
	}
	scheme, err := interfaceScheme()
	if err != nil {
		return err
	}
	s.NewKube = func(kubeconfig []byte) (client.Client, error) {
		cfg, cfgErr := clientcmd.RESTConfigFromKubeConfig(kubeconfig)
		if cfgErr != nil {
			return nil, fmt.Errorf("parsing the kubeconfig: %w", cfgErr)
		}
		return newClient(cfg, scheme)
	}
	s.Accounts, s.Assets, s.ProxmoxURL = accounts, ui.Frontend(), conn.URL
	s.NotifyClient = savedProxyClient(o.a.Dir, conn.URL, 0)
	s.PinChecks = &provisioner.ReleaseChecksums{
		HTTP: savedProxyClient(o.a.Dir, conn.URL, pinFetchTimeout), GitHub: pinsSources.github, Raw: pinsSources.raw,
		Mirror: o.savedReleaseMirror,
	}
	s.Releases = &provisioner.ChannelServer{
		HTTP: savedProxyClient(o.a.Dir, conn.URL, releaseChannelTimeout), URLs: provisioner.DefaultChannelURLs, Pins: provisioner.DefaultReleasePins(),
		Store:     &provisioner.PinStore{Reader: s.ManagementReader(), Namespace: s.ClassNamespace},
		Checksums: s.PinChecks,
	}
	sources := templates.DefaultSources(provisioner.DefaultReleasePins().Talos())
	sources.HTTP = savedProxyClient(o.a.Dir, conn.URL, sources.HTTP.Timeout)
	s.TalosReleases = sources.TalosReleases
	s.Signatures = &templates.ReleaseSignatures{Registry: templates.KubernetesRegistry, HTTP: savedProxyClient(o.a.Dir, conn.URL, releaseSignatureTimeout)}
	if s.Log, err = o.logs.slogLogger(o.logOutput()); err != nil {
		return err
	}
	for _, w := range s.SettingWarnings {
		s.Log.Warn(w)
	}
	if err = o.loadCertificate(time.Now()); err != nil {
		return err
	}
	// Without a logger, controller-runtime drops its own messages and says so once.
	logger, err := o.logs.zapLogger()
	if err != nil {
		return err
	}
	setControllerLogger(logger)

	if o.a.Dir == "" {
		cfg, cfgErr := ctrl.GetConfig()
		if cfgErr != nil {
			return fmt.Errorf("the management cluster: %w", cfgErr)
		}
		if s.Kube, err = newClient(cfg, scheme); err != nil {
			return err
		}
		s.NewClientset = func() (kubernetes.Interface, error) { return newClientset(cfg) }
	} else if err = o.setUpAppliance(conn); err != nil {
		return err
	}
	if err = o.setUpHeadlamp(); err != nil {
		return err
	}
	return o.serve(ctx)
}

// sessionTimes sets the session times the environment gives and no flag does. A wrong value keeps
// the default, so it never keeps the interface down, and is returned as a warning.
func sessionTimes(f *pflag.FlagSet) []string {
	var warnings []string
	for _, t := range []struct{ flag, env, def string }{
		{"session-idle-timeout", "KUBEHENGE_SESSION_IDLE_TIMEOUT", "8h"},
		{"session-max-age", "KUBEHENGE_SESSION_MAX_AGE", "30d"},
	} {
		v := os.Getenv(t.env)
		if v == "" || f.Changed(t.flag) {
			continue
		}
		d, ok := sessionTime(strings.TrimSpace(v))
		if !ok || f.Set(t.flag, d.String()) != nil {
			warnings = append(warnings, fmt.Sprintf("%s=%q is not a time above zero, so %s applies. Write hours such as 12h or days such as 30d.", t.env, v, t.def))
		}
	}
	return warnings
}

// sessionTime reads a time above zero, in Go's form such as 12h or in whole days such as 30d.
func sessionTime(v string) (time.Duration, bool) {
	const day = 24 * time.Hour
	if days, ok := strings.CutSuffix(v, "d"); ok {
		n, err := strconv.ParseInt(days, 10, 64)
		if err != nil || n <= 0 || n > int64(math.MaxInt64/day) {
			return 0, false
		}
		return time.Duration(n) * day, true
	}
	d, err := time.ParseDuration(v)
	return d, err == nil && d > 0
}

// checkServeFlags refuses the flags the interface cannot serve with outside the demo.
func (o *serveOptions) checkServeFlags() error {
	if o.certFile == "" || o.keyFile == "" {
		return errors.New("--tls-cert and --tls-key are required: the interface carries Proxmox VE passwords and is served over HTTPS only")
	}
	if err := provisioner.ValidWorkloadPool(o.s.WorkloadPool); err != nil {
		return fmt.Errorf("--workload-pool: %w", err)
	}
	for _, t := range o.a.HostTimeServers {
		if problem := provisioner.TimeServerProblem(t); problem != "" {
			return fmt.Errorf("--time-server: %s", problem)
		}
	}
	if o.httpListen != "" && o.a.Dir == "" {
		return errors.New("--http-listen needs --appliance-dir")
	}
	return nil
}

// runDemo serves the interface over sample clusters held in memory. Nothing it does reaches a
// Proxmox VE host or a cluster: every client behind the interface is the demo's own.
func (o *serveOptions) runDemo(ctx context.Context) error {
	if (o.certFile == "") != (o.keyFile == "") {
		return errors.New("--tls-cert and --tls-key go together")
	}
	if o.certFile == "" {
		if !o.listenChanged {
			o.listen = demoListen
		}
		if !loopback(o.listen) {
			return fmt.Errorf("--listen %s: without --tls-cert the demo serves on a loopback address only, such as %s", o.listen, demoListen)
		}
	}
	if o.headlampListen != "" || o.a.Dir != "" || o.httpListen != "" {
		return errors.New("--demo takes no --headlamp-listen, --http-listen or --appliance-dir")
	}
	var err error
	if o.s.Log, err = o.logs.slogLogger(o.logOutput()); err != nil {
		return err
	}
	clock := time.Now
	if o.demoTime != "" {
		at, parseErr := time.Parse(time.RFC3339, o.demoTime)
		if parseErr != nil {
			return fmt.Errorf("--demo-time: %w", parseErr)
		}
		clock = func() time.Time { return at }
	}
	o.s.Assets = ui.Frontend()
	if o.certFile != "" {
		if err = o.loadCertificate(clock()); err != nil {
			return err
		}
	}
	cleanup, err := ui.SetUpDemo(ctx, &o.s, clock)
	if err != nil {
		return fmt.Errorf("--demo: %w", err)
	}
	defer cleanup()
	if err = o.addDemoAssistant(ctx); err != nil {
		return fmt.Errorf("%s: %w", demoAssistantEnv, err)
	}
	return o.serve(ctx)
}

// demoAssistantEnv names the file of the demo's test assistant.
const demoAssistantEnv = "KUBEHENGE_DEMO_ASSISTANT"

// addDemoAssistant gives the demo the assistant a test asks for and prints its key.
func (o *serveOptions) addDemoAssistant(ctx context.Context) error {
	path := os.Getenv(demoAssistantEnv)
	if path == "" {
		return nil
	}
	raw, err := os.ReadFile(path) //nolint:gosec // the file the person running the command named
	if err != nil {
		return fmt.Errorf("reading the file: %w", err)
	}
	key, err := o.s.AddDemoAssistant(ctx, raw)
	if err != nil {
		return err //nolint:wrapcheck // the caller names the variable
	}
	out := o.stdout
	if out == nil {
		out = os.Stdout
	}
	if _, err = fmt.Fprintln(out, key); err != nil {
		return fmt.Errorf("printing the key: %w", err)
	}
	return nil
}

// loopback tells whether a listen address names a loopback address or localhost.
func loopback(addr string) bool {
	host, _, err := net.SplitHostPort(addr)
	if err != nil {
		return false
	}
	if host == "localhost" {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

func interfaceScheme() (*runtime.Scheme, error) {
	scheme := runtime.NewScheme()
	for _, add := range []func(*runtime.Scheme) error{clientgoscheme.AddToScheme, clusterv1.AddToScheme} {
		if err := add(scheme); err != nil {
			return nil, fmt.Errorf("the interface's scheme: %w", err)
		}
	}
	return scheme, nil
}

// managementKube is a client of the management cluster with the types the CLI reads and writes.
func managementKube(cfg *rest.Config) (client.Client, error) {
	scheme, err := interfaceScheme()
	if err != nil {
		return nil, err
	}
	return newClient(cfg, scheme)
}

func newClient(cfg *rest.Config, scheme *runtime.Scheme) (client.Client, error) {
	cfg = rest.CopyConfig(cfg)
	cfg.WarningHandlerWithContext = ui.WarningHandler{Otherwise: log.NewKubeAPIWarningLogger(log.KubeAPIWarningLoggerOptions{})}
	c, err := client.New(cfg, client.Options{Scheme: scheme})
	if err != nil {
		return nil, fmt.Errorf("a client of the management cluster: %w", err)
	}
	return c, nil
}

// useAccounts lets the appliance ask Proxmox VE through the interface's accounts, as the user.
func useAccounts(a *appliance.Appliance, accounts ui.Accounts) {
	if accounts == nil {
		return
	}
	a.NextID = accounts.NextID
	if reads, ok := accounts.(appliance.NodeReads); ok {
		a.Reads = reads
	}
}

// readProxmoxCA reads the CA the appliance needs, which the management cluster verifies the API with.
func readProxmoxCA(conn *pve.Config) ([]byte, error) {
	if conn.CAFile == "" {
		return nil, errors.New("--proxmox-ca is required in the appliance: the management cluster verifies the Proxmox VE API with it")
	}
	ca, err := os.ReadFile(conn.CAFile)
	if err != nil {
		return nil, fmt.Errorf("--proxmox-ca: %w", err)
	}
	return ca, nil
}

// setUpAppliance makes the interface the appliance's, which sets up the management cluster, builds
// templates and upgrades itself.
func (o *serveOptions) setUpAppliance(conn *pve.Config) error {
	s, a := &o.s, &o.a
	ca, err := readProxmoxCA(conn)
	if err != nil {
		return err
	}
	a.ProxmoxURL, a.ProxmoxCA, a.ProxmoxCAFile, a.ProxmoxInsecure, a.Log, a.Release = conn.URL, string(ca), conn.CAFile, conn.Insecure, s.Log, release.Version
	s.ProxmoxInsecure = conn.Insecure
	if err = a.UseFallbacks(); err != nil {
		return fmt.Errorf("the saved Proxmox VE fallbacks: %w", err)
	}
	a.InterfaceKubeconfig = appliance.InterfaceKubeconfig
	useAccounts(a, s.Accounts)
	a.Talos = &provisioner.ManagementTalos{}
	a.TalosLogs, a.SiteChains = provisioner.DialTalosLogs, a.DialChain
	if err = a.CleanUp(); err != nil {
		return fmt.Errorf("clearing what the last run left: %w", err)
	}
	a.LoadLast()
	if a.Ready() {
		kubeconfig, readErr := os.ReadFile(a.KubeconfigPath())
		if readErr != nil {
			return fmt.Errorf("the management cluster's kubeconfig: %w", readErr)
		}
		if s.Kube, err = s.NewKube(kubeconfig); err != nil {
			return fmt.Errorf("the management cluster the appliance set up: %w", err)
		}
	}
	s.Appliance = a
	// Read when asked: the appliance writes the kubeconfig once it has set the management cluster up.
	s.NewClientset = func() (kubernetes.Interface, error) {
		kubeconfig, readErr := os.ReadFile(a.KubeconfigPath())
		if readErr != nil {
			return nil, fmt.Errorf("the management cluster's kubeconfig: %w", readErr)
		}
		cfg, cfgErr := clientcmd.RESTConfigFromKubeConfig(kubeconfig)
		if cfgErr != nil {
			return nil, fmt.Errorf("parsing the kubeconfig: %w", cfgErr)
		}
		return newClientset(cfg)
	}
	pveConfig := *conn
	setUpTemplates(s, a, pveConfig)
	s.Upgrades = &ui.Upgrades{
		Spool:        appliance.Spool(o.updateSpool),
		Index:        o.releaseIndex,
		HTTP:         savedProxyClient(a.Dir, pveConfig.URL, time.Minute),
		SettingsPath: filepath.Join(a.Dir, "upgrades.json"),
		Now:          time.Now,
		Current:      release.Version,
		Keys:         release.PublicKeys(),
	}
	return nil
}

// setUpTemplates lets the interface build, list and offer templates as the signed-in user.
func setUpTemplates(s *ui.Server, a *appliance.Appliance, pveConfig pve.Config) {
	s.MakeTemplate = func(ctx context.Context, t *pve.Ticket, b templates.Builder, tpl *templates.Template) (int, error) {
		session, connErr := pve.ConnectSession(pveConfig, t)
		if connErr != nil {
			return 0, fmt.Errorf("connecting to Proxmox VE as %s: %w", t.Username, connErr)
		}
		b.Client, b.Sources, b.Proxy = session, templates.DefaultSources(provisioner.DefaultReleasePins().Talos()), savedGuestProxy(a)
		b.Sources.HTTP = savedProxyClient(a.Dir, pveConfig.URL, b.Sources.HTTP.Timeout)
		b.Sources.Outbound = a.OutboundEnv
		if saved := a.SavedSettings(); saved != nil && saved.WorkloadVMIDRange != nil {
			b.FirstVMID, b.LastVMID = int(saved.WorkloadVMIDRange.Start), int(saved.WorkloadVMIDRange.End)
		}
		return b.Create(ctx, tpl)
	}
	s.Sites = func(ctx context.Context, t *pve.Ticket) (*provisioner.Sites, error) {
		return readSites(ctx, pveConfig, t)
	}
	s.OfferTemplates = func(ctx context.Context, kube client.Client, t *pve.Ticket) error {
		session, connErr := pve.ConnectSession(pveConfig, t)
		if connErr != nil {
			return fmt.Errorf("connecting to Proxmox VE as %s: %w", t.Username, connErr)
		}
		return (&provisioner.TemplateVersions{Client: kube, ClassNamespace: s.ClassNamespace, Proxmox: session}).PublishOffered(ctx)
	}
}

// readSites reads where the storages and templates can be used, as the signed-in user.
func readSites(ctx context.Context, conn pve.Config, t *pve.Ticket) (*provisioner.Sites, error) {
	session, err := pve.ConnectSession(conn, t)
	if err != nil {
		return nil, fmt.Errorf("connecting to Proxmox VE as %s: %w", t.Username, err)
	}
	sites, err := (&provisioner.Proxmox{Client: session}).Sites(ctx)
	if err != nil {
		return nil, fmt.Errorf("reading the Proxmox VE sites: %w", err)
	}
	return sites, nil
}

// setUpHeadlamp puts the shared Headlamp behind the interface's sign-in, when asked for.
func (o *serveOptions) setUpHeadlamp() error {
	if o.headlampListen == "" {
		return nil
	}
	if o.headlampUpstream == "" || o.headlampKubeconfig == "" {
		return errors.New("--headlamp-listen needs --headlamp-upstream and --headlamp-kubeconfig")
	}
	up, err := url.Parse(o.headlampUpstream)
	if err != nil || up.Scheme != "http" || up.Host == "" {
		return errors.New("--headlamp-upstream is an http:// address on the loopback interface")
	}
	port, err := listenPort(o.headlampListen)
	if err != nil {
		return fmt.Errorf("--headlamp-listen: %w", err)
	}
	interfacePort, err := listenPort(o.listen)
	if err != nil {
		return fmt.Errorf("--listen: %w", err)
	}
	o.a.HeadlampDir = filepath.Dir(o.headlampKubeconfig)
	o.s.Headlamp = &ui.Headlamp{Upstream: up, Kubeconfig: o.headlampKubeconfig, Port: port, InterfacePort: interfacePort}
	return nil
}

// loadCertificate has the interface serve the certificate of --tls-cert and --tls-key, or the one an
// administrator gave it, which the appliance's directory keeps. Container backups hold that
// directory, so a restore serves the certificate the administrator chose.
func (o *serveOptions) loadCertificate(now time.Time) error {
	o.s.Certificate = ui.NewInterfaceCertificate(o.a.Dir, o.certFile, o.keyFile)
	if _, port, err := net.SplitHostPort(o.headlampListen); err == nil {
		o.s.Certificate.HeadlampPort = port
	}
	if o.a.Dir != "" {
		m := acme.New(o.a.Dir)
		m.Transport = (&appliance.SavedTransport{Dir: o.a.Dir, ProxmoxURL: o.s.ProxmoxURL}).Clone
		m.Log, m.HTTPListening = o.s.Log, o.httpListen != ""
		m.Name = func() string {
			u, err := url.Parse(o.s.PublicAddress())
			if err != nil {
				return ""
			}
			return u.Hostname()
		}
		o.s.Certificate.UseACME(m)
	}
	return o.s.Certificate.Load(now, o.s.Log) //nolint:wrapcheck // the error names the flags already
}

// serve runs the interface and, with it, Headlamp's port until ctx ends or one of them stops.
func (o *serveOptions) serve(ctx context.Context) error {
	s := &o.s
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	var wg sync.WaitGroup
	wg.Go(func() { s.Run(ctx) })
	if o.a.Dir != "" {
		wg.Go(func() { o.a.RenewInterfaceToken(ctx) })
		wg.Go(func() { o.a.KeepAddresses(ctx) })
		wg.Go(func() {
			<-ctx.Done()
			stopping, done := context.WithTimeout(context.WithoutCancel(ctx), jobStopTimeout)
			defer done()
			if err := o.a.Stop(stopping); err != nil {
				s.Log.Error("stopping with a run under way", "error", err)
			}
		})
	}
	servers := o.httpsServers()
	if manager := s.Certificate.ACME(); manager != nil && o.a.Dir != "" {
		wg.Go(func() { manager.Run(ctx) })
		if o.httpListen != "" {
			servers = append(servers, newPlainServer(o.httpListen, manager.HTTPHandler()))
		}
	}
	// Every address is bound before any server runs, so one that cannot be bound is reported and no
	// line claims it is served. The loops above are stopped and waited for as on any other exit.
	listeners, err := o.listenAll(ctx, servers)
	if err != nil {
		// A stop during start-up is a clean stop, also when it cut short the lookup of a name.
		stopped := ctx.Err() != nil
		cancel()
		wg.Wait()
		if stopped {
			return nil
		}
		return fmt.Errorf("serving: %w", err)
	}
	if o.a.Dir != "" {
		// Once the interface listens, so what the announcement draws in is answered.
		wg.Go(func() { o.a.AnnounceAddresses(ctx) })
	}
	wg.Go(func() {
		<-ctx.Done()
		shutdown, done := context.WithTimeout(context.WithoutCancel(ctx), shutdownTimeout)
		defer done()
		for _, srv := range servers {
			_ = srv.Shutdown(shutdown)
		}
	})
	errs := make(chan error, len(servers))
	for i, srv := range servers {
		s.Log.Info("serving", "address", listeners[i].Addr().String())
		if o.servesPlain(srv) {
			go func() { errs <- srv.Serve(listeners[i]) }()
		} else {
			go func() { errs <- srv.ServeTLS(listeners[i], "", "") }()
		}
	}
	// The first to stop takes the others down with it. The process ends when serve returns, so it
	// waits for the servers' shutdown, which lets the requests under way finish, and for the loops
	// that write the appliance's files.
	err = <-errs
	cancel()
	wg.Wait()
	if errors.Is(err, http.ErrServerClosed) {
		return nil
	}
	return fmt.Errorf("serving: %w", err)
}

// listenAll binds each server's address, in order. When one fails it closes those already bound.
func (o *serveOptions) listenAll(ctx context.Context, servers []*http.Server) ([]net.Listener, error) {
	var lc net.ListenConfig
	listeners := make([]net.Listener, 0, len(servers))
	for _, srv := range servers {
		addr := o.address(srv)
		l, err := lc.Listen(ctx, "tcp", addr)
		if err != nil {
			for _, bound := range listeners {
				_ = bound.Close()
			}
			return nil, fmt.Errorf("listening on %s: %w", addr, err)
		}
		listeners = append(listeners, l)
	}
	return listeners, nil
}

// address is where srv listens. An empty address is the scheme's port, as net/http's
// ListenAndServe and ListenAndServeTLS read it, where a bare Listen would pick a random one.
func (o *serveOptions) address(srv *http.Server) string {
	switch {
	case srv.Addr != "":
		return srv.Addr
	case o.servesPlain(srv):
		return ":http"
	default:
		return ":https"
	}
}

// servesPlain tells whether srv answers in plain HTTP: the ACME listener, and every server of a
// demo without --tls-cert.
func (o *serveOptions) servesPlain(srv *http.Server) bool {
	return o.certFile == "" || srv.TLSConfig == nil
}

// logOutput is where the logs go.
func (o *serveOptions) logOutput() io.Writer {
	if o.stderr == nil {
		return os.Stderr
	}
	return o.stderr
}

// httpsServers are the interface's server and, when Headlamp is set up, Headlamp's.
func (o *serveOptions) httpsServers() []*http.Server {
	s := &o.s
	servers := []*http.Server{newServer(o.listen, s.Handler(), interfaceRequestTimeout)}
	if s.Headlamp != nil {
		servers = append(servers, newServer(o.headlampListen, s.HeadlampHandler(), 0))
	}
	if o.certFile == "" {
		return servers
	}
	// Both listeners read the certificate on each handshake, so a change reaches the next connection
	// and no restart.
	for _, srv := range servers {
		srv.TLSConfig.GetCertificate = s.Certificate.GetCertificate
	}
	// Only the interface's listener answers ACME's TLS challenge.
	servers[0].TLSConfig.GetConfigForClient = s.Certificate.ConfigForClient(servers[0].TLSConfig)
	return servers
}

// newServer serves h over HTTPS. A timeout of 0 lets requests run on: a watch or a terminal through
// Headlamp lasts as long as the user keeps it open.
func newServer(addr string, h http.Handler, timeout time.Duration) *http.Server {
	readTimeout := time.Duration(0)
	if timeout != 0 {
		readTimeout = time.Minute
	}
	return &http.Server{
		Addr:              addr,
		Handler:           h,
		TLSConfig:         &tls.Config{MinVersion: tls.VersionTLS12},
		ReadHeaderTimeout: readHeaderTimeout,
		ReadTimeout:       readTimeout,
		WriteTimeout:      timeout,
		IdleTimeout:       idleTimeout,
		MaxHeaderBytes:    maxHeaderBytes,
	}
}

// newPlainServer serves h over plain HTTP, for the answers to ACME's http-01 proof and the redirect
// to https that every other request gets.
func newPlainServer(addr string, h http.Handler) *http.Server {
	return &http.Server{
		Addr: addr, Handler: h,
		ReadHeaderTimeout: readHeaderTimeout, ReadTimeout: readHeaderTimeout, WriteTimeout: readHeaderTimeout,
		IdleTimeout: idleTimeout, MaxHeaderBytes: maxHeaderBytes,
	}
}

// listenPort is the port of a listen address, 443 when it names none.
func listenPort(addr string) (int, error) {
	_, port, err := net.SplitHostPort(addr)
	if err != nil {
		return 0, fmt.Errorf("listen address %q: %w", addr, err)
	}
	if port == "" {
		return defaultHTTPSPort, nil
	}
	n, err := strconv.Atoi(port)
	if err != nil {
		return 0, fmt.Errorf("listen address %q: %w", addr, err)
	}
	return n, nil
}

func applianceVMIDDefault() int {
	id, _ := strconv.Atoi(os.Getenv("KUBEHENGE_APPLIANCE_VMID"))
	return id
}

// knowTheAppliance tells the interface the appliance's MAC and IP addresses, by which it finds its
// guest in Proxmox VE and notices an address its certificate is not for. It also reads the use of
// the disk holding the appliance's state in dir.
func knowTheAppliance(s *ui.Server, dir string) {
	s.DiskUse = func() (uint64, uint64, error) { return backupstore.DiskUse(dir) }
	s.ApplianceMACs, s.OwnAddresses = ownMACs(), ownAddresses
}

// ownAddresses are the addresses of this machine others may reach it at: neither loopback nor
// link-local.
func ownAddresses() []netip.Addr {
	addrs, err := net.InterfaceAddrs()
	if err != nil {
		return nil
	}
	var own []netip.Addr
	for _, a := range addrs {
		if p, err := netip.ParsePrefix(a.String()); err == nil && p.Addr().IsGlobalUnicast() {
			own = append(own, p.Addr().Unmap())
		}
	}
	return own
}

// ownMACs are the MAC addresses of this machine's network interfaces, by which the appliance finds
// its own guest in Proxmox VE.
func ownMACs() []string {
	ifaces, err := net.Interfaces()
	if err != nil {
		return nil
	}
	var macs []string
	for _, i := range ifaces {
		if i.Flags&net.FlagLoopback == 0 && len(i.HardwareAddr) > 0 {
			macs = append(macs, i.HardwareAddr.String())
		}
	}
	return macs
}
