package templates

import (
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path"
	"regexp"
	"slices"
	"strings"
)

// rpmRepo is an RPM repository the medium takes packages from.
type rpmRepo struct {
	// id names the repository in the medium's logs and errors.
	id  string
	url string
	// key is the repository's armoured signing key, and fingerprints those it may have. A package's
	// own signature is checked by the build's package manager against it.
	key          string
	fingerprints []string
	// keyName names the key's file in the medium, id when empty.
	keyName string
	// fallback is where the repository moves once its publisher drops url, which is tried when url
	// answers 404.
	fallback string
	// only limits the packages taken from it.
	only []string
	// signedMetadata makes repomd.xml's detached signature, repomd.xml.asc, a requirement.
	signedMetadata bool
}

// rpmPackage is one package of a repository, as its primary metadata names it.
type rpmPackage struct {
	repo                      *rpmRepo
	name, arch                string
	epoch, version, release   string
	href                      string
	sha256                    string
	size                      int64
	provides, requires, files []string
	// raw is the package's element of the primary metadata, which the medium's own metadata repeats.
	raw string
}

func (p *rpmPackage) filename() string { return path.Base(p.href) }

type xmlEntry struct {
	Name string `xml:"name,attr"`
}

type primaryPackage struct {
	Name    string `xml:"name"`
	Arch    string `xml:"arch"`
	Version struct {
		Epoch   string `xml:"epoch,attr"`
		Version string `xml:"ver,attr"`
		Release string `xml:"rel,attr"`
	} `xml:"version"`
	Checksum struct {
		Type string `xml:"type,attr"`
		Sum  string `xml:",chardata"`
	} `xml:"checksum"`
	Size struct {
		Package int64 `xml:"package,attr"`
	} `xml:"size"`
	Location struct {
		Href string `xml:"href,attr"`
	} `xml:"location"`
	Format struct {
		Provides []xmlEntry `xml:"http://linux.duke.edu/metadata/rpm provides>entry"`
		Requires []xmlEntry `xml:"http://linux.duke.edu/metadata/rpm requires>entry"`
		Files    []string   `xml:"file"`
	} `xml:"format"`
	Raw string `xml:",innerxml"`
}

type repomd struct {
	Data []struct {
		Type     string `xml:"type,attr"`
		Checksum struct {
			Type string `xml:"type,attr"`
			Sum  string `xml:",chardata"`
		} `xml:"checksum"`
		Location struct {
			Href string `xml:"href,attr"`
		} `xml:"location"`
	} `xml:"data"`
}

// readRepo reads a repository's package list. It checks repomd.xml's signature when the repository
// signs it, and primary.xml by the checksum repomd.xml gives.
func (s *Sources) readRepo(ctx context.Context, repo *rpmRepo) ([]*rpmPackage, error) {
	base := strings.TrimSuffix(repo.url, "/") + "/"
	md, err := s.get(ctx, base+"repodata/repomd.xml")
	if _, gone := errors.AsType[absentError](err); gone && repo.fallback != "" {
		repo.url, repo.fallback = repo.fallback, ""
		return s.readRepo(ctx, repo)
	}
	if err != nil {
		return nil, fmt.Errorf("repository %s: %w", repo.id, err)
	}
	if repo.signedMetadata {
		sig, err := s.get(ctx, base+"repodata/repomd.xml.asc")
		if err != nil {
			return nil, fmt.Errorf("repository %s: %w", repo.id, err)
		}
		if err = verifyRepomd(repo, md, sig); err != nil {
			return nil, fmt.Errorf("repository %s: %w", repo.id, err)
		}
	}
	var index repomd
	if err = xml.Unmarshal(md, &index); err != nil {
		return nil, fmt.Errorf("repository %s: reading repomd.xml: %w", repo.id, err)
	}
	for _, d := range index.Data {
		if d.Type != "primary" {
			continue
		}
		if d.Checksum.Type != "sha256" {
			return nil, fmt.Errorf("repository %s: its metadata is summed with %s, not sha256", repo.id, d.Checksum.Type)
		}
		// The whole of primary.xml, which an AppStream's is some 20 MB compressed.
		compressed, err := s.getLarge(ctx, base+d.Location.Href)
		if err != nil {
			return nil, fmt.Errorf("repository %s: %w", repo.id, err)
		}
		if got := sha256Hex(compressed); got != strings.TrimSpace(d.Checksum.Sum) {
			return nil, fmt.Errorf("repository %s: primary.xml is %s, repomd.xml says %s", repo.id, got, strings.TrimSpace(d.Checksum.Sum))
		}
		pkgs, err := parsePrimary(repo, compressed)
		if err != nil || len(repo.only) == 0 {
			return pkgs, err
		}
		return slices.DeleteFunc(pkgs, func(p *rpmPackage) bool { return !slices.Contains(repo.only, p.name) }), nil
	}
	return nil, fmt.Errorf("repository %s: repomd.xml lists no primary metadata", repo.id)
}

func verifyRepomd(repo *rpmRepo, data, sig []byte) error {
	var last error
	for _, fp := range repo.fingerprints {
		last = signingKey{name: repo.id, armoured: []byte(repo.key), fingerprint: fp}.verify(data, sig)
		if last == nil {
			return nil
		}
	}
	if last == nil {
		last = errors.New("no key to check it with")
	}
	return fmt.Errorf("repomd.xml: %w", last)
}

func sha256Hex(b []byte) string {
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

func parsePrimary(repo *rpmRepo, compressed []byte) ([]*rpmPackage, error) {
	var in io.Reader = bytes.NewReader(compressed)
	if bytes.HasPrefix(compressed, []byte{0x1f, 0x8b}) {
		z, err := gzip.NewReader(in)
		if err != nil {
			return nil, fmt.Errorf("repository %s: primary.xml: %w", repo.id, err)
		}
		in = z
	}
	dec := xml.NewDecoder(in)
	var out []*rpmPackage
	for {
		tok, err := dec.Token()
		if err == io.EOF {
			return out, nil
		}
		if err != nil {
			return nil, fmt.Errorf("repository %s: primary.xml: %w", repo.id, err)
		}
		start, ok := tok.(xml.StartElement)
		if !ok || start.Name.Local != "package" {
			continue
		}
		var p primaryPackage
		if err = dec.DecodeElement(&p, &start); err != nil {
			return nil, fmt.Errorf("repository %s: primary.xml: %w", repo.id, err)
		}
		if p.Checksum.Type != "sha256" {
			return nil, fmt.Errorf("repository %s: %s is summed with %s, not sha256", repo.id, p.Name, p.Checksum.Type)
		}
		pkg := &rpmPackage{
			repo: repo, name: p.Name, arch: p.Arch,
			epoch: p.Version.Epoch, version: p.Version.Version, release: p.Version.Release,
			href: p.Location.Href, sha256: strings.TrimSpace(p.Checksum.Sum), size: p.Size.Package,
			files: p.Format.Files, raw: p.Raw,
		}
		for _, e := range p.Format.Provides {
			pkg.provides = append(pkg.provides, e.Name)
		}
		for _, e := range p.Format.Requires {
			pkg.requires = append(pkg.requires, e.Name)
		}
		out = append(out, pkg)
	}
}

// getLarge reads an answer that may be as big as a distribution's package list.
func (s *Sources) getLarge(ctx context.Context, address string) ([]byte, error) {
	var data []byte
	err := retryingOn(ctx, s, sourcesAttempts, sourcesFirstWait, func() error {
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, address, http.NoBody)
		if err != nil {
			return fmt.Errorf("GET %s: %w", address, err)
		}
		resp, err := s.HTTP.Do(req)
		if err != nil {
			return passing(ctx, fmt.Errorf("GET %s: %w", address, err))
		}
		defer func() { _ = resp.Body.Close() }()
		if resp.StatusCode != http.StatusOK {
			err = fmt.Errorf("GET %s: %s", address, resp.Status)
			if TransientStatus(resp.StatusCode) {
				err = Transient(err)
			}
			return err
		}
		data, err = io.ReadAll(io.LimitReader(resp.Body, maxMetadataBytes))
		if err != nil {
			return passing(ctx, fmt.Errorf("GET %s: %w", address, err))
		}
		return nil
	})
	return data, err
}

// maxMetadataBytes bounds a repository's package list.
const maxMetadataBytes = 256 << 20

// download writes a package into dir, checked against the checksum its metadata gives, and returns
// its file name.
func (s *Sources) download(ctx context.Context, p *rpmPackage, dir string) error {
	address := strings.TrimSuffix(p.repo.url, "/") + "/" + p.href
	return retryingOn(ctx, s, sourcesAttempts, sourcesFirstWait, func() error {
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, address, http.NoBody)
		if err != nil {
			return fmt.Errorf("GET %s: %w", address, err)
		}
		resp, err := s.HTTP.Do(req)
		if err != nil {
			return passing(ctx, fmt.Errorf("GET %s: %w", address, err))
		}
		defer func() { _ = resp.Body.Close() }()
		if resp.StatusCode != http.StatusOK {
			err = fmt.Errorf("GET %s: %s", address, resp.Status)
			if TransientStatus(resp.StatusCode) {
				err = Transient(err)
			}
			return err
		}
		f, err := os.Create(path.Join(dir, p.filename())) //nolint:gosec // a name from checked metadata, below dir
		if err != nil {
			return fmt.Errorf("writing %s: %w", p.filename(), err)
		}
		h := sha256.New()
		_, err = io.Copy(io.MultiWriter(f, h), resp.Body)
		if cerr := f.Close(); err == nil {
			err = cerr
		}
		if err != nil {
			return passing(ctx, fmt.Errorf("GET %s: %w", address, err))
		}
		if got := hex.EncodeToString(h.Sum(nil)); got != p.sha256 {
			return fmt.Errorf("%s is %s, the repository's metadata says %s", address, got, p.sha256)
		}
		return nil
	})
}

// rpmvercmp compares two version or release strings as rpm does: runs of digits as numbers, runs of
// letters as words, a number newer than a word, ~ older than anything and ^ newer than the end.
func rpmvercmp(a, b string) int {
	for a != "" || b != "" {
		a, b = strings.TrimLeftFunc(a, notAlnumOrMark), strings.TrimLeftFunc(b, notAlnumOrMark)
		switch {
		case strings.HasPrefix(a, "~") || strings.HasPrefix(b, "~"):
			if !strings.HasPrefix(a, "~") {
				return 1
			}
			if !strings.HasPrefix(b, "~") {
				return -1
			}
			a, b = a[1:], b[1:]
			continue
		case strings.HasPrefix(a, "^") || strings.HasPrefix(b, "^"):
			if a == "" {
				return -1
			}
			if b == "" {
				return 1
			}
			if !strings.HasPrefix(a, "^") {
				return 1
			}
			if !strings.HasPrefix(b, "^") {
				return -1
			}
			a, b = a[1:], b[1:]
			continue
		}
		if a == "" || b == "" {
			break
		}
		digits := isDigit(a[0])
		x, rest := run(a, digits)
		y, rest2 := run(b, digits)
		a, b = rest, rest2
		if y == "" {
			if digits {
				return 1
			}
			return -1
		}
		if digits {
			x, y = strings.TrimLeft(x, "0"), strings.TrimLeft(y, "0")
			if len(x) != len(y) {
				return cmpInt(len(x), len(y))
			}
		}
		if c := strings.Compare(x, y); c != 0 {
			return c
		}
	}
	return cmpInt(len(a), len(b))
}

func cmpInt(a, b int) int {
	switch {
	case a < b:
		return -1
	case a > b:
		return 1
	}
	return 0
}

func isDigit(c byte) bool { return c >= '0' && c <= '9' }

func notAlnumOrMark(r rune) bool {
	return !(r >= '0' && r <= '9' || r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r == '~' || r == '^')
}

// run is the leading run of digits, or of letters, of s, and the rest.
func run(s string, digits bool) (string, string) {
	i := 0
	for i < len(s) && (isDigit(s[i]) == digits) && (digits || isLetter(s[i])) {
		i++
	}
	return s[:i], s[i:]
}

func isLetter(c byte) bool { return c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' }

// newer tells whether p is a later build than q of the same package.
func (p *rpmPackage) newer(q *rpmPackage) bool {
	if c := rpmvercmp(or0(p.epoch), or0(q.epoch)); c != 0 {
		return c > 0
	}
	if c := rpmvercmp(p.version, q.version); c != 0 {
		return c > 0
	}
	return rpmvercmp(p.release, q.release) > 0
}

func or0(s string) string {
	if s == "" {
		return "0"
	}
	return s
}

// richOperators are the words of a rich dependency that are not package names.
var richOperators = map[string]bool{"if": true, "else": true, "and": true, "or": true, "unless": true, "with": true, "without": true}

var richWord = regexp.MustCompile(`[^\s()<>=!,]+`)

// capabilityNames are the names a requirement asks for: the name itself, or the names a rich
// dependency such as (a or b) lists, with the versions and operators dropped.
func capabilityNames(req string) []string {
	if !strings.HasPrefix(req, "(") {
		return []string{req}
	}
	var names []string
	for _, w := range richWord.FindAllString(req, -1) {
		if !richOperators[w] && !isDigit(w[0]) {
			names = append(names, w)
		}
	}
	return names
}

// pool is the packages of the repositories a medium is made from.
type pool struct {
	byName    map[string][]*rpmPackage
	providers map[string][]*rpmPackage
}

func newPool(packages []*rpmPackage) *pool {
	p := &pool{byName: map[string][]*rpmPackage{}, providers: map[string][]*rpmPackage{}}
	for _, k := range packages {
		if k.arch != "x86_64" && k.arch != "noarch" {
			continue
		}
		p.byName[k.name] = append(p.byName[k.name], k)
		for _, c := range slices.Concat([]string{k.name}, k.provides, k.files) {
			p.providers[c] = append(p.providers[c], k)
		}
	}
	return p
}

// newest is the newest build of the name, or the pinned one when pins names a version of it.
func (p *pool) newest(name string, pins map[string]string) (*rpmPackage, error) {
	var best *rpmPackage
	for _, k := range p.byName[name] {
		if v, ok := pins[name]; ok && k.version+"-"+k.release != v && k.version != v {
			continue
		}
		if best == nil || k.newer(best) {
			best = k
		}
	}
	if best == nil {
		if v, ok := pins[name]; ok {
			return nil, fmt.Errorf("no package %s %s in the repositories", name, v)
		}
		return nil, fmt.Errorf("no package %s in the repositories", name)
	}
	return best, nil
}

// provider picks the package that satisfies a requirement: the package of that name if there is
// one, otherwise the first provider by name, in its newest build.
func (p *pool) provider(capability string, chosen map[string]*rpmPackage, pins map[string]string) (*rpmPackage, bool) {
	if len(p.byName[capability]) > 0 {
		k, err := p.newest(capability, pins)
		return k, err == nil
	}
	var names []string
	for _, k := range p.providers[capability] {
		if c, ok := chosen[k.name]; ok && c == k {
			return k, true
		}
		names = append(names, k.name)
	}
	if len(names) == 0 {
		return nil, false
	}
	slices.Sort(names)
	k, err := p.newest(names[0], pins)
	return k, err == nil
}

// resolve is the closure of the wanted names, each a package, a file or another capability, over
// what the packages require, one provider for each. It fails for a wanted name nothing provides.
// A requirement nothing provides is not one the build's package manager would find either, apart
// from those of rpm itself, so it fails too. pins gives versions kubelet, kubeadm and kubectl must
// have.
func (p *pool) resolve(wanted []string, pins map[string]string) ([]*rpmPackage, error) {
	chosen := map[string]*rpmPackage{}
	var queue []*rpmPackage
	take := func(k *rpmPackage) {
		if _, ok := chosen[k.name]; !ok {
			chosen[k.name] = k
			queue = append(queue, k)
		}
	}
	for _, w := range wanted {
		k, ok := p.provider(w, chosen, pins)
		if !ok {
			return nil, fmt.Errorf("nothing in the repositories provides %s", w)
		}
		take(k)
	}
	for len(queue) > 0 {
		k := queue[0]
		queue = queue[1:]
		for _, req := range k.requires {
			if strings.HasPrefix(req, "rpmlib(") {
				continue
			}
			names := capabilityNames(req)
			found := false
			for _, n := range names {
				if dep, ok := p.provider(n, chosen, pins); ok {
					take(dep)
					found = true
					if strings.HasPrefix(req, "(") {
						break
					}
				}
			}
			// A rich dependency can hold a condition no package of the medium meets, which is no fault.
			if !found && !strings.HasPrefix(req, "(") {
				return nil, fmt.Errorf("%s needs %s, which nothing in the repositories provides", k.name, req)
			}
		}
	}
	out := make([]*rpmPackage, 0, len(chosen))
	for _, k := range chosen {
		out = append(out, k)
	}
	slices.SortFunc(out, func(a, b *rpmPackage) int { return strings.Compare(a.name, b.name) })
	return out, nil
}

const primaryHeader = `<?xml version="1.0" encoding="UTF-8"?>
<metadata xmlns="http://linux.duke.edu/metadata/common" xmlns:rpm="http://linux.duke.edu/metadata/rpm" packages="%d">
`

var locationElement = regexp.MustCompile(`<location[^>]*/>`)

// mediumPackages is the directory of a repository's packages below its root.
const mediumPackages = "Packages"

// writeRepoMetadata writes the rpm-md metadata of the packages already in root/Packages: a primary
// list made of the packages' own entries, and the repomd.xml that sums it. It leaves out the file
// lists, which only a requirement for a file the primary list does not hold would need.
func writeRepoMetadata(root string, packages []*rpmPackage) error {
	var primary bytes.Buffer
	fmt.Fprintf(&primary, primaryHeader, len(packages))
	for _, p := range packages {
		entry := locationElement.ReplaceAllString(p.raw, `<location href="`+mediumPackages+"/"+p.filename()+`"/>`)
		primary.WriteString("<package type=\"rpm\">" + entry + "</package>\n")
	}
	primary.WriteString("</metadata>\n")
	var zipped bytes.Buffer
	zw := gzip.NewWriter(&zipped)
	if _, err := zw.Write(primary.Bytes()); err != nil {
		return fmt.Errorf("compressing the package list: %w", err)
	}
	if err := zw.Close(); err != nil {
		return fmt.Errorf("compressing the package list: %w", err)
	}
	dir := path.Join(root, "repodata")
	if err := os.MkdirAll(dir, 0o755); err != nil { //nolint:gosec // a staging folder the medium is made from
		return fmt.Errorf("creating %s: %w", dir, err)
	}
	sum, open := sha256Hex(zipped.Bytes()), sha256Hex(primary.Bytes())
	name := "primary.xml.gz"
	if err := os.WriteFile(path.Join(dir, name), zipped.Bytes(), 0o644); err != nil { //nolint:gosec // read by the build's package manager
		return fmt.Errorf("writing %s: %w", name, err)
	}
	md := fmt.Sprintf(`<?xml version="1.0" encoding="UTF-8"?>
<repomd xmlns="http://linux.duke.edu/metadata/repo" xmlns:rpm="http://linux.duke.edu/metadata/rpm">
  <revision>1</revision>
  <data type="primary">
    <checksum type="sha256">%s</checksum>
    <open-checksum type="sha256">%s</open-checksum>
    <location href="repodata/%s"/>
    <size>%d</size>
    <open-size>%d</open-size>
  </data>
</repomd>
`, sum, open, name, zipped.Len(), primary.Len())
	if err := os.WriteFile(path.Join(dir, "repomd.xml"), []byte(md), 0o644); err != nil { //nolint:gosec // as above
		return fmt.Errorf("writing repomd.xml: %w", err)
	}
	return nil
}
