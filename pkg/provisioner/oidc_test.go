package provisioner

import (
	"context"
	"strings"
	"testing"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
)

func TestValidatorHoldsTheOIDCVariableToTheInterfacesRules(t *testing.T) {
	t.Parallel()
	hooks, _ := hooksFor(t)
	v := &ClusterValidator{Hooks: hooks}
	const two = `[{"issuerURL":"https://a.example","clientID":"k"},{"issuerURL":"https://b.example","clientID":"k"}]`
	for name, c := range map[string]struct{ value, want string }{
		"two providers": {two, ""},
		"duplicate issuer": {
			`[{"issuerURL":"https://a.example","clientID":"k"},{"issuerURL":"https://a.example","clientID":"k"}]`, "listed twice",
		},
		"issuer with a query": {
			`[{"issuerURL":"https://a.example/?x=1","clientID":"k"}]`, "without query",
		},
		"claim names of Auth0 and Keycloak": {
			`[{"issuerURL":"https://a.example","clientID":"k","usernameClaim":"https://a.example/user","groupsClaim":"realm-roles"}]`, "",
		},
		"claim with a bracket": {
			`[{"issuerURL":"https://a.example","clientID":"k","groupsClaim":"a]b"}]`, "claim name",
		},
		"claim with a comma": {
			`[{"issuerURL":"https://a.example","clientID":"k","usernameClaim":"a,b"}]`, "claim name",
		},
		"claim with a space": {
			`[{"issuerURL":"https://a.example","clientID":"k","groupsClaim":"my groups"}]`, "claim name",
		},
		"issuer with an empty query": {
			`[{"issuerURL":"https://a.example/?","clientID":"k"}]`, "without query",
		},
		"CA without PEM": {
			`[{"issuerURL":"https://a.example","clientID":"k","certificateAuthority":"not a certificate"}]`, "no PEM certificate",
		},
	} {
		created := withAddons(cluster(), map[string]string{"oidc": c.value})
		_, createErr := v.ValidateCreate(context.Background(), created)
		_, updateErr := v.ValidateUpdate(context.Background(), cluster(), created)
		for op, err := range map[string]error{"create": createErr, "update": updateErr} {
			switch {
			case c.want == "" && err != nil && strings.Contains(err.Error(), "oidc"):
				t.Errorf("%s %s: refused: %v", name, op, err)
			case c.want != "" && (!apierrors.IsInvalid(err) || !strings.Contains(err.Error(), c.want)):
				t.Errorf("%s %s: %v, want a refusal with %q", name, op, err, c.want)
			}
		}
	}
}
