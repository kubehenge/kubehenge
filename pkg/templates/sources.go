package templates

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/ProtonMail/go-crypto/openpgp"
	"github.com/ProtonMail/go-crypto/openpgp/armor"
)

// Resolved is an image ready for Proxmox VE's download-url call.
type Resolved struct {
	URL string
	// FileName is the name in the import storage. Proxmox VE checks the format from its extension.
	FileName string
	// Checksum is empty when the publisher offers none. The download then relies on TLS alone.
	Checksum          string
	ChecksumAlgorithm string
}

// TalosSchematic is the customisation of the installer the nodes install and upgrade with
// (TalosInstaller). It must hold the extensions talosProfile bakes into the template's disk, so an
// upgrade keeps them: the QEMU guest agent, which Cluster API's Proxmox VE provider waits for.
const TalosSchematic = `customization:
  systemExtensions:
    officialExtensions:
      - siderolabs/qemu-guest-agent
`

// KubernetesPackagesKeyFingerprint signs pkgs.k8s.io. The key is fetched at build time because
// its expiry is extended in place. Only this fingerprint is trusted.
const KubernetesPackagesKeyFingerprint = "DE15B14486CD377B9E876E1A234654DA9A296436"

const (
	// sourcesTimeout bounds each request for metadata. The images themselves Proxmox VE downloads.
	sourcesTimeout = 2 * time.Minute
	// maxResponseBytes is far above any checksum list, key or schematic answer.
	maxResponseBytes = 16 << 20
	// A publisher's dropped connection or passing 5xx would otherwise fail a build of many minutes,
	// where the same request seconds later gets through.
	sourcesAttempts  = 4
	sourcesFirstWait = 2 * time.Second
	// A publisher behind a CDN replaces a checksum file and its signature a second apart, and each
	// cache keeps each file on its own for up to an hour (3600 s on AlmaLinux's Fastly). The pair is
	// fetched again, the wait doubling from 10s up to 5m, until the budget (the cache's hour and a
	// margin) is spent, so that a request lands on caches that hold both new files.
	signedPairBudget    = 65 * time.Minute
	signedPairFirstWait = 10 * time.Second
	signedPairMaxWait   = 5 * time.Minute
	waitFactor          = 2
)

// Sources fetches image metadata and repository keys from the publishers.
type Sources struct {
	HTTP            *http.Client
	TalosFactoryURL string
	// TalosPins are the Talos pins by release that pkg/cli fills from the release pins.
	TalosPins map[string]TalosPin
	// Mirrors serve a publisher's files from another place, by the publisher's address
	// (https://host). A test points them at its own server.
	Mirrors map[string]string
	// VerifyImages checks the signatures of the control-plane images a medium holds, which are
	// given by digest. The runner's pinned cosign when nil. A test stands in for it.
	VerifyImages func(ctx context.Context, refs []string) error
	// Outbound gives cosign's proxy and CA variables from the saved settings, as the service has
	// none of its own. Nil keeps the process environment alone.
	Outbound func() ([]string, error)
	// clock is the time and waits of every retry. The real clock when nil.
	clock clock
}

type logKey struct{}

// withLog makes a build's log the one resolving its image writes its waits to.
func withLog(ctx context.Context, log func(format string, args ...any)) context.Context {
	return context.WithValue(ctx, logKey{}, log)
}

func logFrom(ctx context.Context) func(format string, args ...any) {
	if log, ok := ctx.Value(logKey{}).(func(format string, args ...any)); ok && log != nil {
		return log
	}
	return func(string, ...any) {}
}

// DefaultSources uses the public Talos Image Factory for the installer an upgrade names, every
// publisher's own address, and the given Talos pins.
func DefaultSources(talos map[string]TalosPin) *Sources {
	return &Sources{
		HTTP:            &http.Client{Timeout: sourcesTimeout},
		TalosFactoryURL: "https://factory.talos.dev",
		TalosPins:       talos,
	}
}

// Resolve finds the URL, file name and checksum of an image.
func (s *Sources) Resolve(ctx context.Context, ref ImageRef) (Resolved, error) {
	if ref.Kind != NodeOSImage {
		return Resolved{}, fmt.Errorf("unknown image kind %q", ref.Kind)
	}
	f, r, err := Available(ref.NodeOS)
	if err != nil {
		return Resolved{}, err
	}
	resolved, err := f.Image(ctx, s, &r)
	if err != nil {
		return Resolved{}, fmt.Errorf("the image of %s %s: %w", f.Title(), r.Name, err)
	}
	return resolved, nil
}

// RepositoryKey fetches a package repository's signing key and returns it ASCII-armoured after
// checking that it is one key with one of the fingerprints k allows.
func (s *Sources) RepositoryKey(ctx context.Context, k RepositoryKey) (string, error) {
	key, err := s.get(ctx, k.URL)
	if err != nil {
		return "", err
	}
	e, err := oneKey(key)
	if err != nil {
		return "", fmt.Errorf("reading the key of %s: %w", k.Name, err)
	}
	if !slices.Contains(k.Fingerprints, fingerprint(e)) {
		return "", lasting(fmt.Errorf("%s serves a key other than %s", k.URL, strings.Join(k.Fingerprints, " or ")))
	}
	// Written out again from what was checked, so that nothing else the file held reaches the
	// node's package manager.
	var out bytes.Buffer
	w, err := armor.Encode(&out, openpgp.PublicKeyType, nil)
	if err != nil {
		return "", fmt.Errorf("writing the key of %s: %w", k.Name, err)
	}
	if err = e.Serialize(w); err != nil {
		return "", fmt.Errorf("writing the key of %s: %w", k.Name, err)
	}
	if err = w.Close(); err != nil {
		return "", fmt.Errorf("writing the key of %s: %w", k.Name, err)
	}
	out.WriteString("\n")
	return out.String(), nil
}

// oneKey reads an armoured file that holds exactly one public key. The keyring reader stops at the
// end of the first armoured block, so a second block after it is refused here.
func oneKey(armoured []byte) (*openpgp.Entity, error) {
	if n := bytes.Count(armoured, []byte("-----BEGIN PGP ")); n != 1 {
		return nil, fmt.Errorf("%d armoured blocks, not one", n)
	}
	keyring, err := openpgp.ReadArmoredKeyRing(bytes.NewReader(armoured))
	if err != nil {
		return nil, err //nolint:wrapcheck // the callers say whose key it is
	}
	if len(keyring) != 1 {
		return nil, fmt.Errorf("%d keys, not one", len(keyring))
	}
	return keyring[0], nil
}

// TalosSchematicID registers TalosSchematic with the Image Factory, which names it by its content,
// the same ID on every call.
func (s *Sources) TalosSchematicID(ctx context.Context) (string, error) {
	body, err := s.do(ctx, http.MethodPost, s.TalosFactoryURL+"/schematics", []byte(TalosSchematic))
	if err != nil {
		return "", fmt.Errorf("registering the Talos schematic: %w", err)
	}
	var schematic struct {
		ID string `json:"id"`
	}
	if err := json.Unmarshal(body, &schematic); err != nil || len(schematic.ID) != hex.EncodedLen(sha256.Size) {
		return "", fmt.Errorf("unexpected Image Factory answer %q", body)
	}
	return schematic.ID, nil
}

// TalosInstaller is the installer image a node of TalosSchematic upgrades to a Talos release with,
// from the Image Factory's registry, which signs it.
func (s *Sources) TalosInstaller(ctx context.Context, version string) (string, error) {
	if !versionRE.MatchString(version) {
		return "", fmt.Errorf("the Talos version %q is not of the form v1.2.3", version)
	}
	id, err := s.TalosSchematicID(ctx)
	if err != nil {
		return "", err
	}
	u, err := url.Parse(s.TalosFactoryURL)
	if err != nil || u.Host == "" {
		return "", fmt.Errorf("image factory %q: no host", s.TalosFactoryURL)
	}
	return fmt.Sprintf("%s/nocloud-installer/%s:%s", u.Host, id, version), nil
}

// TalosReleases are the Talos releases this Kubehenge pins, sorted as text. It makes no request.
// It returns an error to satisfy the TalosImages interface.
func (s *Sources) TalosReleases(_ context.Context) ([]string, error) {
	return slices.Sorted(maps.Keys(s.TalosPins)), nil
}

// at is where a publisher's URL is fetched from: the publisher itself unless a mirror stands in.
func (s *Sources) at(address string) string {
	for publisher, mirror := range s.Mirrors {
		if rest, ok := strings.CutPrefix(address, publisher); ok && (rest == "" || strings.HasPrefix(rest, "/")) {
			return mirror + rest
		}
	}
	return address
}

func (s *Sources) now() time.Time {
	if s.clock == nil {
		return realClock{}.now()
	}
	return s.clock.now()
}

func (s *Sources) sleep(ctx context.Context, d time.Duration) error {
	if s.clock == nil {
		return realClock{}.sleep(ctx, d)
	}
	return s.clock.sleep(ctx, d)
}

func (s *Sources) get(ctx context.Context, address string) ([]byte, error) {
	return s.do(ctx, http.MethodGet, s.at(address), nil)
}

// pinnedImage is a publisher's image, pinned by its SHA-256.
type pinnedImage struct {
	signer signingKey
	// dirs are the folders the publisher keeps the image in over its life, in the order they are
	// tried: a publisher moves a release's images from its mirror to its vault.
	dirs []string
	file string
	// sums is the checksum file that lists the image, in the image's folder. Its detached signature
	// is beside it, named sums and .asc.
	sums   string
	sha256 string
	// saveAs names the template's disk in the import storage.
	saveAs string
}

// signedImage resolves an image to the first of its folders that holds its signed checksum file
// and the image. The signature is checked against the embedded key, which must be the one with the
// pinned fingerprint, before the checksum is read. A checksum other than the pinned one is refused.
func (s *Sources) signedImage(ctx context.Context, img *pinnedImage) (Resolved, error) {
	var err error
	for _, dir := range img.dirs {
		var sum string
		sum, err = s.signedSum(ctx, img, dir)
		if err == nil && sum != img.sha256 {
			return Resolved{}, fmt.Errorf("%s/%s lists %s with the SHA-256 %s, not the pinned %q", dir, img.sums, img.file, sum, img.sha256)
		}
		if err == nil {
			// A publisher's cache can still hand out a dropped folder's checksum files.
			_, err = s.do(ctx, http.MethodHead, s.at(dir+"/"+img.file), nil)
		}
		if _, absent := errors.AsType[absentError](err); absent {
			continue
		}
		if err != nil {
			return Resolved{}, err
		}
		return Resolved{
			URL:               s.at(dir + "/" + img.file),
			FileName:          fmt.Sprintf("template-%s-%s.qcow2", img.saveAs, sum[:12]),
			Checksum:          sum,
			ChecksumAlgorithm: sha256Type,
		}, nil
	}
	return Resolved{}, fmt.Errorf("the publisher keeps %s in none of its folders: %w", img.file, err)
}

// signedSum reads the image's SHA-256 from the signed checksum file of one of its folders.
func (s *Sources) signedSum(ctx context.Context, img *pinnedImage, dir string) (string, error) {
	sums, err := s.signedPair(ctx, img.signer, dir+"/"+img.sums, dir+"/"+img.sums+".asc")
	if err != nil {
		return "", err
	}
	return findChecksum(sums, img.file)
}

// absentError is a file its publisher does not keep at an address. An image's checksum file may
// then be in the publisher's next folder.
type absentError struct{ error }

func (e absentError) Unwrap() error { return e.error }

// signedPair returns a checksum file whose signature verifies. Both files are fetched again together
// while they disagree, because a cache can hand out one new file beside the other's old copy. A
// pair that still disagrees once signedPairBudget is spent fails, so nothing unverified is used.
func (s *Sources) signedPair(ctx context.Context, signer signingKey, sumsURL, sigURL string) ([]byte, error) {
	wait := signedPairFirstWait
	deadline := s.now().Add(signedPairBudget)
	for fetches := 1; ; fetches++ {
		sums, err := s.get(ctx, sumsURL)
		if err != nil {
			return nil, err
		}
		sig, err := s.get(ctx, sigURL)
		if err != nil {
			return nil, err
		}
		err = signer.verify(sums, sig)
		if err == nil {
			return sums, nil
		}
		if _, ok := errors.AsType[notSignedError](err); !ok {
			return nil, fmt.Errorf("%s: %w", sumsURL, err)
		}
		remaining := deadline.Sub(s.now())
		if remaining <= 0 {
			return nil, lasting(fmt.Errorf("%s and %s: the publisher's checksum and signature disagree after %d fetches: %w",
				sumsURL, sigURL, fetches, err))
		}
		// The last wait ends on the deadline, so the budget is spent on a final fetch and not left over.
		wait = min(wait, remaining)
		logFrom(ctx)("%s and %s do not match yet, as the publisher's cache still holds an old copy. Trying again at %s",
			sumsURL, sigURL, s.now().Add(wait).Format(time.TimeOnly))
		if err := s.sleep(ctx, wait); err != nil {
			return nil, fmt.Errorf("%s and %s: waiting for the publisher's cache: %w", sumsURL, sigURL, err)
		}
		wait = min(wait*waitFactor, signedPairMaxWait)
	}
}

// notSignedError is a signature that does not verify its data, which another fetch of the files may
// cure. A wrong embedded key it never wraps.
type notSignedError struct{ error }

func (e notSignedError) Unwrap() error { return e.error }

// signingKey is a publisher's embedded key and the fingerprint it must have.
type signingKey struct {
	name        string
	armoured    []byte
	fingerprint string
}

// verify checks a detached signature, armoured or binary, over data.
func (k signingKey) verify(data, sig []byte) error {
	key, err := oneKey(k.armoured)
	if err != nil {
		return fmt.Errorf("reading the embedded %s key: %w", k.name, err)
	}
	if fingerprint(key) != k.fingerprint {
		return fmt.Errorf("the embedded %s key is not %s", k.name, k.fingerprint)
	}
	keyring := openpgp.EntityList{key}
	v3, isV3, err := parseV3(sig)
	switch {
	case err != nil:
		return notSignedError{fmt.Errorf("not signed by %s's key: %w", k.name, err)}
	case isV3:
		if err = v3.verify(keyring[0], data, time.Now()); err != nil {
			return notSignedError{fmt.Errorf("not signed by %s's key: %w", k.name, err)}
		}
		return nil
	}
	check := openpgp.CheckDetachedSignature
	if bytes.HasPrefix(bytes.TrimSpace(sig), []byte("-----BEGIN")) {
		check = openpgp.CheckArmoredDetachedSignature
	}
	signer, err := check(keyring, bytes.NewReader(data), bytes.NewReader(sig), nil)
	if err != nil {
		return notSignedError{fmt.Errorf("not signed by %s's key: %w", k.name, err)}
	}
	if fp := fingerprint(signer); fp != k.fingerprint {
		return notSignedError{fmt.Errorf("signed by %s, not %s's %s", fp, k.name, k.fingerprint)}
	}
	return nil
}

// The lines of a checksum list: the BSD form, as Rocky Linux writes them, SHA256 (file) = hex, and
// the GNU one, hex and the file, marked * when read as binary.
var (
	bsdChecksum = regexp.MustCompile(`^SHA256 \((?P<name>.+)\) = (?P<sum>[0-9A-Fa-f]+)$`)
	gnuChecksum = regexp.MustCompile(`^(?P<sum>[0-9A-Fa-f]+)\s+\*?(?P<name>\S.*)$`)
)

// findChecksum reads a file's SHA-256 from a checksum list, in the GNU form or the BSD one.
func findChecksum(sums []byte, file string) (string, error) {
	for line := range strings.SplitSeq(string(sums), "\n") {
		line = strings.TrimSpace(line)
		var name, sum string
		for _, form := range []*regexp.Regexp{bsdChecksum, gnuChecksum} {
			if m := form.FindStringSubmatch(line); m != nil {
				name, sum = m[form.SubexpIndex("name")], m[form.SubexpIndex("sum")]
				break
			}
		}
		if name != file {
			continue
		}
		if _, err := hex.DecodeString(sum); err != nil || len(sum) != hex.EncodedLen(sha256.Size) {
			return "", fmt.Errorf("malformed checksum for %s", file)
		}
		return strings.ToLower(sum), nil
	}
	// A mirror lists only its newest builds, so the publisher's next folder may still hold this one.
	return "", absentError{fmt.Errorf("%s is not listed in its checksum file", file)}
}

func fingerprint(e *openpgp.Entity) string {
	return strings.ToUpper(hex.EncodeToString(e.PrimaryKey.Fingerprint))
}

// do sends a request, again after a failure that may pass: no answer, a broken answer, a 5xx, a 429
// or a 408. Every request it sends may be repeated, as the schematic's ID is its content.
func (s *Sources) do(ctx context.Context, method, address string, body []byte) ([]byte, error) {
	var data []byte
	err := retryingOn(ctx, s, sourcesAttempts, sourcesFirstWait, func() error {
		var err error
		data, err = s.once(ctx, method, address, body)
		return err
	})
	return data, err
}

// once sends a request once. A failure that may pass is marked Transient.
func (s *Sources) once(ctx context.Context, method, address string, body []byte) ([]byte, error) {
	var reader io.Reader
	if body != nil {
		reader = bytes.NewReader(body)
	}
	req, err := http.NewRequestWithContext(ctx, method, address, reader)
	if err != nil {
		return nil, fmt.Errorf("%s %s: %w", method, address, err)
	}
	resp, err := s.HTTP.Do(req)
	if err != nil {
		return nil, passing(ctx, fmt.Errorf("%s %s: %w", method, address, err))
	}
	defer func() { _ = resp.Body.Close() }()
	data, err := io.ReadAll(io.LimitReader(resp.Body, maxResponseBytes))
	if err != nil {
		return nil, passing(ctx, fmt.Errorf("%s %s: reading the answer: %w", method, address, err))
	}
	if resp.StatusCode < http.StatusOK || resp.StatusCode >= http.StatusMultipleChoices {
		err = fmt.Errorf("%s %s: %s", method, address, resp.Status)
		switch {
		case TransientStatus(resp.StatusCode):
			err = Transient(err)
		case resp.StatusCode == http.StatusNotFound:
			err = absentError{err}
		case resp.StatusCode == http.StatusProxyAuthRequired:
			err = ProxyRefusal(err)
		}
		return nil, err
	}
	return data, nil
}

// passing marks err Transient unless the caller's context has ended, which no retry helps with.
func passing(ctx context.Context, err error) error {
	if ctx.Err() != nil {
		return err
	}
	if EgressFailure(err) {
		return ProxyRefusal(err)
	}
	return Transient(err)
}
