package appliance

import (
	"crypto/x509"
	"fmt"
	"regexp"

	"github.com/kubehenge/kubehenge/pkg/provisioner"
)

type BackupTarget struct {
	Name          string `json:"name"`
	Endpoint      string `json:"endpoint,omitempty"`
	Bucket        string `json:"bucket"`
	Region        string `json:"region,omitempty"`
	Prefix        string `json:"prefix,omitempty"`
	CACertificate string `json:"caCertificate,omitempty"`
	// NoChecksums keeps the AWS SDK from sending the checksums some stores refuse.
	NoChecksums bool `json:"noChecksums,omitempty"`
}

const MaxBackupTargets = 16

var (
	targetName   = regexp.MustCompile(`^[a-z0-9]([-a-z0-9]*[a-z0-9])?$`)
	targetBucket = regexp.MustCompile(`^[a-z0-9][a-z0-9.-]{1,61}[a-z0-9]$`)
	targetRegion = regexp.MustCompile(`^[a-z0-9-]{1,64}$`)
	targetPrefix = regexp.MustCompile(`^[A-Za-z0-9!_*'()-][A-Za-z0-9!_.*'()-]*(/[A-Za-z0-9!_*'()-][A-Za-z0-9!_.*'()-]*)*$`)
)

const (
	maxTargetName   = 63
	maxTargetPrefix = 256
)

func (t *BackupTarget) Validate() error {
	switch {
	case len(t.Name) > maxTargetName || !targetName.MatchString(t.Name):
		return fmt.Errorf("target %q: a name of lowercase letters, digits and dashes", t.Name)
	case !targetBucket.MatchString(t.Bucket):
		return fmt.Errorf("target %s: bucket %q is not an S3 bucket name", t.Name, t.Bucket)
	case t.Region != "" && !targetRegion.MatchString(t.Region):
		return fmt.Errorf("target %s: region %q is not an S3 region", t.Name, t.Region)
	case t.Prefix != "" && (len(t.Prefix) > maxTargetPrefix || !targetPrefix.MatchString(t.Prefix)):
		return fmt.Errorf("target %s: prefix %q: folders of letters, digits and !_.*'()- apart by /, none starting with a dot, without one at either end", t.Name, t.Prefix)
	}
	if t.Endpoint != "" && !provisioner.PlainHTTPS(t.Endpoint) {
		return fmt.Errorf("target %s: endpoint %q: an https:// URL without query, fragment or user", t.Name, t.Endpoint)
	}
	if t.CACertificate != "" {
		if ok := x509.NewCertPool().AppendCertsFromPEM([]byte(t.CACertificate)); !ok {
			return fmt.Errorf("target %s: the CA certificate holds no PEM certificate", t.Name)
		}
	}
	return nil
}

func ValidBackupTargets(targets []BackupTarget) error {
	if len(targets) > MaxBackupTargets {
		return fmt.Errorf("at most %d backup targets", MaxBackupTargets)
	}
	seen := map[string]bool{}
	for i := range targets {
		t := &targets[i]
		if err := t.Validate(); err != nil {
			return err
		}
		if seen[t.Name] {
			return fmt.Errorf("target %s is listed twice", t.Name)
		}
		seen[t.Name] = true
	}
	return nil
}

func moduleBackupTargets(targets []BackupTarget) []map[string]any {
	out := make([]map[string]any, 0, len(targets))
	for _, t := range targets {
		out = append(out, map[string]any{
			"name":           t.Name,
			"endpoint":       nilIfEmpty(t.Endpoint),
			"bucket":         t.Bucket,
			"region":         nilIfEmpty(t.Region),
			"prefix":         nilIfEmpty(t.Prefix),
			"ca_certificate": nilIfEmpty(t.CACertificate),
			"checksums":      !t.NoChecksums,
		})
	}
	return out
}
