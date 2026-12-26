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
	"maps"
	"net/http"
	"os"
	"path"
	"regexp"
	"slices"
	"strings"

	"github.com/klauspost/compress/zstd"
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
	// filelists is where the repository's file lists are and filelistsSum their checksum, which
	// readRepo takes from the repomd.xml it checked.
	filelists, filelistsSum string
	// primary is where the repository's package list is and primarySum its checksum.
	primary, primarySum string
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
	// readRepo leaves it empty, and stageEntries fills it for the packages the medium takes.
	raw string
}

func (p *rpmPackage) filename() string { return path.Base(p.href) }

type xmlEntry struct {
	Name string `xml:"name,attr"`
}

// sha256Type is the checksum type of repository metadata and packages the medium accepts.
const sha256Type = "sha256"

type xmlVersion struct {
	Epoch   string `xml:"epoch,attr"`
	Version string `xml:"ver,attr"`
	Release string `xml:"rel,attr"`
}

type xmlChecksum struct {
	Type string `xml:"type,attr"`
	Sum  string `xml:",chardata"`
}

type xmlSize struct {
	Package int64 `xml:"package,attr"`
}

type xmlLocation struct {
	Href string `xml:"href,attr"`
}

type xmlFormat struct {
	Provides []xmlEntry `xml:"http://linux.duke.edu/metadata/rpm provides>entry"`
	Requires []xmlEntry `xml:"http://linux.duke.edu/metadata/rpm requires>entry"`
	Files    []string   `xml:"file"`
}

type primaryPackage struct {
	Name     string      `xml:"name"`
	Arch     string      `xml:"arch"`
	Version  xmlVersion  `xml:"version"`
	Checksum xmlChecksum `xml:"checksum"`
	Size     xmlSize     `xml:"size"`
	Location xmlLocation `xml:"location"`
	Format   xmlFormat   `xml:"format"`
	Raw      string      `xml:",innerxml"`
}

type repomdData struct {
	Type     string      `xml:"type,attr"`
	Checksum xmlChecksum `xml:"checksum"`
	Location xmlLocation `xml:"location"`
}

type repomd struct {
	Data []repomdData `xml:"data"`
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
		sig, serr := s.get(ctx, base+"repodata/repomd.xml.asc")
		if serr != nil {
			return nil, fmt.Errorf("repository %s: %w", repo.id, serr)
		}
		if err = verifyRepomd(repo, md, sig); err != nil {
			return nil, fmt.Errorf("repository %s: %w", repo.id, err)
		}
	}
	var index repomd
	if err = xml.Unmarshal(md, &index); err != nil {
		return nil, fmt.Errorf("repository %s: reading repomd.xml: %w", repo.id, err)
	}
	if err = noteFilelists(repo, index.Data); err != nil {
		return nil, err
	}
	i := slices.IndexFunc(index.Data, func(d repomdData) bool { return d.Type == "primary" })
	if i < 0 {
		return nil, fmt.Errorf("repository %s: repomd.xml lists no primary metadata", repo.id)
	}
	d := index.Data[i]
	if d.Checksum.Type != sha256Type {
		return nil, fmt.Errorf("repository %s: its metadata is summed with %s, not sha256", repo.id, d.Checksum.Type)
	}
	repo.primary, repo.primarySum = d.Location.Href, strings.TrimSpace(d.Checksum.Sum)
	compressed, err := s.readPrimary(ctx, repo)
	if err != nil {
		return nil, err
	}
	pkgs, err := parsePrimary(repo, compressed, nil)
	if err != nil || len(repo.only) == 0 {
		return pkgs, err
	}
	return slices.DeleteFunc(pkgs, func(p *rpmPackage) bool { return !slices.Contains(repo.only, p.name) }), nil
}

// readPrimary reads the whole of primary.xml, which an AppStream's is some 20 MB compressed, checked
// by the checksum repomd.xml gives.
func (s *Sources) readPrimary(ctx context.Context, repo *rpmRepo) ([]byte, error) {
	compressed, err := s.getLarge(ctx, strings.TrimSuffix(repo.url, "/")+"/"+repo.primary)
	if err != nil {
		return nil, fmt.Errorf("repository %s: %w", repo.id, err)
	}
	if got := sha256Hex(compressed); got != repo.primarySum {
		return nil, fmt.Errorf("repository %s: primary.xml is %s, repomd.xml says %s", repo.id, got, repo.primarySum)
	}
	return compressed, nil
}

// stageEntries fills the raw entry of each package from its repository's primary list, read again
// because holding every package's entry through the resolution costs far more than the few taken.
func (s *Sources) stageEntries(ctx context.Context, packages []*rpmPackage) error {
	byRepo := map[*rpmRepo]map[string]*rpmPackage{}
	for _, p := range packages {
		if byRepo[p.repo] == nil {
			byRepo[p.repo] = map[string]*rpmPackage{}
		}
		byRepo[p.repo][p.sha256] = p
	}
	for repo, wanted := range byRepo {
		compressed, err := s.readPrimary(ctx, repo)
		if err != nil {
			return err
		}
		keep := make(map[string]bool, len(wanted))
		for sum := range wanted {
			keep[sum] = true
		}
		entries, err := parsePrimary(repo, compressed, keep)
		if err != nil {
			return err
		}
		for _, e := range entries {
			if p, ok := wanted[e.sha256]; ok {
				p.raw = e.raw
			}
		}
	}
	return nil
}

// noteFilelists keeps where the repository's file lists are and the checksum they must have.
func noteFilelists(repo *rpmRepo, data []repomdData) error {
	for _, d := range data {
		if d.Type != "filelists" {
			continue
		}
		if d.Checksum.Type != sha256Type {
			return fmt.Errorf("repository %s: its file lists are summed with %s, not sha256", repo.id, d.Checksum.Type)
		}
		repo.filelists, repo.filelistsSum = d.Location.Href, strings.TrimSpace(d.Checksum.Sum)
	}
	if repo.filelists == "" {
		return fmt.Errorf("repository %s: repomd.xml lists no file lists, which a requirement for a file needs", repo.id)
	}
	return nil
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

// uncompressed reads repository metadata as gzip, zstd, which Fedora's EPEL serves, or plain.
func uncompressed(b []byte) (io.Reader, error) {
	switch {
	case bytes.HasPrefix(b, []byte{0x1f, 0x8b}):
		z, err := gzip.NewReader(bytes.NewReader(b))
		if err != nil {
			return nil, fmt.Errorf("gzip: %w", err)
		}
		return z, nil
	case bytes.HasPrefix(b, []byte{0x28, 0xb5, 0x2f, 0xfd}):
		z, err := zstd.NewReader(bytes.NewReader(b), zstd.WithDecoderConcurrency(1))
		if err != nil {
			return nil, fmt.Errorf("zstd: %w", err)
		}
		return z.IOReadCloser(), nil
	}
	return bytes.NewReader(b), nil
}

// parsePrimary reads a primary list. A package's raw entry is kept only when its checksum is in keep.
func parsePrimary(repo *rpmRepo, compressed []byte, keep map[string]bool) ([]*rpmPackage, error) {
	in, err := uncompressed(compressed)
	if err != nil {
		return nil, fmt.Errorf("repository %s: primary.xml: %w", repo.id, err)
	}
	dec := xml.NewDecoder(in)
	var out []*rpmPackage
	for {
		tok, err := dec.Token()
		if errors.Is(err, io.EOF) {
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
		if p.Checksum.Type != sha256Type {
			return nil, fmt.Errorf("repository %s: %s is summed with %s, not sha256", repo.id, p.Name, p.Checksum.Type)
		}
		pkg := p.rpm(repo)
		if keep[pkg.sha256] {
			pkg.raw = p.Raw
		}
		out = append(out, pkg)
	}
}

func (p *primaryPackage) rpm(repo *rpmRepo) *rpmPackage {
	pkg := &rpmPackage{
		repo: repo, name: p.Name, arch: p.Arch,
		epoch: p.Version.Epoch, version: p.Version.Version, release: p.Version.Release,
		href: p.Location.Href, sha256: strings.TrimSpace(p.Checksum.Sum), size: p.Size.Package,
		files: p.Format.Files,
	}
	for _, e := range p.Format.Provides {
		if !kernelInternal(e.Name) {
			pkg.provides = append(pkg.provides, e.Name)
		}
	}
	for _, e := range p.Format.Requires {
		pkg.requires = append(pkg.requires, e.Name)
	}
	return pkg
}

// kernelInternal tells a kernel's own symbols and hardware aliases, millions in a distribution that
// keeps every kernel, which only third-party driver packages require.
func kernelInternal(capability string) bool {
	return strings.HasPrefix(capability, "kernel(") || strings.HasPrefix(capability, "modalias(")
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

// download writes a package from the start of dst, checked against the checksum and the size its
// metadata gives. The size matters because the medium has room for no other.
func (s *Sources) download(ctx context.Context, p *rpmPackage, dst io.WriterAt) error {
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
		h := sha256.New()
		n, err := io.Copy(io.MultiWriter(io.NewOffsetWriter(dst, 0), h), resp.Body)
		if err != nil {
			return passing(ctx, fmt.Errorf("GET %s: %w", address, err))
		}
		if n != p.size {
			return fmt.Errorf("%s is %d bytes, the repository's metadata says %d", address, n, p.size)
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
		if c, ok := markCmp(&a, &b); ok {
			if c != 0 {
				return c
			}
			continue
		}
		if a == "" || b == "" {
			break
		}
		var c int
		if c, a, b = segmentCmp(a, b); c != 0 {
			return c
		}
	}
	return cmpInt(len(a), len(b))
}

// segmentCmp compares the leading run of digits, or of letters, of a and b, and returns what is
// left of each.
func segmentCmp(a, b string) (int, string, string) {
	digits := isDigit(a[0])
	x, restA := run(a, digits)
	y, restB := run(b, digits)
	if y == "" {
		if digits {
			return 1, restA, restB
		}
		return -1, restA, restB
	}
	if digits {
		x, y = strings.TrimLeft(x, "0"), strings.TrimLeft(y, "0")
		if len(x) != len(y) {
			return cmpInt(len(x), len(y)), restA, restB
		}
	}
	return strings.Compare(x, y), restA, restB
}

// markCmp compares the ~ and ^ marks at the start of a and b, which sort before and after the
// rest. ok says a mark decided or was passed over, and then a and b begin after it.
func markCmp(a, b *string) (int, bool) {
	switch {
	case strings.HasPrefix(*a, "~") || strings.HasPrefix(*b, "~"):
		if !strings.HasPrefix(*a, "~") {
			return 1, true
		}
		if !strings.HasPrefix(*b, "~") {
			return -1, true
		}
	case strings.HasPrefix(*a, "^") || strings.HasPrefix(*b, "^"):
		if *a == "" {
			return -1, true
		}
		if *b == "" {
			return 1, true
		}
		if !strings.HasPrefix(*a, "^") {
			return 1, true
		}
		if !strings.HasPrefix(*b, "^") {
			return -1, true
		}
	default:
		return 0, false
	}
	*a, *b = (*a)[1:], (*b)[1:]
	return 0, true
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
	return (r < '0' || r > '9') && (r < 'a' || r > 'z') && (r < 'A' || r > 'Z') && r != '~' && r != '^'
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

// A word may end in a bracketed argument, as python3.12dist(urllib3) does, which is part of its name.
var richWord = regexp.MustCompile(`[^\s()<>=!,]+(?:\([^\s()]*\))?`)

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
		if !strings.HasPrefix(k.arch, "x86_64") && k.arch != "noarch" {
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
			// A rich dependency can hold a condition no package of the medium meets, which is no fault.
			if !p.satisfy(req, chosen, pins, take) && !strings.HasPrefix(req, "(") {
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

// satisfy takes a provider of the requirement, of each of its names unless it is a rich dependency,
// and says whether there was one.
func (p *pool) satisfy(req string, chosen map[string]*rpmPackage, pins map[string]string, take func(*rpmPackage)) bool {
	found := false
	for _, n := range capabilityNames(req) {
		if dep, ok := p.provider(n, chosen, pins); ok {
			take(dep)
			found = true
			if strings.HasPrefix(req, "(") {
				break
			}
		}
	}
	return found
}

// filelistsPackage is a package's entry of a repository's file lists.
type filelistsPackage struct {
	PkgID string `xml:"pkgid,attr"`
	Name  string `xml:"name,attr"`
	Arch  string `xml:"arch,attr"`
	Raw   string `xml:",innerxml"`
}

// readFilelists reads the repository's file lists, checked by the checksum its repomd.xml gives, and
// returns the entries of the packages whose checksums are in wanted, as the medium's file lists
// repeat them.
func (s *Sources) readFilelists(ctx context.Context, repo *rpmRepo, wanted map[string]bool) (map[string]string, error) {
	compressed, err := s.getLarge(ctx, strings.TrimSuffix(repo.url, "/")+"/"+repo.filelists)
	if err != nil {
		return nil, fmt.Errorf("repository %s: %w", repo.id, err)
	}
	if got := sha256Hex(compressed); got != repo.filelistsSum {
		return nil, fmt.Errorf("repository %s: its file lists are %s, repomd.xml says %s", repo.id, got, repo.filelistsSum)
	}
	in, err := uncompressed(compressed)
	if err != nil {
		return nil, fmt.Errorf("repository %s: its file lists: %w", repo.id, err)
	}
	dec := xml.NewDecoder(in)
	out := map[string]string{}
	for {
		tok, err := dec.Token()
		if errors.Is(err, io.EOF) {
			return out, nil
		}
		if err != nil {
			return nil, fmt.Errorf("repository %s: its file lists: %w", repo.id, err)
		}
		start, ok := tok.(xml.StartElement)
		if !ok || start.Name.Local != "package" {
			continue
		}
		var p filelistsPackage
		if err = dec.DecodeElement(&p, &start); err != nil {
			return nil, fmt.Errorf("repository %s: its file lists: %w", repo.id, err)
		}
		if wanted[p.PkgID] {
			out[p.PkgID] = fmt.Sprintf("<package pkgid=%q name=%q arch=%q>%s</package>\n", p.PkgID, p.Name, p.Arch, p.Raw)
		}
	}
}

// stageFilelists reads the file lists of the packages from their repositories, and fails if one
// lacks a package's entry, since a requirement for a file of it would then find nothing.
func (s *Sources) stageFilelists(ctx context.Context, packages []*rpmPackage) (map[string]string, error) {
	byRepo := map[*rpmRepo]map[string]bool{}
	for _, p := range packages {
		if byRepo[p.repo] == nil {
			byRepo[p.repo] = map[string]bool{}
		}
		byRepo[p.repo][p.sha256] = true
	}
	all := map[string]string{}
	for repo, wanted := range byRepo {
		got, err := s.readFilelists(ctx, repo, wanted)
		if err != nil {
			return nil, err
		}
		maps.Copy(all, got)
	}
	for _, p := range packages {
		if _, ok := all[p.sha256]; !ok {
			return nil, fmt.Errorf("repository %s: its file lists hold no entry for %s", p.repo.id, p.filename())
		}
	}
	return all, nil
}

const primaryHeader = `<?xml version="1.0" encoding="UTF-8"?>
<metadata xmlns="http://linux.duke.edu/metadata/common" xmlns:rpm="http://linux.duke.edu/metadata/rpm" packages="%d">
`

var locationElement = regexp.MustCompile(`<location[^>]*/>`)

// mediumPackages is the directory of a repository's packages below its root.
const mediumPackages = "Packages"

// filelistsHeader opens the medium's file lists.
const filelistsHeader = `<?xml version="1.0" encoding="UTF-8"?>
<filelists xmlns="http://linux.duke.edu/metadata/filelists" packages="%d">
`

// writeRepoMetadata writes the rpm-md metadata of the packages below root/Packages: a primary list
// made of the packages' own entries, their file lists, taken from the publishers' by the packages'
// checksums, and the repomd.xml that sums both.
func writeRepoMetadata(root string, packages []*rpmPackage, filelists map[string]string) error {
	var primary, files bytes.Buffer
	fmt.Fprintf(&primary, primaryHeader, len(packages))
	fmt.Fprintf(&files, filelistsHeader, len(packages))
	for _, p := range packages {
		entry := locationElement.ReplaceAllString(p.raw, `<location href="`+mediumPackages+"/"+p.filename()+`"/>`)
		fmt.Fprintf(&primary, "<package type=\"rpm\">%s</package>\n", entry)
		entries, ok := filelists[p.sha256]
		if !ok {
			return fmt.Errorf("no file list for %s", p.filename())
		}
		files.WriteString(entries)
	}
	primary.WriteString("</metadata>\n")
	files.WriteString("</filelists>\n")
	dir := path.Join(root, "repodata")
	if err := os.MkdirAll(dir, publicDir); err != nil { //nolint:gosec // read by the build's package manager
		return fmt.Errorf("creating %s: %w", dir, err)
	}
	var data strings.Builder
	for _, m := range []struct {
		kind string
		body *bytes.Buffer
	}{{"primary", &primary}, {"filelists", &files}} {
		var zipped bytes.Buffer
		zw := gzip.NewWriter(&zipped)
		if _, err := zw.Write(m.body.Bytes()); err != nil {
			return fmt.Errorf("compressing the %s list: %w", m.kind, err)
		}
		if err := zw.Close(); err != nil {
			return fmt.Errorf("compressing the %s list: %w", m.kind, err)
		}
		name := m.kind + ".xml.gz"
		if err := os.WriteFile(path.Join(dir, name), zipped.Bytes(), publicFile); err != nil { //nolint:gosec // read by the build's package manager
			return fmt.Errorf("writing %s: %w", name, err)
		}
		fmt.Fprintf(&data, `  <data type="%s">
    <checksum type="sha256">%s</checksum>
    <open-checksum type="sha256">%s</open-checksum>
    <location href="repodata/%s"/>
    <size>%d</size>
    <open-size>%d</open-size>
  </data>
`, m.kind, sha256Hex(zipped.Bytes()), sha256Hex(m.body.Bytes()), name, zipped.Len(), m.body.Len())
	}
	md := `<?xml version="1.0" encoding="UTF-8"?>
<repomd xmlns="http://linux.duke.edu/metadata/repo" xmlns:rpm="http://linux.duke.edu/metadata/rpm">
  <revision>1</revision>
` + data.String() + "</repomd>\n"
	if err := os.WriteFile(path.Join(dir, "repomd.xml"), []byte(md), publicFile); err != nil { //nolint:gosec // read by the build's package manager
		return fmt.Errorf("writing repomd.xml: %w", err)
	}
	return nil
}
