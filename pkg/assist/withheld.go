package assist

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
	"the shared services' push password, and removing their address and CA": {
		"GET /api/services/push",
		"DELETE /api/services",
	},
	"managing assistants": {
		"GET /api/assistants",
		"POST /api/assistants",
		"DELETE /api/assistants/{id}",
		"PUT /api/assistants/{id}/stopped",
		"PUT /api/assistants/{id}/ends",
		"PUT /api/assistants/{id}/key",
		"POST /api/assistants/stop",
		"POST /api/assistants/stop-all",
		"PUT /api/assistants/policy",
		"GET /api/assistants/consent/{id}",
		"POST /api/assistants/consent/{id}",
	},
	"an assistant's OAuth sign-in": {
		"/.well-known/",
		"/oauth/",
	},
	"needs an administrator's sign-in on that Proxmox VE, which an assistant never holds": {
		"GET /api/locations",
		"POST /api/locations/certificate",
		"POST /api/locations/form",
		"POST /api/locations",
		"PUT /api/locations/{id}",
		"DELETE /api/locations/{id}",
		"POST /api/locations/{id}/forget",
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
		"POST /api/assistants/requests/{id}/withdraw",
	},
	"for the updater's check": {
		"GET /api/health",
	},
	"for monitoring": {
		"GET /healthz",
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
