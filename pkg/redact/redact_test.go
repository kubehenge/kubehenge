package redact

import (
	"encoding/base64"
	"slices"
	"strings"
	"testing"
	"time"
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
		{`proxyconnect to http://user:hunter2@proxy.example.org:3128 failed`, `proxyconnect to http://user:[REDACTED]@proxy.example.org:3128 failed`},
		{`proxyconnect to https://abc123@proxy.example.org failed`, `proxyconnect to https://[REDACTED]@proxy.example.org failed`},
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
	lines := slices.Grow([]string{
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
	}, 32)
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
		if strings.Contains(got, "planted") || strings.Contains(got, "abc=") || !strings.Contains(got, Mark) && !strings.Contains(got, KeyLeftOut) {
			t.Errorf("%s: %q", name, got)
		}
		if strings.HasSuffix(in, "after") && !strings.HasSuffix(got, "after") {
			t.Errorf("%s: the line after the key is gone: %q", name, got)
		}
	}
}

func TestAnOpenKeyEndsAtTheFirstLineThatIsNotPartOfIt(t *testing.T) {
	t.Parallel()
	// Put together here so that no scanner takes a test value for a real one.
	begin := "-----BEGIN " + "PRIVATE KEY-----"
	const body = "MIIEplantedplantedplanted0123456789"
	after := "failed to load the certificate\nretrying\nstarted"
	for in, want := range map[string]string{
		"failed: " + begin + "\n" + after:                       KeyLeftOut + "\n" + after,
		begin + "\n" + body + "\nabc=\n" + after:                KeyLeftOut + "\n" + after,
		begin + "\n  \"" + body + "\",\n" + after:               KeyLeftOut + "\n" + after,
		begin + "\nProc-Type: 4,ENCRYPTED\n\n" + body:           KeyLeftOut,
		"t=1 " + begin + "\nt=2 " + body + "\nt=3 ab==\nt=4 ok": KeyLeftOut + "\nt=4 ok",
	} {
		if got := Text(in); got != want {
			t.Errorf("Text(%q) = %q, want %q", in, got, want)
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
		k.Add("MIIEplantedplanted")
	}
	k.Add("after")
	if got := strings.Join(k.Out, ","); got != KeyLeftOut+",after" {
		t.Errorf("got %q", got)
	}
}

func TestSecretsGoAndOrdinaryLinesStay(t *testing.T) {
	t.Parallel()
	// Put together here so that no scanner takes a test value for a real one.
	const s = "Zx9planted"
	slack := "https://hooks.slack" + ".com/services/"
	discord := "https://discord" + ".com/api/webhooks/"
	telegram := "https://api.telegram" + ".org/bot"
	begin := "-----BEGIN " + "PRIVATE KEY-----"
	hex := strings.Repeat("ab12", 16)
	chain := base64.StdEncoding.EncodeToString([]byte("-----BEGIN CERTIFICATE-----\nAAAA\n-----END CERTIFICATE-----\n" + begin + "\n" + s))
	taken := slices.Grow([]struct{ in, want string }{
		{`Post "` + slack + "T000/B000/" + s + `": dial tcp: timeout`, `Post "` + slack + `[REDACTED]": dial tcp: timeout`},
		{discord + "123/" + s, discord + Mark},
		{telegram + "123456:" + s + "/sendMessage", telegram + Mark},
		{"GET https://x.blob.core.windows.net/c?sv=2021&sig=" + s, "GET https://x.blob.core.windows.net/c?sv=2021&sig=" + Mark},
		{"GET https://s3.example/b?X-Amz-Signature=" + s, "GET https://s3.example/b?X-Amz-Signature=" + Mark},
		{"GET https://maps.example/a?key=" + s, "GET https://maps.example/a?key=" + Mark},
		{"Authorization: Bearer kubeconfig-u-abc12:" + s, "Authorization: Bearer " + Mark},
		{`{"auths":{"r.io":{"password":"` + s + `","auth":"dTpTRUNSRVQ="}}}`, `{"auths":{"r.io":{"password":"[REDACTED]","auth":"[REDACTED]"}}}`},
		{"password: pa;" + s, "password: " + Mark},
		{"password=ab&" + s, "password=" + Mark},
		{"KUBEHENGE_PASSPHRASE=" + s, "KUBEHENGE_PASSPHRASE=" + Mark},
		{"passphrase: " + s, "passphrase: " + Mark},
		{"SMTP_PASS: " + s, "SMTP_PASS: " + Mark},
		{"ADMIN_PASS=" + s, "ADMIN_PASS=" + Mark},
		{"--etcd-s3-secret-key " + s, "--etcd-s3-secret-key " + Mark},
		{"--node-token " + s, "--node-token " + Mark},
		{"k3s agent -t " + s, "k3s agent -t " + Mark},
		{"[upload-certs] Using certificate key:\n" + hex, "[upload-certs] Using certificate key:\n" + Mark},
		{"data: " + chain, "data: " + Mark},
	}, 32)
	for _, line := range []string{
		"Failed to watch *v1.Secret: failed to list *v1.Secret: secrets is forbidden",
		`failed to get token: Get "https://10.0.0.1:6443": EOF`,
		"token: context deadline exceeded",
		`secret="default/db-creds"`,
		"secretName: web-tls",
		`env secretName=\"web-tls\"`,
		"Created secret: kubehenge/web-kubeconfig",
		"secrets.go:12] syncing secret: default/db-creds",
		"token_manager.go:45] rotated",
		`"Secret":{"name":"x","namespace":"y"}`,
		"open /var/run/secrets/kubernetes.io/serviceaccount/token: no such file or directory",
		"automountServiceAccountToken: false",
		"tokenTTL: 24h0m0s",
		"--service-account-token-expiration=3600",
		"invalid bearer token",
		"failed: " + begin + " expected\nthe next line",
	} {
		taken = append(taken, struct{ in, want string }{line, line})
	}
	for _, tc := range taken {
		if got := Text(tc.in); got != tc.want {
			t.Errorf("Text(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}
}

func TestSecretsInCommandsAndFilesAreTakenOut(t *testing.T) {
	t.Parallel()
	for _, line := range []string{
		// Put together here so that no scanner takes a test value for a real one.
		"curl -u " + "admin:planted https://x", "curl -fsS --user=" + "admin:planted https://x",
		"echo planted | docker login -u u --password-stdin reg", "printf '%s' \"planted\" | helm registry login --password-stdin reg",
		"machine m login u password planted", "  password planted", `auth = "cGxhbnRlZDpwbGFudGVk"`, "pwd: planted",
		"https://m.example/write?token=planted", "https://am.example/?api_key=planted&x=1",
	} {
		if got := Text(line); strings.Contains(got, "planted") || strings.Contains(got, "cGxhbnRlZ") || !strings.Contains(got, Mark) {
			t.Errorf("Text(%q) = %q", line, got)
		}
	}
	for _, line := range []string{"pwd: /var/lib", "sort -u a:b", "enter your password", "PWD=$(pwd)", "?page=2&sortkey=a"} {
		if got := Text(line); got != line {
			t.Errorf("Text(%q) = %q", line, got)
		}
	}
	for _, c := range [][3]string{
		{"service-account-max-token-expiration", "24h", "24h"},
		{"secret-sync", "enabled", "enabled"},
		{"oidc-client-secret", "planted", Mark},
		{"url", "https://" + "planted@host/w", "https://" + Mark + "@host/w"},
		{"url", "https://u:" + "planted@host/w", "https://u:" + Mark + "@host/w"},
		{"repository", "ssh://git@host/r", "ssh://git@host/r"},
	} {
		if got := Field(c[0], c[1]); got != c[2] {
			t.Errorf("Field(%q, %q) = %q", c[0], c[1], got)
		}
	}
}

func TestAKeySplitOverWrappedOrPrefixedLines(t *testing.T) {
	t.Parallel()
	const body = "MIIEowIBAAKCAQEA0vx7agoebGcQSuuPiLJXZptN9nndrQmbXEps2aiAFbWhM78L"
	begin := "-----BEGIN " + "RSA PRIVATE KEY-----"
	prefixed := func(lines ...string) string {
		return "t INFO web-0 " + strings.Join(lines, "\nt INFO web-0 ")
	}
	encoded := base64.StdEncoding.EncodeToString([]byte(begin + "\n" + strings.Repeat(body+"\n", 3)))
	var chunks []string
	for chunk := range slices.Chunk([]byte(encoded), 60) {
		chunks = append(chunks, string(chunk))
	}
	for name, in := range map[string]string{
		"marker split":          "-----BEGIN RSA PRIVA\nTE KEY-----\n" + body + "\n" + body,
		"marker split, prefix":  prefixed("-----BEGIN RSA", "PRIVATE KEY-----", body, body),
		"dashes split":          begin[:len(begin)-3] + "\n---\n" + body,
		"blank line, prefix":    prefixed(begin, "Proc-Type: 4,ENCRYPTED", "", body, body),
		"base64 of key, prefix": prefixed(chunks...),
	} {
		if got := Text(in); strings.Contains(got, body[:16]) || strings.Contains(got, encoded[120:180]) {
			t.Errorf("%s: %q", name, got)
		}
	}
	for _, in := range []string{
		"-----BEGIN CERTIF\nICATE-----\nretrying",
		"see the --\nPRIVATE KEY docs",
		"expected -----BEGIN\nand got nothing",
	} {
		if got := Text(in); got != in {
			t.Errorf("Text(%q) = %q", in, got)
		}
	}
	after := prefixed(chunks...) + "\nt INFO web-0 done"
	if got := Text(after); !strings.HasSuffix(got, "web-0 done") {
		t.Errorf("the line after a wrapped key: %q", got)
	}
}

func TestALongLineOfDashesIsReadInLinearTime(t *testing.T) {
	t.Parallel()
	dashes := strings.Repeat("-", 1<<20)
	start := time.Now()
	var k Lines
	k.Add(dashes)
	k.Add(dashes)
	if took := time.Since(start); took > 20*time.Second {
		t.Fatalf("two lines of 1 MiB took %s", took)
	}
}
