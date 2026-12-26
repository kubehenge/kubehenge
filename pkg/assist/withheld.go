package assist

// Withheld are the routes of the interface no tool serves, each with why.
var Withheld = byRoute(map[string][]string{
	"sign-in": {
		"GET /api/realms",
		"POST /api/session",
		"POST /api/session/second-factor",
		"POST /api/session/token",
		"GET /api/openid/start",
		"GET /api/openid/callback",
		"DELETE /api/session",
	},
	"managing assistants": {
		"GET /api/assistants",
		"POST /api/assistants",
		"PUT /api/assistants/{id}/switches",
		"DELETE /api/assistants/{id}",
		"PUT /api/assistants/{id}/stopped",
		"PUT /api/assistants/{id}/ends",
		"PUT /api/assistants/{id}/key",
		"POST /api/assistants/stop",
		"POST /api/assistants/stop-all",
		"PUT /api/assistants/policy",
		"GET /api/assistants/consent/{id}",
		"POST /api/assistants/consent/{id}",
		"PUT /api/clusters/{namespace}/{name}/assistants",
	},
	"an assistant's OAuth sign-in": {
		"/.well-known/",
		"/oauth/",
	},
	"for the interface's pages": {
		"GET /api/session",
		"GET /api/upgrade",
		"GET /api/events",
		"GET /api/assistants/actions",
		"GET /api/credentials/{purpose}",
		"GET /api/clusters/{namespace}/{name}/credentials/{purpose}",
		"POST /api/clusters/{namespace}/{name}/problem",
		"POST /api/setup/problem",
		"POST /api/appliance/etcd-backups/warning/dismissal",
		"/api/",
		"/",
	},
	"a person's decision": {
		"GET /api/assistants/requests",
		"GET /api/assistants/requests/{id}",
		"POST /api/assistants/requests/{id}/approve",
		"POST /api/assistants/requests/{id}/refuse",
		"POST /api/assistants/requests/{id}/ask-again",
		"POST /api/assistants/requests/{id}/withdraw",
	},
	"for the updater's check": {
		"GET /api/health",
	},
	"for monitoring": {
		"GET /healthz",
	},
	"API tokens": {
		"GET /api/tokens",
		"POST /api/tokens",
		"DELETE /api/tokens/{name}",
		"PUT /api/appliance/upgrades/management",
		"POST /api/appliance/upgrades/management/token",
	},
	"storing a credential": {
		"PUT /api/credentials/{purpose}",
		"DELETE /api/credentials/{purpose}",
		"PUT /api/clusters/{namespace}/{name}/credentials/{purpose}",
		"DELETE /api/clusters/{namespace}/{name}/credentials/{purpose}",
	},
	"keys": {
		"POST /api/appliance/spec-key/rotation",
	},
	"certificates": {
		"GET /api/clusters/{namespace}/{name}/certificates/ca",
		"GET /api/appliance/certificate",
		"PUT /api/appliance/certificate",
		"POST /api/appliance/certificate/self-signed",
		"POST /api/appliance/certificate/appliance-ca",
		"PUT /api/appliance/certificate/address",
		"DELETE /api/appliance/certificate",
		"PUT /api/appliance/certificate/acme",
		"POST /api/appliance/certificate/acme/order",
		"GET /api/appliance/certificate/acme/providers",
	},
	"accepting upgrade findings": {
		"POST /api/clusters/{namespace}/{name}/upgrade-checks/accept",
	},
	"state passphrase": {
		"PUT /api/setup/state-passphrase",
	},
	"support bundles": {
		"GET /api/clusters/{namespace}/{name}/support-bundle",
		"GET /api/setup/management-bundle",
	},
	"talosconfig": {
		"GET /api/clusters/{namespace}/{name}/talosconfig",
	},
	"admin kubeconfig and talosconfig": {
		"POST /api/setup/credential",
	},
	"etcd snapshot download": {
		"GET /api/clusters/{namespace}/{name}/etcd-snapshots/{snapshot}",
	},
	"export": {
		"GET /api/clusters/{namespace}/{name}/spec",
		"POST /api/appliance/export",
	},
	"import": {
		"POST /api/appliance/import",
	},
	"first setup and its take-over": {
		"POST /api/setup/take-over",
		"POST /api/setup/cancel",
	},
	"removing the management cluster": {
		"POST /api/setup/remove",
	},
	"recovering the management cluster": {
		"POST /api/appliance/etcd-backups/snapshots/{name}/restore",
		"POST /api/appliance/etcd-backups/snapshots/{name}/recreate",
		"POST /api/appliance/etcd-backups/recover",
	},
})

func byRoute(reasons map[string][]string) map[string]string {
	routes := map[string]string{}
	for why, patterns := range reasons {
		for _, pattern := range patterns {
			routes[pattern] = why
		}
	}
	return routes
}
