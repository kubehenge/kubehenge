package redact

import (
	"encoding/base64"
	"strings"
	"testing"
)

func TestEncodedKeyAtAnyOffsetIsTakenOut(t *testing.T) {
	t.Parallel()
	// Put together here so that no scanner takes a test value for a real one.
	pem := "-----BEGIN " + "RSA PRIVATE KEY-----\nplanted\n-----END " + "RSA PRIVATE KEY-----\n"
	encode := func(s string) string { return base64.StdEncoding.EncodeToString([]byte(s)) }
	for _, text := range []string{pem, "a" + pem, "ab" + pem, "users:\n    client-key-data: " + encode(pem)} {
		if got := Line("value: " + encode(text)); got != "value: "+Mark {
			t.Errorf("Line of %q = %q", text, got)
		}
	}
	cert := "value: " + encode("a-----BEGIN CERTIFICATE-----\nMIIB\n")
	if got := Line(cert); got != cert {
		t.Errorf("Line(%q) = %q", cert, got)
	}
}

func TestShortBearerInAHeaderIsTakenOut(t *testing.T) {
	t.Parallel()
	for _, line := range []string{
		"Authorization: Bearer planted", "-H 'Authorization: Bearer planted'", `"Authorization":["Bearer planted"]`,
	} {
		if got := Line(line); strings.Contains(got, "planted") || !strings.Contains(got, Mark) {
			t.Errorf("Line(%q) = %q", line, got)
		}
	}
}

func TestAmountsStay(t *testing.T) {
	t.Parallel()
	for _, line := range []string{
		"maxTokens: 4096", "max_tokens=4096", `"maxTokens":4096,`, "input_tokens: 12", "tokenTTL: 24h",
		"tokenExpirationSeconds=3600", "secrets: 3", "passwordMinLength: 12",
	} {
		if got := Line(line); got != line {
			t.Errorf("Line(%q) = %q", line, got)
		}
	}
	if got := Field("maxTokens", "4096"); got != "4096" {
		t.Errorf("Field = %q", got)
	}
	o := map[string]any{"maxTokens": "4096"}
	Object(o)
	if o["maxTokens"] != "4096" {
		t.Errorf("Object = %v", o)
	}
	for _, line := range []string{"password: 1234", "token: 123456", "tokens: planted"} {
		if got := Line(line); !strings.Contains(got, Mark) {
			t.Errorf("Line(%q) = %q", line, got)
		}
	}
}

func TestWrappedEncodedKeyIsTakenOut(t *testing.T) {
	t.Parallel()
	// Put together here so that no scanner takes a test value for a real one.
	pem := "-----BEGIN " + "RSA PRIVATE KEY-----\n" + strings.Repeat("planted", 40) + "\n-----END " + "RSA PRIVATE KEY-----\n"
	var rows []string
	for rest := base64.StdEncoding.EncodeToString([]byte(pem)); rest != ""; {
		n := min(len(rest), 76)
		rows, rest = append(rows, rest[:n]), rest[n:]
	}
	after := "\nmachine web-cp-1 is ready\nDone"
	for _, block := range []struct{ head, indent string }{{"", ""}, {"  tls:\n", "    "}, {"value: ", ""}} {
		in := block.head + block.indent + strings.Join(rows, "\n"+block.indent) + after
		want := block.head + block.indent + Mark + after
		if block.head == "value: " {
			want = block.head + Mark + after
		}
		if got := Text(in); got != want {
			t.Errorf("Text(%q) = %q", in, got)
		}
	}
}
