//go:build e2e

package templates_test

import (
	"testing"

	"github.com/kubehenge/kubehenge/pkg/provisioner"
	"github.com/kubehenge/kubehenge/pkg/templates"
)

func TestMain(m *testing.M) {
	templates.TalosPinsForE2E = provisioner.DefaultReleasePins().Talos()
	m.Run()
}
