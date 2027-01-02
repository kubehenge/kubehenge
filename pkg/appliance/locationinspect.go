package appliance

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/pem"
	"errors"
	"fmt"
	"net"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/kubehenge/kubehenge/pkg/certfiles"
	"github.com/kubehenge/kubehenge/pkg/provisioner"
	"github.com/kubehenge/kubehenge/pkg/pve"
)

const (
	proxmoxPort          = "8006"
	oldestLocationMajor  = 9
	locationIDLength     = 32
	contentImages        = "images"
	contentISO           = "iso"
	contentImport        = "import"
	usualBridge          = "vmbr0"
	locationProbeTimeout = 10 * time.Second
)

// LocationRequest is what a person or a caller says of a further Proxmox VE. Whatever is left out comes from that Proxmox VE.
type LocationRequest struct {
	ID               string     `json:"id,omitempty"`
	DisplayName      string     `json:"displayName,omitempty"`
	URL              string     `json:"url,omitempty"`
	ClusterURL       string     `json:"clusterURL,omitempty"`
	CACertificate    string     `json:"caCertificate,omitempty"`
	Insecure         bool       `json:"insecure,omitempty"`
	Trusted          bool       `json:"trusted,omitempty"`
	Storages         []string   `json:"storages,omitempty"`
	BootstrapStorage string     `json:"bootstrapStorage,omitempty"`
	Bridges          []string   `json:"bridges,omitempty"`
	Gateway          string     `json:"gateway,omitempty"`
	DNSServers       []string   `json:"dnsServers,omitempty"`
	VMIDRange        *VMIDRange `json:"vmidRange,omitempty"`
}

// LocationSignIn is an administrator's sign-in or API token on a further Proxmox VE, for one run only.
type LocationSignIn struct {
	Token    string `json:"token,omitempty"`
	Username string `json:"username,omitempty"`
	Password string `json:"password,omitempty"`
	Code     string `json:"code,omitempty"`
}

func (s *LocationSignIn) Given() bool { return s.Token != "" || s.Username != "" }

func (s *LocationSignIn) Ticket(ctx context.Context, accounts *pve.Accounts) (*pve.Ticket, error) {
	if s.Token != "" {
		return accounts.TokenUser(ctx, s.Token) //nolint:wrapcheck // Proxmox VE's own words
	}
	ticket, challenge, err := accounts.SignIn(ctx, s.Username, s.Password)
	if err != nil || challenge == nil {
		return ticket, err //nolint:wrapcheck // Proxmox VE's own words
	}
	if s.Code == "" {
		return nil, fmt.Errorf("%s has a second factor: give its code", s.Username)
	}
	return accounts.Answer(ctx, challenge, "totp", s.Code) //nolint:wrapcheck // Proxmox VE's own words
}

// LocationURL completes an address to https://host:port.
func LocationURL(address string) (string, error) {
	if !strings.Contains(address, "://") {
		address = "https://" + address
	}
	u, err := url.Parse(strings.TrimSpace(address))
	if err != nil || u.Scheme != "https" || u.Hostname() == "" {
		return "", fmt.Errorf("%q is no Proxmox VE address, such as https://pve.example.org:8006", address)
	}
	port := u.Port()
	if port == "" {
		port = proxmoxPort
	}
	return "https://" + net.JoinHostPort(strings.ToLower(u.Hostname()), port), nil
}

type LocationCertificate struct {
	Trusted     bool   `json:"trusted"`
	CA          string `json:"ca,omitempty"`
	Fingerprint string `json:"fingerprint,omitempty"`
	Subject     string `json:"subject,omitempty"`
}

// servedChain reads what an address serves without trusting it.
func servedChain(ctx context.Context, address string) ([]*x509.Certificate, string, error) {
	u, err := url.Parse(address)
	if err != nil {
		return nil, "", fmt.Errorf("%q is no address: %w", address, err)
	}
	ctx, cancel := context.WithTimeout(ctx, locationProbeTimeout)
	defer cancel()
	d := &tls.Dialer{Config: &tls.Config{InsecureSkipVerify: true, MinVersion: tls.VersionTLS12}} //nolint:gosec // reads the chain to show it, and sends nothing
	c, err := d.DialContext(ctx, "tcp", u.Host)
	if err != nil {
		return nil, "", fmt.Errorf("the appliance cannot connect to %s: %w", address, err)
	}
	defer func() { _ = c.Close() }()
	conn, ok := c.(*tls.Conn)
	if !ok || len(conn.ConnectionState().PeerCertificates) == 0 {
		return nil, "", fmt.Errorf("%s serves no certificate", address)
	}
	return conn.ConnectionState().PeerCertificates, u.Hostname(), nil
}

// ProbeCertificate says whether the certificate an address serves is trusted, and else which CA to confirm.
func (a *Appliance) ProbeCertificate(ctx context.Context, address string) (*LocationCertificate, error) {
	served, host, err := servedChain(ctx, address)
	if err != nil {
		return nil, err
	}
	intermediates := x509.NewCertPool()
	for _, c := range served[1:] {
		intermediates.AddCert(c)
	}
	system, err := x509.SystemCertPool()
	if err != nil {
		return nil, fmt.Errorf("reading the trusted CAs: %w", err)
	}
	if saved := a.SavedSettings(); saved != nil {
		system.AppendCertsFromPEM([]byte(saved.OutboundCA()))
	}
	if _, err = served[0].Verify(x509.VerifyOptions{DNSName: host, Roots: system, Intermediates: intermediates}); err == nil {
		return &LocationCertificate{Trusted: true}, nil
	}
	anchor := served[0]
	for _, c := range served[1:] {
		if c.IsCA {
			anchor = c
		}
	}
	own := x509.NewCertPool()
	own.AddCert(anchor)
	if _, err = served[0].Verify(x509.VerifyOptions{DNSName: host, Roots: own, Intermediates: intermediates}); err != nil {
		return nil, fmt.Errorf("the certificate of %s cannot be used: %w", address, err)
	}
	return &LocationCertificate{
		CA:          string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: anchor.Raw})),
		Fingerprint: certfiles.Fingerprint(anchor), Subject: anchor.Subject.String(),
	}, nil
}

// LocationHost is what the form's answers are read from.
type LocationHost interface {
	Version(ctx context.Context, t *pve.Ticket) (string, error)
	Status(ctx context.Context, t *pve.Ticket) (pve.ClusterStatus, error)
	AccessNames(ctx context.Context, t *pve.Ticket) (pve.Names, error)
	Storages(ctx context.Context, t *pve.Ticket) ([]pve.Storage, error)
	Nodes(ctx context.Context, t *pve.Ticket) ([]pve.Node, error)
	Bridges(ctx context.Context, t *pve.Ticket, node string) ([]pve.Bridge, error)
	DNS(ctx context.Context, t *pve.Ticket, node string) (pve.NodeDNS, error)
	NextID(ctx context.Context, t *pve.Ticket) (pve.NextID, error)
}

type LocationFound struct {
	Status   pve.ClusterStatus
	Version  string
	Names    pve.Names
	Storages []pve.Storage
	Nodes    []pve.Node
	Bridges  []pve.Bridge
	DNS      []string
	NextID   pve.NextID
}

// InspectLocation reads a further Proxmox VE, refusing one that is too old or has no quorum.
func InspectLocation(ctx context.Context, host LocationHost, t *pve.Ticket) (*LocationFound, error) {
	f := &LocationFound{}
	var err error
	if f.Version, err = host.Version(ctx, t); err != nil {
		return nil, fmt.Errorf("reading the version: %w", err)
	}
	major, _, _ := strings.Cut(f.Version, ".")
	if n, parseErr := strconv.Atoi(major); parseErr != nil || n < oldestLocationMajor {
		return nil, fmt.Errorf("it runs Proxmox VE %s, and %d or newer is needed", f.Version, oldestLocationMajor)
	}
	if f.Status, err = host.Status(ctx, t); err != nil {
		return nil, fmt.Errorf("reading the cluster: %w", err)
	}
	if !f.Status.Quorate {
		return nil, errors.New("its cluster has no quorum")
	}
	if f.Names, err = host.AccessNames(ctx, t); err != nil {
		return nil, fmt.Errorf("reading the pools, roles and users: %w", err)
	}
	if err = f.read(ctx, host, t); err != nil {
		return nil, err
	}
	return f, nil
}

// HoldsKubehenge reports a Proxmox VE that already has the pools, users or roles of a Kubehenge.
func (f *LocationFound) HoldsKubehenge() bool {
	made := (&Settings{}).moduleNames()
	has := func(have map[string]bool, names []string) bool {
		return slices.ContainsFunc(names, func(n string) bool { return have[n] })
	}
	return has(f.Names.Pools, made.pools) || has(f.Names.Users, made.users) || has(f.Names.Roles, made.roles)
}

func (f *LocationFound) read(ctx context.Context, host LocationHost, t *pve.Ticket) error {
	var err error
	if f.Storages, err = host.Storages(ctx, t); err != nil {
		return fmt.Errorf("reading the storages: %w", err)
	}
	if f.Nodes, err = host.Nodes(ctx, t); err != nil {
		return fmt.Errorf("reading the nodes: %w", err)
	}
	for _, n := range f.Nodes {
		if !n.Online {
			continue
		}
		bridges, failed := host.Bridges(ctx, t, n.Node)
		if failed != nil {
			return fmt.Errorf("reading the bridges of %s: %w", n.Node, failed)
		}
		f.Bridges = append(f.Bridges, bridges...)
		if len(f.DNS) == 0 {
			dns, failed := host.DNS(ctx, t, n.Node)
			if failed != nil {
				return fmt.Errorf("reading the DNS servers of %s: %w", n.Node, failed)
			}
			f.DNS = dns.Servers
		}
	}
	f.NextID, err = host.NextID(ctx, t)
	if err != nil && !errors.Is(err, pve.ErrForbidden) {
		return fmt.Errorf("reading the VM ID range: %w", err)
	}
	return nil
}

func (f *LocationFound) storages(content string) []string {
	var out []string
	for i := range f.Storages {
		s := &f.Storages[i]
		if slices.Contains(s.Content, content) && !slices.Contains(out, s.Storage) {
			out = append(out, s.Storage)
		}
	}
	slices.Sort(out)
	return out
}

func (f *LocationFound) bridgeNames() []string {
	var out []string
	for i := range f.Bridges {
		if !slices.Contains(out, f.Bridges[i].Bridge) {
			out = append(out, f.Bridges[i].Bridge)
		}
	}
	slices.Sort(out)
	return out
}

func (f *LocationFound) gateway(bridge string) string {
	for i := range f.Bridges {
		if f.Bridges[i].Bridge == bridge && f.Bridges[i].Gateway != "" {
			return f.Bridges[i].Gateway
		}
	}
	return ""
}

// LocationForm is the one form of adding a Proxmox VE, filled from its own answers.
type LocationForm struct {
	Answers           LocationRequest `json:"answers"`
	Storages          []string        `json:"storages"`
	BootstrapStorages []string        `json:"bootstrapStorages"`
	Bridges           []string        `json:"bridges"`
	Makes             []string        `json:"makes,omitempty"`
	Note              string          `json:"note,omitempty"`
	Handle            string          `json:"handle,omitempty"`
}

var locationID = regexp.MustCompile(`^[a-z0-9-]{2,32}$`)

// ValidLocationID reports a name a further Proxmox VE may have.
func ValidLocationID(id string) bool {
	return locationID.MatchString(id) && id != provisioner.FirstLocation
}

var notInAnID = regexp.MustCompile(`[^a-z0-9-]+`)

// FillLocation answers what the request leaves open wherever the Proxmox VE has one answer.
func FillLocation(f *LocationFound, req *LocationRequest) *LocationForm {
	form := &LocationForm{Answers: *req, Storages: f.storages(contentImages), BootstrapStorages: f.storages(contentISO), Bridges: f.bridgeNames()}
	out := &form.Answers
	if out.ID == "" {
		id := strings.Trim(notInAnID.ReplaceAllString(strings.ToLower(f.Status.Name), "-"), "-")
		out.ID = strings.Trim(id[:min(len(id), locationIDLength)], "-")
	}
	if out.DisplayName == "" {
		out.DisplayName = f.Status.Name
	}
	if len(out.Storages) == 0 {
		out.Storages = form.Storages
	}
	if out.BootstrapStorage == "" {
		out.BootstrapStorage = f.oneBootstrap(form.BootstrapStorages)
	}
	if len(out.Bridges) == 0 {
		if bridge := f.oneBridge(form.Bridges); bridge != "" {
			out.Bridges = []string{bridge}
		}
	}
	if out.Gateway == "" && len(out.Bridges) > 0 {
		out.Gateway = f.gateway(out.Bridges[0])
	}
	if len(out.DNSServers) == 0 {
		out.DNSServers = f.DNS
	}
	if out.VMIDRange == nil {
		r := ChooseVMIDRange(f.NextID, 1)
		out.VMIDRange = &r
	}
	return form
}

func (f *LocationFound) oneBootstrap(offered []string) string {
	if len(offered) == 1 {
		return offered[0]
	}
	shared := slices.DeleteFunc(slices.Clone(offered), func(name string) bool {
		return !slices.ContainsFunc(f.Storages, func(s pve.Storage) bool { return s.Storage == name && s.Shared })
	})
	if len(shared) == 1 {
		return shared[0]
	}
	return ""
}

func (f *LocationFound) oneBridge(offered []string) string {
	if len(offered) == 1 {
		return offered[0]
	}
	routed := slices.DeleteFunc(slices.Clone(offered), func(name string) bool { return f.gateway(name) == "" })
	switch {
	case len(routed) == 1:
		return routed[0]
	case len(routed) == 0 && slices.Contains(offered, usualBridge):
		return usualBridge
	}
	return ""
}

// Open names the first answer only a person can give.
func (form *LocationForm) Open() error {
	a := &form.Answers
	switch {
	case !ValidLocationID(a.ID):
		return errors.New("give the location a name of 2 to 32 characters of a-z, 0-9 and -")
	case len(a.Storages) == 0:
		return errors.New("no storage there holds VM disks")
	case a.BootstrapStorage == "":
		return choose("storage for cloud-init images", form.BootstrapStorages)
	case len(a.Bridges) == 0:
		return choose("bridge", form.Bridges)
	}
	return nil
}

func choose(what string, offered []string) error {
	if len(offered) == 0 {
		return fmt.Errorf("there is no %s there", what)
	}
	return fmt.Errorf("choose the %s: %s", what, strings.Join(offered, ", "))
}

// Apply puts the answers on a record, and places the template builder where a node can hold it.
func (r *LocationRecord) Apply(f *LocationFound, a *LocationRequest) {
	r.Spec.DisplayName, r.Spec.URL, r.Spec.ClusterURL = a.DisplayName, a.URL, a.ClusterURL
	r.Spec.CACertificate, r.Spec.Insecure = a.CACertificate, a.Insecure
	r.Spec.Storages, r.Spec.BootstrapStorage, r.Spec.Bridges = a.Storages, a.BootstrapStorage, a.Bridges
	r.Defaults = LocationDefaults{Gateway: a.Gateway, DNSServers: a.DNSServers, VMIDRange: a.VMIDRange}
	if len(a.Bridges) > 0 {
		r.Defaults.Bridge = a.Bridges[0]
	}
	if r.TemplateBuilder.Enabled {
		r.TemplateBuilder = f.builder(a.Storages)
	}
}

func (f *LocationFound) builder(disks []string) LocationBuilder {
	for _, n := range f.Nodes {
		if !n.Online {
			continue
		}
		on := func(content string, among []string) string {
			for i := range f.Storages {
				s := &f.Storages[i]
				if s.Node == n.Node && slices.Contains(s.Content, content) && (among == nil || slices.Contains(among, s.Storage)) {
					return s.Storage
				}
			}
			return ""
		}
		b := LocationBuilder{Enabled: true, Node: n.Node, Storage: on(contentImages, disks), Import: on(contentImport, nil), ISO: on(contentISO, nil)}
		if b.Storage != "" && b.Import != "" && b.ISO != "" {
			return b
		}
	}
	return LocationBuilder{}
}
