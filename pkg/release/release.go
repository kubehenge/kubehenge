// Package release is what the appliance knows of its own releases.
package release

import (
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"
)

var Version = "dev"

var publicKeys = ""

func PublicKeys() []ed25519.PublicKey { return parseKeys(publicKeys) }

func parseKeys(list string) []ed25519.PublicKey {
	var keys []ed25519.PublicKey
	for k := range strings.SplitSeq(list, ",") {
		raw, err := base64.StdEncoding.DecodeString(strings.TrimSpace(k))
		if err == nil && len(raw) == ed25519.PublicKeySize {
			keys = append(keys, raw)
		}
	}
	return keys
}

const Validity = 14 * 24 * time.Hour

type Index struct {
	Expires  time.Time `json:"expires"`
	Releases []Release `json:"releases"`
}

type Release struct {
	Version       string    `json:"version"`
	URL           string    `json:"url"`
	SHA256        string    `json:"sha256"`
	Tofu          *Artefact `json:"tofu,omitempty"`
	KeepsMachines bool      `json:"keepsMachines,omitempty"`
}

type Artefact struct {
	Version string `json:"version"`
	URL     string `json:"url"`
	SHA256  string `json:"sha256"`
}

var (
	ErrSignature = errors.New("the release index is not signed by Kubehenge's release key")
	ErrUndated   = errors.New("the release index carries no expiry")
)

func Sign(index []byte, key ed25519.PrivateKey) string {
	return base64.StdEncoding.EncodeToString(ed25519.Sign(key, index))
}

func Parse(index []byte, signatures string, keys []ed25519.PublicKey) (*Index, error) {
	ix, err := Verify(index, signatures, keys)
	if err != nil {
		return nil, err
	}
	if ix.Expires.IsZero() {
		return nil, ErrUndated
	}
	return ix, nil
}

func (ix *Index) Warning(now time.Time) string {
	if now.Before(ix.Expires) {
		return ""
	}
	return fmt.Sprintf("The release list is from %s, over 14 days old. Newer releases may be out.", ix.Expires.Add(-Validity).UTC().Format(time.DateOnly))
}

func Verify(index []byte, signatures string, keys []ed25519.PublicKey) (*Index, error) {
	if len(keys) == 0 {
		return nil, errors.New("this build carries no release key, so it upgrades nothing")
	}
	if !signedBy(index, signatures, keys) {
		return nil, ErrSignature
	}
	var ix Index
	if err := json.Unmarshal(index, &ix); err != nil {
		return nil, fmt.Errorf("release index: %w", err)
	}
	for _, r := range ix.Releases {
		if err := r.validate(); err != nil {
			return nil, fmt.Errorf("release index: release %s: %w", r.Version, err)
		}
	}
	return &ix, nil
}

func signedBy(index []byte, signatures string, keys []ed25519.PublicKey) bool {
	for line := range strings.Lines(signatures) {
		sig, err := base64.StdEncoding.DecodeString(strings.TrimSpace(line))
		if err != nil || len(sig) != ed25519.SignatureSize {
			continue
		}
		for _, k := range keys {
			if len(k) == ed25519.PublicKeySize && ed25519.Verify(k, index, sig) {
				return true
			}
		}
	}
	return false
}

func (ix *Index) Renew(now time.Time) {
	ix.Expires = now.Add(Validity).UTC().Truncate(time.Second)
}

func (r Release) validate() error {
	if _, err := ParseVersion(r.Version); err != nil {
		return err
	}
	if !strings.HasPrefix(r.URL, "https://") || !isSHA256(r.SHA256) {
		return fmt.Errorf("needs an https URL and a SHA-256 in hex, not %q and %q", r.URL, r.SHA256)
	}
	if t := r.Tofu; t != nil && (!strings.HasPrefix(t.URL, "https://") || !isSHA256(t.SHA256) || t.Version == "") {
		return errors.New("names OpenTofu without a version, an https URL and a SHA-256")
	}
	return nil
}

func isSHA256(s string) bool {
	if len(s) != hex.EncodedLen(sha256.Size) {
		return false
	}
	for _, c := range s {
		if (c < '0' || c > '9') && (c < 'a' || c > 'f') {
			return false
		}
	}
	return true
}

func (ix *Index) Add(r Release) error {
	if err := r.validate(); err != nil {
		return err
	}
	v, _ := ParseVersion(r.Version)
	for _, have := range ix.Releases {
		if h, _ := ParseVersion(have.Version); !h.Less(v) {
			return fmt.Errorf("%s is not newer than %s, already in the index", v, h)
		}
	}
	ix.Releases = append(ix.Releases, r)
	return nil
}

func (ix *Index) Marshal() ([]byte, error) {
	out, err := json.MarshalIndent(ix, "", "  ")
	if err != nil {
		return nil, fmt.Errorf("encoding the release index: %w", err)
	}
	return append(out, '\n'), nil
}

type SemVer struct{ Major, Minor, Patch int }

const semVerParts = 3

func ParseVersion(s string) (SemVer, error) {
	parts := strings.Split(strings.TrimPrefix(s, "v"), ".")
	if len(parts) != semVerParts {
		return SemVer{}, fmt.Errorf("version %q is not major.minor.patch", s)
	}
	var v [semVerParts]int
	for i, p := range parts {
		n, err := strconv.Atoi(p)
		if err != nil || n < 0 || p != strconv.Itoa(n) {
			return SemVer{}, fmt.Errorf("version %q is not major.minor.patch", s)
		}
		v[i] = n
	}
	return SemVer{v[0], v[1], v[2]}, nil
}

func (a SemVer) Less(b SemVer) bool {
	if a.Major != b.Major {
		return a.Major < b.Major
	}
	if a.Minor != b.Minor {
		return a.Minor < b.Minor
	}
	return a.Patch < b.Patch
}

func (a SemVer) String() string { return fmt.Sprintf("%d.%d.%d", a.Major, a.Minor, a.Patch) }

type Policy string

const (
	PolicyOff          Policy = "off"
	PolicyKeepMachines Policy = "keep-machines"
	PolicyPatch        Policy = "patch"
)

func (ix *Index) Newest(current string, policy Policy) *Release {
	cur, err := ParseVersion(current)
	if err != nil || policy == PolicyOff {
		return nil
	}
	newer := func(r *Release) (SemVer, bool) {
		v, _ := ParseVersion(r.Version)
		return v, cur.Less(v) && v.Major == cur.Major && v.Minor == cur.Minor
	}
	var rebuilds *SemVer
	for i := range ix.Releases {
		r := &ix.Releases[i]
		if v, ok := newer(r); ok && policy == PolicyKeepMachines && !r.KeepsMachines && (rebuilds == nil || v.Less(*rebuilds)) {
			rebuilds = &v
		}
	}
	var best *Release
	var bestV SemVer
	for i := range ix.Releases {
		r := &ix.Releases[i]
		v, ok := newer(r)
		if !ok || rebuilds != nil && !v.Less(*rebuilds) {
			continue
		}
		if best == nil || bestV.Less(v) {
			best, bestV = r, v
		}
	}
	return best
}

func (ix *Index) Held(current string) *Release {
	all := ix.Newest(current, PolicyPatch)
	if all == ix.Newest(current, PolicyKeepMachines) {
		return nil
	}
	return all
}

func (ix *Index) Find(current, version string) (*Release, error) {
	cur, err := ParseVersion(current)
	if err != nil {
		return nil, fmt.Errorf("this build, %s, is not a release and upgrades nothing", current)
	}
	want, err := ParseVersion(version)
	if err != nil {
		return nil, err
	}
	if !cur.Less(want) {
		return nil, fmt.Errorf("%s is not newer than the installed %s", want, cur)
	}
	for i := range ix.Releases {
		if v, _ := ParseVersion(ix.Releases[i].Version); v == want {
			return &ix.Releases[i], nil
		}
	}
	return nil, fmt.Errorf("%s is not a published release", want)
}
