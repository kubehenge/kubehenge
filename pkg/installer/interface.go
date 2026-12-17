package installer

import (
	"cmp"
	"context"
	"crypto/x509"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net"
	"net/netip"
	"os"
	"path/filepath"
	"strings"
	"time"
	"unicode"

	tea "charm.land/bubbletea/v2"
	"charm.land/huh/v2"

	"github.com/kubehenge/kubehenge/pkg/acme"
	"github.com/kubehenge/kubehenge/pkg/certfiles"
)

type NameState int

const (
	NameUnchecked NameState = iota
	NameMatches
	NameElsewhere
	NameMissing
	NameUnknown
)

type NameCheck struct {
	Key   string
	State NameState
	Found []string
}

const certMonth = 30 * 24 * time.Hour

const maxCertFile = 1<<20 + 1

const maxSuggestions = 50

func (s *Session) clock() time.Time {
	if s.Now != nil {
		return s.Now()
	}
	return time.Now()
}

func normaliseName(in string) (string, error) {
	name := strings.ToLower(strings.TrimSpace(in))
	name = strings.TrimPrefix(strings.TrimPrefix(name, "https://"), "http://")
	name = strings.TrimSuffix(name, "/")
	const example = "such as kubehenge.example.org"
	switch {
	case name == "":
		return "", nil
	case strings.IndexFunc(name, unicode.IsSpace) >= 0:
		return "", errors.New("enter the DNS name without spaces, " + example)
	}
	if _, err := netip.ParseAddr(strings.Trim(name, "[]")); err == nil {
		return "", errors.New("enter a DNS name " + example + ", not an IP address")
	}
	switch {
	case strings.Contains(name, "/"):
		return "", errors.New("enter the DNS name without a path, " + example)
	case strings.Contains(name, ":"):
		return "", errors.New("enter the DNS name without a port, " + example)
	case !dnsNameRE.MatchString(name):
		return "", errors.New("enter a DNS name " + example)
	}
	return name, nil
}

func (s *Session) fixedAddresses() []string {
	var out []string
	for _, ip := range []string{s.Cfg.IP, s.Cfg.IP6} {
		if modeOf(ip) != optStatic {
			continue
		}
		if p, err := netip.ParsePrefix(ip); err == nil {
			out = append(out, p.Addr().String())
		} else if a, aerr := netip.ParseAddr(ip); aerr == nil {
			out = append(out, a.String())
		}
	}
	return out
}

func (s *Session) publicHost() string {
	if s.Cfg.Name != "" {
		return s.Cfg.Name
	}
	if fixed := s.fixedAddresses(); len(fixed) > 0 {
		return fixed[0]
	}
	return ""
}

func (s *Session) nameKey() string {
	return s.Cfg.Name + "|" + strings.Join(s.fixedAddresses(), ",")
}

func (s *Session) CheckName(ctx context.Context) {
	res := NameCheck{Key: s.nameKey()}
	name := s.Cfg.Name
	if name == "" || s.Node.LookupHost == nil {
		s.NameCheck = NameCheck{}
		return
	}
	fixed := s.fixedAddresses()
	addrs, err := s.Node.LookupHost(ctx, name)
	var dnsErr *net.DNSError
	switch {
	case errors.As(err, &dnsErr) && dnsErr.IsNotFound, err == nil && len(addrs) == 0:
		res.State = NameMissing
	case err != nil:
		res.State = NameUnknown
	case len(fixed) == 0:
		res.State, res.Found = NameUnknown, addrs
	case anyOf(addrs, fixed):
		res.State = NameMatches
	default:
		res.State, res.Found = NameElsewhere, addrs
	}
	s.NameCheck = res
}

func anyOf(list, want []string) bool {
	for _, a := range list {
		pa, err := netip.ParseAddr(a)
		if err != nil {
			continue
		}
		for _, w := range want {
			if pw, werr := netip.ParseAddr(w); werr == nil && pa.Unmap() == pw.Unmap() {
				return true
			}
		}
	}
	return false
}

func (s *Session) nameState() NameCheck {
	if s.Cfg.Name == "" || s.NameCheck.Key != s.nameKey() {
		return NameCheck{}
	}
	return s.NameCheck
}

func (s *Session) addressSource() string {
	c := &s.Cfg
	switch {
	case c.IP == optNone && c.IP6 == optDHCP:
		return "DHCPv6"
	case c.IP == optNone && c.IP6 == optAuto:
		return "router advertisements"
	}
	return "DHCP"
}

func (s *Session) interfaceText() string {
	fixed := s.fixedAddresses()
	if s.Cfg.Name == "" {
		if len(fixed) > 0 {
			return "https://" + urlHost(fixed[0])
		}
		return "the address comes from " + s.addressSource()
	}
	phrase := "DNS not checked"
	switch st := s.nameState(); st.State {
	case NameMatches:
		phrase = "resolves to the container"
	case NameMissing:
		phrase = "no DNS record"
	case NameElsewhere:
		phrase = "resolves to " + strings.Join(st.Found, ", ")
	case NameUnknown:
		if len(st.Found) > 0 {
			phrase = "resolves to " + strings.Join(st.Found, ", ") + ", the container's address is not fixed"
		}
	case NameUnchecked:
	}
	return "https://" + s.Cfg.Name + " (" + phrase + ")"
}

func (s *Session) certText() string {
	if a := s.Cfg.ACME; a.Directory != "" {
		return "from " + acmeServer(a.Directory) + " by ACME, " + cmp.Or(a.Proof, acme.ProofTLSALPN)
	}
	if s.Cfg.CertFile == "" {
		return "made here, signed by the Proxmox VE CA"
	}
	if s.Own == nil || s.Own.Leaf == nil {
		return "files of your own"
	}
	leaf := s.Own.Leaf
	return fmt.Sprintf("%s, issued by %s, until %s", certLabel(leaf), issuerName(leaf), leaf.NotAfter.UTC().Format(time.DateOnly))
}

func certLabel(c *x509.Certificate) string {
	switch {
	case c.Subject.CommonName != "":
		return c.Subject.CommonName
	case len(c.DNSNames) > 0:
		return c.DNSNames[0]
	}
	return c.Subject.String()
}

func issuerName(c *x509.Certificate) string {
	if c.Issuer.CommonName != "" {
		return c.Issuer.CommonName
	}
	return c.Issuer.String()
}

func (s *Session) companyCA() bool {
	if s.CA == nil {
		return false
	}
	switch s.CA.Kind {
	case CASystem, CAServed, CAGiven:
		return true
	case CACluster, CAInsecure:
	}
	return false
}

func (s *Session) madeNote() string {
	if s.companyCA() {
		return "Browsers warn until they trust the Proxmox VE CA. Files from " + s.CA.Subject + ", which signed this node's API certificate, avoid the warning"
	}
	return "Browsers warn until they trust the Proxmox VE CA, as for this node's own interface"
}

func (s *Session) interfaceCautions() []string {
	var out []string
	st := s.nameState()
	fixed := strings.Join(s.fixedAddresses(), " or ")
	target := "the appliance's address, which " + s.addressSource() + " gives,"
	if fixed != "" {
		target = fixed
	}
	switch st.State {
	case NameMissing:
		out = append(out, fmt.Sprintf("%s has no DNS record. Point it at %s in your DNS", s.Cfg.Name, target))
	case NameElsewhere:
		out = append(out, fmt.Sprintf("%s resolves to %s, not %s. Point it at %s in your DNS", s.Cfg.Name, strings.Join(st.Found, ", "), fixed, fixed))
	case NameUnchecked, NameMatches, NameUnknown:
	}
	if s.Cfg.CertFile == "" && s.Cfg.ACME.Directory == "" && s.companyCA() {
		out = append(out, s.madeNote())
	}
	out = append(out, s.acmeCautions()...)
	if b := s.Own; s.Cfg.CertFile != "" && b != nil && b.Leaf != nil {
		if end := b.Leaf.NotAfter; end.Before(s.clock().Add(certMonth)) {
			out = append(out, "The certificate ends on "+end.UTC().Format(time.DateOnly)+". Renew it before then")
		}
		if b.Incomplete {
			out = append(out, "The certificate chain lacks "+b.MissingIssuer+". Add the file that holds it to Certificate")
		}
	}
	return out
}

func (s *Session) AllCautions() []string {
	return append(append([]string(nil), s.Cautions...), s.interfaceCautions()...)
}

type PassphraseError struct {
	File  string
	Given bool
}

func (e *PassphraseError) Error() string { return e.User().Error() }

func (e *PassphraseError) User() error {
	if e.Given {
		return settingErr(settingCert, "the passphrase does not open "+e.File, "Put the right one on the first line of the file --cert-passphrase-file names")
	}
	return settingErr(settingCert, e.File+" is encrypted", "Give its passphrase in a file with --cert-passphrase-file <file>")
}

func plainCertErr(err error) error {
	if pe, ok := errors.AsType[*PassphraseError](err); ok {
		return pe.User()
	}
	return err
}

func (c *Config) ownFiles() []string {
	files := splitList(c.CertFile)
	if c.KeyFile != "" {
		files = append(files, c.KeyFile)
	}
	return files
}

func (c *Config) passphraseText() (string, error) {
	if c.passphrase != "" || c.CertPassphraseFile == "" {
		return c.passphrase, nil
	}
	data, err := readCertFile(c.CertPassphraseFile)
	if err != nil {
		return "", err
	}
	line, _, _ := strings.Cut(string(data), "\n")
	return strings.TrimSuffix(line, "\r"), nil
}

func readCertFile(path string) ([]byte, error) {
	info, err := os.Stat(path)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		return nil, settingErr(settingCert, path+" does not exist. Give the path of an existing file", "")
	case err != nil:
		return nil, settingErr(settingCert, path+" cannot be read", "")
	case info.IsDir():
		return nil, settingErr(settingCert, path+" is a directory, not a file", "")
	}
	f, err := os.Open(path) //nolint:gosec // the path is the one the user named.
	if err != nil {
		return nil, settingErr(settingCert, path+" cannot be read", "")
	}
	defer func() { _ = f.Close() }()
	data, err := io.ReadAll(io.LimitReader(f, maxCertFile))
	if err != nil {
		return nil, settingErr(settingCert, path+" cannot be read", "")
	}
	return data, nil
}

func (n *Node) readOwn(c *Config, now time.Time) (*certfiles.Bundle, error) {
	paths := c.ownFiles()
	files := make([]certfiles.File, 0, len(paths))
	for _, p := range paths {
		data, err := readCertFile(p)
		if err != nil {
			return nil, err
		}
		files = append(files, certfiles.File{Name: p, Data: data})
	}
	pass, err := c.passphraseText()
	if err != nil {
		return nil, err
	}
	var roots *x509.CertPool
	if data, rerr := n.readFile(systemCA); rerr == nil {
		roots = poolOf(data)
	}
	b, err := certfiles.Read(files, pass, roots, now)
	switch {
	case errors.Is(err, certfiles.ErrPassphrase):
		file, _ := strings.CutSuffix(err.Error(), ": "+certfiles.ErrPassphrase.Error())
		return nil, &PassphraseError{File: file, Given: pass != ""}
	case err != nil:
		return nil, settingErr(settingCert, err.Error(), "")
	}
	return b, nil
}

func OwnCertificate(b *certfiles.Bundle, host string, now time.Time) (*Certificate, error) {
	leaf := b.Leaf
	label := certLabel(leaf)
	if leaf.NotAfter.Before(now.Add(certMinValidity)) {
		return nil, settingErr(settingCert, "the certificate for "+label+" ends on "+leaf.NotAfter.UTC().Format(time.DateOnly), "Give one valid for at least another day")
	}
	if host != "" {
		if err := leaf.VerifyHostname(host); err != nil {
			dns, ips := certNames(leaf)
			names := strings.Join(append(dns, ips...), ", ")
			if names == "" {
				names = "no name"
			}
			return nil, settingErr(settingCert, fmt.Sprintf("the certificate for %s is not valid for %s. It covers %s", label, host, names),
				"Give one that covers it, or change the DNS name")
		}
	}
	return &Certificate{CertPEM: b.CertPEM, KeyPEM: b.KeyPEM, Fingerprint: fingerprint(leaf), NotAfter: leaf.NotAfter}, nil
}

func (s *Session) CheckCertificate() error {
	s.Own = nil
	if s.Cfg.CertFile == "" {
		return nil
	}
	b, err := s.Node.readOwn(&s.Cfg, s.clock())
	if err != nil {
		return err
	}
	if _, err = OwnCertificate(b, s.publicHost(), s.clock()); err != nil {
		return err
	}
	s.Own = b
	return nil
}

// completeCertPaths offers completions for the files typed so far. It runs on the update loop,
// since huh runs a SuggestionsFunc on a goroutine of its own while the input writes the same string.
func (m *Model) completeCertPaths() {
	if m.a.certInput == nil || m.a.certPaths == m.a.completed {
		return
	}
	m.a.completed = m.a.certPaths
	m.a.certInput.Suggestions(completePaths(m.a.certPaths))
}

func completePaths(value string) []string {
	last := value
	if _, after, found := strings.CutLast(value, ","); found {
		last = strings.TrimLeft(after, " ")
	}
	if last == "" {
		return nil
	}
	head := value[:len(value)-len(last)]
	dir, base := filepath.Split(last)
	read := dir
	if read == "" {
		read = "."
	}
	entries, err := os.ReadDir(read)
	if err != nil {
		return nil
	}
	var out []string
	for _, e := range entries {
		name := e.Name()
		if !strings.HasPrefix(name, base) || strings.HasPrefix(name, ".") && !strings.HasPrefix(base, ".") {
			continue
		}
		if e.IsDir() {
			name += string(filepath.Separator)
		}
		out = append(out, head+dir+name)
		if len(out) == maxSuggestions {
			break
		}
	}
	return out
}

const (
	certStepChoice = iota
	certStepFiles
	certStepPassphrase
	certStepACME
	certStepACMEMore
)

var certStepBack = map[int]int{
	certStepFiles: certStepChoice, certStepPassphrase: certStepFiles, certStepACME: certStepChoice, certStepACMEMore: certStepACME,
}

const (
	certMade  = "made"
	certFiles = "files"
	certACME  = "acme"
)

func nameSetting() *setting {
	return &setting{
		label:   "DNS name",
		applies: always,
		open:    func(m *Model) bool { return !m.S.Cfg.Yes && !m.S.Cfg.DryRun },
		value:   func(m *Model) string { return orNone(m.S.Cfg.Name) },
		fields: func(m *Model) []huh.Field {
			m.a.name = m.S.Cfg.Name
			hint := "the address DHCP gives"
			if fixed := m.S.fixedAddresses(); len(fixed) > 0 {
				hint = "https://" + urlHost(fixed[0])
			}
			return []huh.Field{input("DNS name of the interface", &m.a.name, "empty: "+hint, func(s string) error {
				_, err := normaliseName(s)
				return err
			})}
		},
		apply: func(m *Model) tea.Cmd {
			m.S.Cfg.Name, _ = normaliseName(m.a.name)
			return nil
		},
	}
}

func certSetting() *setting {
	return &setting{
		label:   "Certificate",
		applies: always,
		open:    func(m *Model) bool { return !m.S.Cfg.Yes && !m.S.Cfg.DryRun },
		value:   func(m *Model) string { return m.S.certText() },
		fields:  certFields,
		apply:   certApply,
	}
}

func certFields(m *Model) []huh.Field {
	switch m.a.certStep {
	case certStepFiles:
		if files := m.S.Cfg.ownFiles(); len(files) > 0 {
			m.a.certPaths = strings.Join(files, ",")
		}
		m.a.certInput = input("Certificate files", &m.a.certPaths, "files, comma-separated, such as cert.pem,key.pem", func(s string) error {
			if len(splitList(s)) == 0 {
				return errors.New("enter one or more files, comma-separated")
			}
			return nil
		})
		m.a.completed = "\x00"
		m.completeCertPaths()
		return []huh.Field{m.a.certInput}
	case certStepPassphrase:
		return []huh.Field{input("Passphrase for "+filepath.Base(m.a.certFile), &m.a.passphrase, "", func(s string) error {
			if s == "" {
				return errors.New("enter the passphrase")
			}
			return nil
		}).EchoMode(huh.EchoModePassword)}
	case certStepACME:
		return acmeFields(m)
	case certStepACMEMore:
		return acmeMoreFields(m)
	}
	switch {
	case m.S.Cfg.CertFile != "":
		m.a.certChoice = certFiles
	case m.S.Cfg.ACME.Directory != "":
		m.a.certChoice = certACME
	case m.a.certChoice != certMade:
		m.a.certChoice = certMade
		if m.S.companyCA() {
			m.a.certChoice = certFiles
		}
	}
	sel := choose("Certificate", &m.a.certChoice,
		huh.NewOption("Made here, signed by the Proxmox VE CA", certMade), huh.NewOption("Files of your own", certFiles),
		huh.NewOption("ACME, such as Let's Encrypt", certACME))
	// The note wraps over two lines, which the select's own height does not count.
	return []huh.Field{sel.Description(m.S.madeNote()).Height(certNoteRows)}
}

func certApply(m *Model) tea.Cmd {
	c := &m.S.Cfg
	switch m.a.certStep {
	case certStepFiles:
		c.CertFile, c.KeyFile = strings.Join(splitList(m.a.certPaths), ","), ""
		c.passphrase = ""
	case certStepPassphrase:
		c.passphrase, m.a.passphrase = m.a.passphrase, ""
	case certStepACME, certStepACMEMore:
		return acmeApply(m)
	default:
		if m.a.certChoice != certACME {
			c.ACME = acme.Files{}
		}
		if m.a.certChoice != certFiles {
			c.CertFile, c.KeyFile, c.passphrase = "", "", ""
			m.S.Own = nil
		}
		switch m.a.certChoice {
		case certFiles:
			m.a.certStep = certStepFiles
		case certACME:
			m.a.certStep = certStepACME
		default:
			return nil
		}
		return m.askCertAgain()
	}
	err := m.S.CheckCertificate()
	if pe, ok := errors.AsType[*PassphraseError](err); ok {
		c.passphrase = ""
		m.a.certStep, m.a.certFile = certStepPassphrase, pe.File
		if pe.Given {
			m.note = "The passphrase does not open " + filepath.Base(pe.File)
		}
		return m.askCertAgain()
	}
	if err != nil {
		c.CertFile, c.KeyFile = "", ""
		m.a.certStep = certStepFiles
		m.note = upperFirst(neutral(err.Error()))
		return m.askCertAgain()
	}
	m.a.certStep = certStepChoice
	if d := m.S.Own.Dropped; len(d) > 0 {
		m.note = droppedNote(d)
	}
	return nil
}

func droppedNote(dropped []string) string {
	return "Left out, since the chain does not use them: " + strings.Join(dropped, " and ")
}

func (m *Model) askCertAgain() tea.Cmd {
	m.answered[settingCert] = false
	return m.open(settingCert)
}

func upperFirst(s string) string {
	r := []rune(s)
	first, _, _ := strings.Cut(s, " ")
	if len(r) > 0 && !strings.ContainsAny(first, `./\`) {
		r[0] = unicode.ToUpper(r[0])
	}
	return string(r)
}
