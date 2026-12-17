package provisioner

import (
	"slices"

	corev1 "k8s.io/api/core/v1"

	"github.com/kubehenge/kubehenge/pkg/notify"
)

// User credentials are the secrets people type into the interface for what reaches a service
// outside the clusters: a backup target's keys, a DNS provider's API token, a private Git
// repository's token, an identity provider's client secret. The interface keeps each in a Secret of
// its namespace, and the chart's admission policy (kubehenge-interface-credentials) holds the
// interface's own account to those Secrets alone, so it can neither write nor delete a cluster's
// kubeconfig, CA or Proxmox VE token.
const (
	// CredentialLabel marks a Secret as a user credential. Its value is the credential's purpose.
	CredentialLabel = "kubehenge.dev/user-credential" //nolint:gosec // a label's name, not a credential
	// CredentialClusterLabel names the cluster a credential belongs to, beside it in its namespace.
	// A credential without it serves every cluster of the appliance.
	CredentialClusterLabel = "kubehenge.dev/credential-cluster" //nolint:gosec // a label's name, not a credential
	// CredentialType is every user credential's Secret type. A type of its own keeps the interface
	// from making a Secret that Kubernetes or Cluster API acts on, such as a ServiceAccount token
	// or a ClusterResourceSet's resources.
	CredentialType corev1.SecretType = "kubehenge.dev/user-credential" //nolint:gosec // a Secret type, not a credential
	// CredentialSetBy and CredentialSetAt record the Proxmox VE user who last stored a credential,
	// and when (RFC 3339, UTC).
	CredentialSetBy = "kubehenge.dev/credential-set-by" //nolint:gosec // an annotation's name, not a credential
	CredentialSetAt = "kubehenge.dev/credential-set-at" //nolint:gosec // an annotation's name, not a credential
	// CreateRequestKey names the create request that stored a credential ahead of its cluster: a
	// label on the Secret, an annotation on the Cluster that request made. Only a Secret so marked
	// is adopted by the Cluster with the same mark, or deleted when that Cluster never came. A
	// credential made any other way, as with kubectl, is the user's own and left alone.
	CreateRequestKey = "kubehenge.dev/create-request"
)

// CredentialPurpose is what a user credential is for, and the values it holds.
type CredentialPurpose struct {
	Name string
	// Keys are the Secret's data keys, every one of them required, and Optional those it may hold
	// besides.
	Keys     []string
	Optional []string
	// Appliance tells whether an administrator may also store one for every cluster, and
	// ApplianceOnly that only such a one exists.
	Appliance     bool
	ApplianceOnly bool
}

// credentialPurposes are those the chart's admission policy lets the interface store. The two lists
// change together.
var credentialPurposes = []CredentialPurpose{
	{Name: "backup", Keys: []string{"accessKeyID", "secretAccessKey"}, Appliance: true},
	{Name: "dns01", Keys: []string{"token"}, Appliance: true},
	// One ACME account's key is no other cluster's, so there is none for every cluster.
	{Name: eabPurpose, Keys: []string{eabKey}},
	// The password of a cluster's BGP sessions, the same for every router.
	{Name: bgpPurpose, Keys: []string{passwordKey}},
	{Name: "gitops", Keys: []string{"username", "password"}},
	{Name: "oidc-client", Keys: []string{"clientSecret"}},
	// What the monitoring add-on sends alerts and samples with. The controller copies each into the
	// workload cluster's monitoring namespace.
	{Name: purposeAlertsEmail, Keys: []string{passwordKey}},
	{Name: purposeAlertsWebhook, Keys: []string{urlKey}, Optional: []string{tokenKey}},
	{Name: purposeAlertsSlack, Keys: []string{urlKey}},
	{Name: purposeAlertsTeams, Keys: []string{urlKey}},
	{Name: purposeRemoteWrite, Keys: []string{secretKey}},
	{Name: purposeExternalAlertmanager, Keys: []string{secretKey}},
	// Where the appliance sends what needs a look (pkg/notify).
	{Name: notify.PurposeWebhook, Keys: []string{urlKey}, Appliance: true, ApplianceOnly: true},
	{Name: notify.PurposeNtfy, Keys: []string{urlKey}, Optional: []string{"token"}, Appliance: true, ApplianceOnly: true},
	{Name: notify.PurposeEmail, Keys: []string{"server", "from", "to"}, Optional: []string{usernameKey, passwordKey}, Appliance: true, ApplianceOnly: true},
}

// CredentialPurposes lists every purpose a user credential may have.
func CredentialPurposes() []CredentialPurpose {
	return slices.Clone(credentialPurposes)
}

// CredentialPurposeNamed finds a purpose by its name.
func CredentialPurposeNamed(name string) (CredentialPurpose, bool) {
	i := slices.IndexFunc(credentialPurposes, func(p CredentialPurpose) bool { return p.Name == name })
	if i < 0 {
		return logOutputPurpose(name)
	}
	return credentialPurposes[i], true
}

// CredentialName is the Secret of a cluster's credential, or with no cluster, of the appliance-wide
// one. Only the first holds a dot: no cluster's credential can take an appliance-wide one's name,
// and since a purpose holds none, a name tells its cluster and purpose apart. Cluster API and the
// controller name a cluster's Secrets <cluster>-<suffix>, and the controller a namespace's own
// kubehenge-<name>; no purpose is one of those suffixes or names, so the interface cannot take the
// name of a Secret either of them is yet to make. The controller's own
// <cluster>.ingress-ca and <cluster>.proxmox-token are dotted so that no other cluster's name can
// reach them, and no purpose is named so.
func CredentialName(cluster, purpose string) string {
	if cluster == "" {
		return "kubehenge-" + purpose
	}
	return cluster + "." + purpose
}
