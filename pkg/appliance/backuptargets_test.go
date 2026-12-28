package appliance

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"
)

func TestBackupTargets(t *testing.T) {
	t.Parallel()
	good := BackupTarget{Name: "store", Endpoint: "https://s3.example.org:8333", Bucket: "backups", Prefix: "site/a"}
	s := settings("pve1")
	s.BackupTargets = []BackupTarget{good, {Name: "aws", Bucket: "aws-backups", Region: "eu-central-2"}}
	if err := s.Validate(); err != nil {
		t.Fatalf("valid targets refused: %v", err)
	}
	for name, change := range map[string]func(*BackupTarget){
		"upper-case name":   func(t *BackupTarget) { t.Name = "Store" },
		"no bucket":         func(t *BackupTarget) { t.Bucket = "" },
		"bucket with _":     func(t *BackupTarget) { t.Bucket = "my_backups" },
		"http endpoint":     func(t *BackupTarget) { t.Endpoint = "http://s3.example.org" },
		"http with query":   func(t *BackupTarget) { t.Endpoint, t.AllowHTTP = "http://s3.example.org?a", true },
		"endpoint with key": func(t *BackupTarget) { t.Endpoint = "https://key:secret@s3.example.org" },
		"prefix with /":     func(t *BackupTarget) { t.Prefix = "/site" },
		"prefix with ..":    func(t *BackupTarget) { t.Prefix = "a/../b" },
		"hidden prefix":     func(t *BackupTarget) { t.Prefix = ".hidden" },
		"capital scheme":    func(t *BackupTarget) { t.Endpoint = "HTTPS://s3.example.org" },
		"empty query":       func(t *BackupTarget) { t.Endpoint = "https://s3.example.org?" },
		"empty fragment":    func(t *BackupTarget) { t.Endpoint = "https://s3.example.org#" },
		"space in path":     func(t *BackupTarget) { t.Endpoint = "https://s3.example.org/a b?" },
		"endpoint too long": func(t *BackupTarget) { t.Endpoint = "https://s3.example.org/" + strings.Repeat("a", 2048) },
		"region":            func(t *BackupTarget) { t.Region = "EU Central" },
		"not a CA":          func(t *BackupTarget) { t.CACertificate = "nonsense" },
	} {
		bad := good
		change(&bad)
		s := settings("pve1")
		s.BackupTargets = []BackupTarget{bad}
		if err := s.Validate(); err == nil || !strings.Contains(err.Error(), "Backup targets:") {
			t.Errorf("%s: %v", name, err)
		}
	}
	plain := BackupTarget{Name: "lan", Endpoint: "http://192.0.2.10:8333", Bucket: "backups", AllowHTTP: true, NoSSEC: true}
	if err := plain.Validate(); err != nil {
		t.Errorf("an allowed http endpoint refused: %v", err)
	}
	for name, targets := range map[string][]BackupTarget{
		"twice":     {good, good},
		"seventeen": slices.Repeat([]BackupTarget{good}, MaxBackupTargets+1),
	} {
		if err := ValidBackupTargets(targets); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}

	raw, err := json.Marshal(moduleBackupTargets([]BackupTarget{good, {Name: "aws", Bucket: "aws-backups", NoChecksums: true}}))
	if err != nil {
		t.Fatal(err)
	}
	want := `[{"allow_http":false,"bucket":"backups","ca_certificate":null,"checksums":true,"endpoint":"https://s3.example.org:8333","name":"store","no_sse_c":false,"prefix":"site/a","region":null},` +
		`{"allow_http":false,"bucket":"aws-backups","ca_certificate":null,"checksums":false,"endpoint":null,"name":"aws","no_sse_c":false,"prefix":null,"region":null}]`
	if string(raw) != want {
		t.Fatalf("module targets = %s", raw)
	}
	if raw, err = json.Marshal(moduleBackupTargets(nil)); err != nil || string(raw) != "[]" {
		t.Fatalf("no targets = %s, %v", raw, err)
	}
}
