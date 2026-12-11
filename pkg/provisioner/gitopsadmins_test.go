package provisioner

import "testing"

func TestArgoCDAdminGroupsAreCSVFields(t *testing.T) {
	t.Parallel()
	state := &gitOpsState{provider: &OIDCProvider{IssuerURL: "https://id.example.org", ClientID: "kubernetes", GroupsClaim: "roles"}}
	values := func(group string) (map[string]any, error) {
		g := &GitOps{Enabled: true, Admins: []string{group}, Repository: GitRepository{URL: "https://git.example.org/a/b.git"}}
		return argoCDValues(nil, g, state)
	}
	v, err := values("Platform Admins, EU")
	if err != nil {
		t.Fatal(err)
	}
	if got, want := lookup[string](t, v, "configs", "rbac", "policy.csv"), "g, \"Platform Admins, EU\", role:admin\n"; got != want {
		t.Errorf("policy.csv = %q, want %q", got, want)
	}
	for _, group := range []string{"a\nb", "a\"b", "a\rb"} {
		if _, err := values(group); err == nil {
			t.Errorf("group %q is taken", group)
		}
	}
}
