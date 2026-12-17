package kubehenge_test

import (
	"fmt"
	"testing"
)

func TestGitOpsTakesNamesGitTakes(t *testing.T) {
	t.Parallel()
	class := renderClass(t, "kubeadm.yaml")
	check := func(what, repository string, ok bool) {
		t.Helper()
		value := `{"enabled":true,"engine":"argocd","repository":{"url":"https://git.example.org/a.git",` + repository + `}}`
		if errs := validateVariable(t, class.variables["gitops"], jsonValue(t, value), nil); (len(errs) == 0) != ok {
			t.Errorf("%s: errors %v, want accepted %v", what, errs, ok)
		}
	}
	for what, path := range map[string]string{"a space": "clusters/my prod", "Unicode": "clusters/zürich", "plain": "clusters/web", "the root": "."} {
		check(what, fmt.Sprintf(`"path":%q`, path), true)
	}
	for what, path := range map[string]string{"a way out": "a/../b", "a newline": "a\nb", "a tab": "a\tb"} {
		check(what, fmt.Sprintf(`"path":%q`, path), false)
	}
	for _, revision := range []string{"main", "release+hotfix", "feature/ü", "refs/tags/v1", "v1.0", "a@b", "@x"} {
		check(revision, fmt.Sprintf(`"revision":%q`, revision), true)
	}
	for _, revision := range []string{"my branch", "a..b", "a~1", "a^", "a:b", "a?", "a*", "a[b", "a\\b", ".hidden", "a/.b", "a.lock", "a.lock/b", "a//b", "/a", "a/", "a.", "@", "a@{b", "a\nb"} {
		check(revision, fmt.Sprintf(`"revision":%q`, revision), false)
	}
	admins := func(group string) []any { return []any{group} }
	for group, ok := range map[string]bool{"Platform Admins, EU": true, "ops": true, "a\nb": false, "a\"b": false} {
		value := map[string]any{"enabled": true, "engine": "argocd", "repository": map[string]any{"url": "https://git.example.org/a.git"}, "admins": admins(group)}
		if errs := validateVariable(t, class.variables["gitops"], value, nil); (len(errs) == 0) != ok {
			t.Errorf("admin group %q: errors %v, want accepted %v", group, errs, ok)
		}
	}
}
