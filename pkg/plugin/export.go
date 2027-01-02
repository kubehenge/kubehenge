package plugin

import (
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"

	goyaml "gopkg.in/yaml.v3"
	"sigs.k8s.io/yaml"
)

const exportKind = "PluginExport"

// Export is one plugin version as it is carried to another management cluster: the file's exact
// bytes, what proves them, and the key that does.
type Export struct {
	APIVersion     string `json:"apiVersion"`
	Kind           string `json:"kind"`
	Name           string `json:"name"`
	Version        string `json:"version"`
	PublicKey      string `json:"publicKey"`
	File           []byte `json:"file"`
	Signature      string `json:"signature,omitempty"`
	Index          []byte `json:"index,omitempty"`
	IndexSignature string `json:"indexSignature,omitempty"`
}

// NewExport is an export that still needs what proves the file.
func NewExport(f *File, raw []byte, publicKey string) *Export {
	return &Export{APIVersion: APIVersion, Kind: exportKind, Name: f.Name, Version: f.Version, PublicKey: publicKey, File: raw}
}

// Marshal writes the export as one file.
func (e *Export) Marshal() ([]byte, error) {
	raw, err := yaml.Marshal(e)
	if err != nil {
		return nil, fmt.Errorf("the exported plugin: %w", err)
	}
	return raw, nil
}

// ParseExport reads an exported plugin, and says false for any other file.
func ParseExport(raw []byte) (*Export, bool, error) {
	var h header
	isExport := len(raw) <= maxExport && goyaml.Unmarshal(raw, &h) == nil && h.Kind == exportKind
	if !isExport {
		return nil, false, nil
	}
	var e Export
	if err := yaml.UnmarshalStrict(raw, &e); err != nil {
		return nil, true, fmt.Errorf("the exported plugin is damaged: %w", err)
	}
	if e.APIVersion != APIVersion {
		return nil, true, fmt.Errorf("%q is not a format this Kubehenge reads, which is %s", e.APIVersion, APIVersion)
	}
	return &e, true, nil
}

// Verify checks that the key signed the file, itself or through the index that lists its bytes.
func (e *Export) Verify(keys []ed25519.PublicKey, from Publisher) (*File, error) {
	f, err := e.proven(keys, from)
	if err != nil {
		return nil, fmt.Errorf("the exported plugin: %w", err)
	}
	if f.Name != e.Name || f.Version != e.Version {
		return nil, fmt.Errorf("the exported plugin says %s %s and holds %s %s", e.Name, e.Version, f.Name, f.Version)
	}
	return f, nil
}

func (e *Export) proven(keys []ed25519.PublicKey, from Publisher) (*File, error) {
	if e.Signature != "" {
		return Read(e.File, e.Signature, keys, from)
	}
	ix, err := ReadIndex(e.Index, e.IndexSignature, keys, from)
	if err != nil {
		return nil, err
	}
	f, faults := Check(e.File, from)
	if len(faults) > 0 {
		return nil, errors.New(faults[0].String())
	}
	sum := sha256.Sum256(e.File)
	for _, entry := range ix.Plugins {
		for _, v := range entry.Versions {
			if entry.Name == f.Name && v.Version == f.Version && v.SHA256 == hex.EncodeToString(sum[:]) {
				return f, nil
			}
		}
	}
	return nil, errors.New("the file's bytes are not those its index names")
}
