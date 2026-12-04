package kubehenge_test

import (
	"strings"
	"testing"

	"sigs.k8s.io/yaml"
)

type certificateSpec struct {
	CommonName string `json:"commonName"`
}

type certificate struct {
	Kind string          `json:"kind"`
	Spec certificateSpec `json:"spec"`
}

// A Certificate from a self-signed issuer with no subject is issued with an empty Issuer DN, which
// cert-manager warns about (BadConfig) and RFC 5280 forbids.
func TestExtensionCertificateHasASubject(t *testing.T) {
	t.Parallel()
	for doc := range strings.SplitSeq(helmTemplate(t, "templates/controller.yaml"), "\n---\n") {
		var c certificate
		if err := yaml.Unmarshal([]byte(doc), &c); err != nil {
			t.Fatal(err)
		}
		if c.Kind != "Certificate" {
			continue
		}
		if c.Spec.CommonName == "" {
			t.Error("the extension's Certificate has no commonName")
		}
		return
	}
	t.Fatal("no Certificate in the rendered controller")
}
