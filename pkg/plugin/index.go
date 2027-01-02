package plugin

import (
	"crypto/ed25519"
	"encoding/base64"
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"

	"gopkg.in/yaml.v3"
)

const indexKind = "PluginIndexFile"

type Index struct {
	APIVersion string    `json:"apiVersion" yaml:"apiVersion"`
	Kind       string    `json:"kind"       yaml:"kind"`
	Serial     int       `json:"serial"     yaml:"serial"`
	Expires    time.Time `json:"expires"    yaml:"expires"`
	Plugins    []Entry   `json:"plugins"    yaml:"plugins"`
	Skipped    []string  `json:"-"          yaml:"-"`
	// Unread names the skipped entries, "" for one whose name cannot be read.
	Unread []string `json:"unread,omitempty" yaml:"-"`
}

type Entry struct {
	Name      string    `json:"name"      yaml:"name"`
	Publisher string    `json:"publisher" yaml:"publisher"`
	PublicKey string    `json:"publicKey" yaml:"publicKey"`
	Versions  []Version `json:"versions"  yaml:"versions"`
}

type Version struct {
	Version string `json:"version" yaml:"version"`
	URL     string `json:"url"     yaml:"url"`
	SHA256  string `json:"sha256"  yaml:"sha256"`
}

func ReadIndex(raw []byte, signatures string, keys []ed25519.PublicKey, from Publisher) (*Index, error) {
	if !verified(raw, signatures, keys) {
		return nil, ErrSignature
	}
	var read struct {
		APIVersion string      `yaml:"apiVersion"`
		Kind       string      `yaml:"kind"`
		Serial     int         `yaml:"serial"`
		Expires    time.Time   `yaml:"expires"`
		Plugins    []yaml.Node `yaml:"plugins"`
	}
	found := faults(decode(raw, indexKind, &read))
	if len(found) == 0 {
		if read.Serial < 1 {
			found.addf("serial", "must be 1 or more")
		}
		if read.Expires.IsZero() {
			found.addf("expires", "is missing")
		}
	}
	if len(found) > 0 {
		return nil, joined("plugin index", found)
	}
	ix := &Index{APIVersion: read.APIVersion, Kind: read.Kind, Serial: read.Serial, Expires: read.Expires}
	names := map[string]bool{}
	for i := range read.Plugins {
		var e Entry
		var bad faults
		at := fmt.Sprintf("plugins[%d]", i)
		if err := read.Plugins[i].Decode(&e); err != nil {
			bad.addf(at, "%s", oneLine(err))
		} else {
			bad.entry(at, &e, names, from)
		}
		if len(bad) > 0 {
			ix.Skipped = append(ix.Skipped, fmt.Sprintf("Skipped an entry of %v.", joined("the plugin index", bad)))
			ix.Unread = append(ix.Unread, e.Name)
			continue
		}
		names[e.Name] = true
		ix.Plugins = append(ix.Plugins, e)
	}
	return ix, nil
}

func (l *faults) entry(at string, e *Entry, names map[string]bool, from Publisher) {
	l.name(at+".name", e.Name, from)
	if names[e.Name] {
		l.addf(at+".name", "%s is listed twice", e.Name)
	}
	if key, err := base64.StdEncoding.DecodeString(e.PublicKey); err != nil || len(key) != ed25519.PublicKeySize {
		l.addf(at+".publicKey", "is not an Ed25519 public key in base64")
	}
	versions := map[string]bool{}
	for j, v := range e.Versions {
		in := fmt.Sprintf("%s.versions[%d]", at, j)
		if !isVersion(v.Version) || versions[v.Version] {
			l.addf(in+".version", "%q is not a version such as 1.2.3, listed once", v.Version)
		}
		versions[v.Version] = true
		if !strings.HasPrefix(v.URL, "https://") {
			l.addf(in+".url", "%q is not an https:// address", v.URL)
		}
		if !hexDigest.MatchString(v.SHA256) {
			l.addf(in+".sha256", "is not a SHA-256 in hex")
		}
	}
}

func (ix *Index) Warning(now time.Time) string {
	if now.Before(ix.Expires) {
		return ""
	}
	return fmt.Sprintf("The plugin index expired on %s. Newer plugins may be out.", ix.Expires.UTC().Format(time.DateOnly))
}

// Accept returns the index to hold after reading next, and what the caller has to be told.
func Accept(held, next *Index) (*Index, []string) {
	if held == nil {
		return next, next.Skipped
	}
	if next.Serial < held.Serial {
		return held, []string{fmt.Sprintf("Ignored a plugin index with serial %d, older than %d.", next.Serial, held.Serial)}
	}
	published := map[string]Version{}
	signers := map[string]string{}
	for _, e := range held.Plugins {
		signers[e.Name] = e.PublicKey
		for _, v := range e.Versions {
			published[e.Name+" "+v.Version] = v
		}
	}
	replaced := map[string]bool{}
	out := *next
	out.Plugins = slices.Clone(next.Plugins)
	for i := range out.Plugins {
		e := &out.Plugins[i]
		e.Versions = slices.Clone(e.Versions)
		for j, v := range e.Versions {
			id := e.Name + " " + v.Version
			if old, ok := published[id]; ok && old.SHA256 != v.SHA256 {
				e.Versions[j] = old
				replaced[id] = true
			}
		}
	}
	warnings := slices.Clone(next.Skipped)
	for _, e := range out.Plugins {
		if old, ok := signers[e.Name]; ok && old != e.PublicKey {
			warnings = append(warnings, fmt.Sprintf("The index changed the publisher's key of %s.", e.Name))
		}
	}
	for _, id := range slices.Sorted(maps.Keys(replaced)) {
		warnings = append(warnings, fmt.Sprintf("Kept %s as first published: the index now names other content for it.", id))
	}
	return &out, warnings
}
