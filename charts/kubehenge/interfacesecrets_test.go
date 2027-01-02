package kubehenge_test

import (
	"encoding/base64"
	"strings"
	"testing"

	"github.com/google/cel-go/cel"
	"sigs.k8s.io/yaml"
)

func secretAdmitted(t *testing.T, operation string, secret map[string]any) bool {
	t.Helper()
	return secretAdmittedIn(t, "default", operation, secret)
}

func secretAdmittedIn(t *testing.T, namespace, operation string, secret map[string]any) bool {
	t.Helper()
	var p admissionPolicy
	for doc := range strings.SplitSeq(helmTemplate(t, "templates/interface.yaml"), "\n---") {
		if err := yaml.Unmarshal([]byte(doc), &p); err != nil {
			t.Fatal(err)
		}
		if p.Kind == "ValidatingAdmissionPolicy" && strings.HasSuffix(p.Metadata.Name, "-credentials") {
			break
		}
	}
	env, err := cel.NewEnv(cel.Variable("object", cel.DynType), cel.Variable("oldObject", cel.DynType),
		cel.Variable("request", cel.DynType), cel.Variable("variables", cel.DynType))
	if err != nil {
		t.Fatal(err)
	}
	variables := map[string]any{}
	eval := func(expression string) any {
		ast, issues := env.Compile(expression)
		if issues.Err() != nil {
			t.Fatalf("%s: %v", expression, issues.Err())
		}
		program, err := env.Program(ast)
		if err != nil {
			t.Fatal(err)
		}
		got, _, err := program.Eval(map[string]any{
			"object": secret, "oldObject": secret, "variables": variables,
			"request": map[string]any{"operation": operation, "namespace": namespace},
		})
		if err != nil {
			t.Fatalf("%s: %v", expression, err)
		}
		return got.Value()
	}
	for _, v := range p.Spec.Variables {
		variables[v.Name] = eval(v.Expression)
	}
	if len(p.Spec.Validations) == 0 {
		t.Fatal("the chart has no policy on the interface's Secrets")
	}
	for _, v := range p.Spec.Validations {
		if admitted, ok := eval(v.Expression).(bool); !ok || !admitted {
			return false
		}
	}
	return true
}

func TestInterfaceCreatesButNeverChangesAClusterSpecSecret(t *testing.T) {
	t.Parallel()
	secret := func(name, kind string, labels map[string]any) map[string]any {
		return map[string]any{"type": kind, "metadata": map[string]any{"name": name, "labels": labels}, "data": map[string]any{"value": "dg=="}}
	}
	restored := map[string]any{"kubehenge.dev/restored-for": "web"}
	for _, c := range []struct {
		operation, name, kind string
		want                  bool
	}{
		{"CREATE", "web-backup-keys", "Opaque", true},
		{"CREATE", "web.ingress-ca", "kubernetes.io/tls", true},
		{"CREATE", "web-ca", "cluster.x-k8s.io/secret", true},
		{"UPDATE", "web-token", "Opaque", false},
		{"DELETE", "web-backup-keys", "Opaque", false},
		{"CREATE", "web-kubeconfig", "cluster.x-k8s.io/secret", false},
		{"CREATE", "web-credentials", "Opaque", false},
		{"CREATE", "web-sa", "kubernetes.io/service-account-token", false},
	} {
		labels := restored
		if c.operation == "DELETE" {
			labels = map[string]any{}
		}
		if got := secretAdmitted(t, c.operation, secret(c.name, c.kind, labels)); got != c.want {
			t.Errorf("%s %s of type %s admitted = %v, want %v", c.operation, c.name, c.kind, got, c.want)
		}
	}
	if secretAdmitted(t, "CREATE", secret("web-backup-keys", "Opaque", map[string]any{})) {
		t.Error("the interface creates a key that is not marked as restored")
	}
}

func TestInterfaceWritesALocationsSecretsOnlyInItsNamespace(t *testing.T) {
	t.Parallel()
	for name, want := range map[string]bool{"location-berlin": true, "location-berlin.ha": true, "location-berlin.other": false} {
		secret := map[string]any{"type": "Opaque", "metadata": map[string]any{"name": name, "labels": map[string]any{}}}
		if got := secretAdmittedIn(t, "kubehenge-system", "CREATE", secret); got != want {
			t.Errorf("%s admitted = %v, want %v", name, got, want)
		}
		if secretAdmitted(t, "CREATE", secret) {
			t.Errorf("%s admitted outside the interface's namespace", name)
		}
	}
}

func TestInterfaceRestoresNoSecretThatIsMadeAgain(t *testing.T) {
	t.Parallel()
	admitted := func(name string, labels map[string]any) bool {
		labels["kubehenge.dev/restored-for"] = "web"
		return secretAdmitted(t, "CREATE", map[string]any{"type": "Opaque", "metadata": map[string]any{"name": name, "labels": labels}})
	}
	labelled := map[string]any{"kubehenge.dev/cluster-name": "web"}
	for _, name := range []string{
		"web.proxmox-token", "web-kubeconfig", "web-talosconfig", "web-credentials", "web-proxmox", "web-kube-vip",
		"web-audit-policy", "web-health", "web-health-logs", "web-alerts", "web-backups", "web-restores", "web-nodes",
		"web-autoscaler", "web-headlamp-issuer", "web.backup", "web.log-siem",
	} {
		if admitted(name, map[string]any{}) || admitted(name, labelled) {
			t.Errorf("the interface may create %s", name)
		}
	}
	for _, name := range []string{
		"web-gitops", "web-backup-keys", "web-encryption", "web.ingress-ca", "web-ca", "web-cca", "web-etcd",
		"web-peer-etcd", "web-proxy", "web-sa", "web-token", "web-talos",
	} {
		if !admitted(name, map[string]any{}) {
			t.Errorf("the interface may not restore %s", name)
		}
	}
	if admitted("registry-login", map[string]any{}) || !admitted("registry-login", labelled) {
		t.Error("a Secret of the user's own is restored only with its cluster's label")
	}
}

func TestInterfaceReplacesOnlyAKeyThatHoldsNothingOrIsUnreadable(t *testing.T) {
	t.Parallel()
	secret := func(name, value string, annotations map[string]any) map[string]any {
		return map[string]any{
			"type":     "Opaque",
			"metadata": map[string]any{"name": name, "annotations": annotations, "labels": map[string]any{"kubehenge.dev/restored-for": "web"}},
			"data":     map[string]any{"encryption-config.yaml": value},
		}
	}
	unreadable := map[string]any{"kubehenge.dev/unreadable": "true"}
	if !secretAdmitted(t, "UPDATE", secret("web-encryption", "", map[string]any{})) ||
		!secretAdmitted(t, "UPDATE", secret("web.ingress-ca", "dg==", unreadable)) {
		t.Error("an empty or unreadable key cannot be restored")
	}
	if secretAdmitted(t, "UPDATE", secret("registry-login", "", unreadable)) || secretAdmitted(t, "UPDATE", secret("web-encryption", "dg==", map[string]any{})) {
		t.Error("the interface changes a Secret it may not")
	}
}

func TestInterfaceReplacesAKeyThatLacksAValueItsTypeNeeds(t *testing.T) {
	t.Parallel()
	key32, key31 := base64.StdEncoding.EncodeToString(make([]byte, 32)), base64.StdEncoding.EncodeToString(make([]byte, 31))
	backupKeys := func(ssec string) map[string]any {
		return map[string]any{"repository-password": "dg==", "etcd-snapshot-identity": "dg==", "sse-c-key": ssec}
	}
	for _, c := range []struct {
		name string
		data map[string]any
		want bool
	}{
		{"web-ca", map[string]any{"tls.crt": "dg==", "tls.key": ""}, true},
		{"web-ca", map[string]any{"tls.crt": "dg==", "tls.key": "dg=="}, false},
		{"web.ingress-ca", map[string]any{"tls.crt": "dg=="}, true},
		{"web-token", map[string]any{"other": "dg=="}, true},
		{"web-token", map[string]any{"value": "dg=="}, false},
		{"web-talos", map[string]any{"certs": "dg=="}, false},
		{"web-talos", map[string]any{"bundle": ""}, true},
		{"web-backup-keys", backupKeys(key32), false},
		{"web-backup-keys", backupKeys(key31), true},
	} {
		metadata := map[string]any{"name": c.name, "labels": map[string]any{"kubehenge.dev/restored-for": "web"}}
		secret := map[string]any{"type": "Opaque", "metadata": metadata, "data": c.data}
		if got := secretAdmitted(t, "UPDATE", secret); got != c.want {
			t.Errorf("UPDATE %s holding %v admitted = %v, want %v", c.name, c.data, got, c.want)
		}
	}
}

func TestInterfaceRestoresALabelledSecretOfAUsersOwnType(t *testing.T) {
	t.Parallel()
	for _, kind := range []string{"kubernetes.io/dockerconfigjson", "kubernetes.io/basic-auth", "kubernetes.io/ssh-auth"} {
		secret := func(labels map[string]any) map[string]any {
			labels["kubehenge.dev/restored-for"] = "web"
			return map[string]any{"type": kind, "metadata": map[string]any{"name": "registry-login", "labels": labels}}
		}
		if !secretAdmitted(t, "CREATE", secret(map[string]any{"kubehenge.dev/cluster-name": "web"})) {
			t.Errorf("a labelled Secret of type %s is not restored", kind)
		}
		if secretAdmitted(t, "CREATE", secret(map[string]any{})) {
			t.Errorf("a Secret of type %s is created without its cluster's label", kind)
		}
	}
}

func TestInterfaceRestoresALabelledSecretWhateverItsNameEndsWith(t *testing.T) {
	t.Parallel()
	for name, want := range map[string]bool{"db-backups": true, "shop.backup": true, "web-nodes": false, "web.log-siem": false} {
		labels := map[string]any{"kubehenge.dev/cluster-name": "web", "kubehenge.dev/restored-for": "web"}
		secret := map[string]any{"type": "Opaque", "metadata": map[string]any{"name": name, "labels": labels}}
		if got := secretAdmitted(t, "CREATE", secret); got != want {
			t.Errorf("%s admitted = %v, want %v", name, got, want)
		}
	}
}
