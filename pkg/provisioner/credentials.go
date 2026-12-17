package provisioner

import (
	"slices"

	corev1 "k8s.io/api/core/v1"

	"github.com/kubehenge/kubehenge/pkg/notify"
)

const (
	CredentialLabel        = "kubehenge.dev/user-credential"    //nolint:gosec // a label's name, not a credential
	CredentialClusterLabel = "kubehenge.dev/credential-cluster" //nolint:gosec // a label's name, not a credential
	// CredentialType is a type of its own, so the interface cannot make a Secret that Kubernetes or
	// Cluster API acts on.
	CredentialType   corev1.SecretType = "kubehenge.dev/user-credential"   //nolint:gosec // a Secret type, not a credential
	CredentialSetBy                    = "kubehenge.dev/credential-set-by" //nolint:gosec // an annotation's name, not a credential
	CredentialSetAt                    = "kubehenge.dev/credential-set-at" //nolint:gosec // an annotation's name, not a credential
	CreateRequestKey                   = "kubehenge.dev/create-request"
)

type CredentialPurpose struct {
	Name          string
	Keys          []string
	Optional      []string
	Appliance     bool
	ApplianceOnly bool
}

var credentialPurposes = []CredentialPurpose{
	{Name: "backup", Keys: []string{"accessKeyID", "secretAccessKey"}, Appliance: true},
	{Name: "dns01", Keys: []string{"token"}, Appliance: true},
	{Name: eabPurpose, Keys: []string{eabKey}},
	{Name: bgpPurpose, Keys: []string{passwordKey}},
	{Name: "gitops", Keys: []string{"username", "password"}},
	{Name: "oidc-client", Keys: []string{"clientSecret"}},
	{Name: purposeAlertsEmail, Keys: []string{passwordKey}},
	{Name: purposeAlertsWebhook, Keys: []string{urlKey}, Optional: []string{tokenKey}},
	{Name: purposeAlertsSlack, Keys: []string{urlKey}},
	{Name: purposeAlertsTeams, Keys: []string{urlKey}},
	{Name: purposeRemoteWrite, Keys: []string{secretKey}},
	{Name: purposeExternalAlertmanager, Keys: []string{secretKey}},
	{Name: notify.PurposeWebhook, Keys: []string{urlKey}, Appliance: true, ApplianceOnly: true},
	{Name: notify.PurposeNtfy, Keys: []string{urlKey}, Optional: []string{"token"}, Appliance: true, ApplianceOnly: true},
	{Name: notify.PurposeEmail, Keys: []string{"server", "from", "to"}, Optional: []string{usernameKey, passwordKey}, Appliance: true, ApplianceOnly: true},
}

func CredentialPurposes() []CredentialPurpose {
	return slices.Clone(credentialPurposes)
}

func CredentialPurposeNamed(name string) (CredentialPurpose, bool) {
	i := slices.IndexFunc(credentialPurposes, func(p CredentialPurpose) bool { return p.Name == name })
	if i < 0 {
		return logOutputPurpose(name)
	}
	return credentialPurposes[i], true
}

// CredentialName's dotted appliance-wide names cannot collide with Cluster API's <cluster>-<suffix>
// Secrets or the controller's kubehenge-<name> ones.
func CredentialName(cluster, purpose string) string {
	if cluster == "" {
		return "kubehenge-" + purpose
	}
	return cluster + "." + purpose
}
