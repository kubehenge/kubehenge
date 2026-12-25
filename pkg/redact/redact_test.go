package redact

import (
	"strings"
	"testing"
)

func TestLine(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct{ in, want string }{
		{`{"msg":"x","password":"hunter2","cluster":"web"}`, `{"msg":"x","password":"[REDACTED]","cluster":"web"}`},
		{`rootPassword: hunter2`, `rootPassword: [REDACTED]`},
		{`kubeadm join 192.0.2.10:6443 --token abcdef.0123456789abcdef --discovery-token-ca-cert-hash sha256:00`, `kubeadm join 192.0.2.10:6443 --token [REDACTED] --discovery-token-ca-cert-hash sha256:00`},
		{`using bootstrap token abcdef.0123456789abcdef now`, `using bootstrap token [REDACTED] now`},
		{`Authorization: Bearer eyJhbGciOi.abc.def`, `Authorization: Bearer [REDACTED]`},
		{`PVEAPIToken=kubehenge@pve!cluster=0f1e2d3c-aaaa-bbbb-cccc-0123456789ab`, `PVEAPIToken=[REDACTED]`},
		{`-----BEGIN RSA PRIVATE KEY-----`, Mark},
		{`machine web-cp-1 is ready`, `machine web-cp-1 is ready`},
	} {
		if got := Line(tc.in); got != tc.want {
			t.Errorf("Line(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}
}

func TestObject(t *testing.T) {
	t.Parallel()
	o := map[string]any{
		"spec": map[string]any{ //nolint:gosec // the test's own secrets, looked for where they must not be
			"secretName": "web-kubeconfig",
			"token":      "abc",
			"values":     "rancher:\n  bootstrapPassword: s3cret\n  hostname: rancher.example\n",
			"list":       []any{map[string]any{"apiKey": "k", "name": "x"}},
		},
		"status": map[string]any{"talosConfig": "context: web\n", "ready": true},
	}
	Object(o)
	spec := as[map[string]any](t, o["spec"])
	status := as[map[string]any](t, o["status"])
	if spec["secretName"] != "web-kubeconfig" {
		t.Errorf("a reference to a secret was taken out: %v", spec["secretName"])
	}
	if spec["token"] != Mark || status["talosConfig"] != Mark {
		t.Errorf("a secret stayed: %v, %v", spec["token"], status["talosConfig"])
	}
	if v := as[string](t, spec["values"]); strings.Contains(v, "s3cret") || !strings.Contains(v, "rancher.example") {
		t.Errorf("values = %q", v)
	}
	item := as[map[string]any](t, as[[]any](t, spec["list"])[0])
	if item["apiKey"] != Mark || item["name"] != "x" {
		t.Errorf("list item = %v", item)
	}
	if !as[bool](t, status["ready"]) {
		t.Error("a field that is no secret changed")
	}
}

func as[T any](t *testing.T, v any) T {
	t.Helper()
	got, ok := v.(T)
	if !ok {
		t.Fatalf("%v is a %T", v, v)
	}
	return got
}

func TestLineTakesShapedSecretsOut(t *testing.T) {
	t.Parallel()
	const planted = "Zx9planted"
	// Put together here so that no scanner takes a test value for a real one.
	shapes := map[string]string{
		"jwt":    "eyJ" + planted + ".eyJ" + planted + ".sig",
		"github": "ghp_" + planted + strings.Repeat("a1", 18),
		"gitlab": "glpat-" + planted + strings.Repeat("b2", 10),
		"aws":    "AKIA" + "PLANTEDPLANTED12",
		"slack":  "xoxb-" + planted + "-123456",
		"api":    "sk-" + planted + strings.Repeat("c3", 10),
		"k3s":    "K10" + strings.Repeat("ab", 32) + "::server:" + planted,
		"pem":    "LS0tLS1CRUdJTiBSU0Eg" + planted,
	}
	lines := []string{
		`E1225 10:00:00.1 1 reflector.go:1] "Failed" err="password=Zx9planted"`,
		`level=error msg="login failed" password='Zx9planted and more'`,
		`{"level":"info","msg":"env DB_PASSWORD=\"Zx9planted\""}`,
		`{"msg":"body {\"client_secret\":\"Zx9planted\"}"}`,
		`    client-key-data: Zx9planted`,
		`tls.key: Zx9planted`,
		`x-api-key: Zx9planted`,
		`DefaultEndpointsProtocol=https;AccountName=a;AccountKey=Zx9planted;`,
		`Server=db;Uid=sa;Pwd=Zx9planted;`,
		`redis-server --requirepass Zx9planted`,
		"dial postgres://app:" + planted + "@db.web.svc:5432/app: timeout",
		"redis://:" + planted + "@cache:6379",
		"mongodb+srv://root:" + planted + "@mongo.example/admin",
		`fatal: could not read from https://Zx9planted0123456789abcd@github.com/a/b`,
		`app:Zx9planted@tcp(mysql:3306)/shop`,
		`Authorization: Basic Zx9planted`,
		`Cookie: PVEAuthCookie=PVE:root@pam:Zx9planted`,
		`I1225 kubelet.go:1] join with --token Zx9planted`,
	}
	for name, shape := range shapes {
		lines = append(lines, "value of "+name+" is "+shape+" end")
	}
	for _, line := range lines {
		got := Line(line)
		if strings.Contains(got, planted) || strings.Contains(got, "PLANTEDPLANTED") || !strings.Contains(got, Mark) {
			t.Errorf("Line(%q) = %q", line, got)
		}
	}
}

func TestTextTakesPrivateKeysOut(t *testing.T) {
	t.Parallel()
	const body = "MIIEplantedplantedplanted0123456789"
	// Put together here so that no scanner takes a test value for a real one.
	begin, end := "-----BEGIN "+"OPENSSH PRIVATE KEY-----", "-----END "+"OPENSSH PRIVATE KEY-----"
	for name, in := range map[string]string{
		"whole":    "before\n" + begin + "\n" + body + "\nabc=\n" + end + "\nafter",
		"no end":   "before\n" + begin + "\n" + body,
		"no start": "before:\n2026-12-25T10:00:00Z " + body + "\n2026-12-25T10:00:00Z abc=\n" + end + "\nafter",
		"one line": `before "` + begin + `\n` + body + `\n` + end + `"`,
	} {
		got := Text(in)
		if strings.Contains(got, "planted") || strings.Contains(got, "abc=") || !strings.Contains(got, Mark) {
			t.Errorf("%s: %q", name, got)
		}
		if strings.HasSuffix(in, "after") && !strings.HasSuffix(got, "after") {
			t.Errorf("%s: the line after the key is gone: %q", name, got)
		}
	}
}

func TestLineKeepsNearMisses(t *testing.T) {
	t.Parallel()
	digest := "sha256:" + strings.Repeat("4f53", 16)
	for _, line := range []string{
		`Successfully pulled image "registry.k8s.io/pause:3.10" in 1.2s`,
		`Pulling image "ghcr.io/external-secrets/external-secrets:v0.10.4"`,
		`image docker.io/bitnami/sealed-secrets:0.27.1@` + digest + ` present`,
		`Back-off pulling image "quay.io/app/token:latest"`,
		"resolved oci://registry.example:5000/charts/web@" + digest,
		`uid=0f1e2d3c-aaaa-bbbb-cccc-0123456789ab resourceVersion="184467"`,
		`secret "web-tls" not found`,
		`dial tcp 192.0.2.10:6443: connect: connection refused`,
		`GET https://10.0.0.1:443/api/v1/namespaces/kube-system/pods?limit=500`,
		`Cloning ssh://git@github.com/kubehenge/kubehenge`,
		`client-key: /var/lib/kubelet/pki/kubelet.key`,
		`certificate-authority-data: LS0tLS1CRUdJTiBDRVJUSUZJQ0FURS0tLS0t`,
		`Created pod: task-scheduler-7d4b9c8f6d-abcde`,
	} {
		if got := Line(line); got != line {
			t.Errorf("Line(%q) = %q", line, got)
		}
	}
}

func TestLinesBoundAnUnterminatedKey(t *testing.T) {
	t.Parallel()
	var k Lines
	k.Add("-----BEGIN " + "PRIVATE KEY-----")
	for range maxKeyLines {
		k.Add("MIIEplanted")
	}
	k.Add("after")
	if got := strings.Join(k.Out, ","); got != Mark+",after" {
		t.Errorf("got %q", got)
	}
}
