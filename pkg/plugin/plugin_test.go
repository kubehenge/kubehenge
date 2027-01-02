package plugin

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"crypto/ed25519"
	"errors"
	"fmt"
	"os"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"gopkg.in/yaml.v3"

	"github.com/kubehenge/kubehenge/pkg/signature"
)

var digest64 = strings.Repeat("a", 64)

// filled is what new writes, with the author's own values in.
func filled(tb testing.TB) string {
	tb.Helper()
	raw, err := New("acme.podview")
	if err != nil {
		tb.Fatal(err)
	}
	return strings.NewReplacer("TITLE", "Podview", "DESCRIPTION", "Shows pods.", "LICENSE", "Apache-2.0", "DIGEST", digest64).
		Replace(string(raw))
}

func TestNewPassesTheCheckOnceFilledIn(t *testing.T) {
	t.Parallel()
	if _, faults := Check([]byte(filled(t)), Outside); len(faults) > 0 {
		t.Fatal(faults)
	}
	raw, err := New("acme.podview")
	if err != nil {
		t.Fatal(err)
	}
	if _, faults := Check(raw, Outside); len(faults) == 0 {
		t.Fatal("a file without the author's values passed")
	}
	if _, err = New("kubehenge.podview"); err == nil {
		t.Fatal("a reserved name was written")
	}
}

func manyKeys(n int) string {
	var b strings.Builder
	for i := range n {
		fmt.Fprintf(&b, "k%d: 1, ", i)
	}
	return b.String()
}

func TestCheckSaysEachFaultAtItsField(t *testing.T) {
	t.Parallel()
	settings := func(s string) [2]string { return [2]string{"values: {}", "values: {}\n  settings: " + s} }
	for name, c := range map[string]struct {
		change [2]string
		want   string
	}{
		"secret in a list":   {settings("{type: object, properties: {logins: {type: array, items: {type: string, x-kubehenge-secret: true}}}}"), "only a setting of its own"},
		"unknown field":      {[2]string{"title:", "summary: x\ntitle:"}, "summary: unknown field, at line 8"},
		"nested unknown":     {[2]string{"values: {}", "vales: {}"}, "addon.charts[0].vales: unknown field"},
		"newer format":       {[2]string{"v1beta1", "v2\nshiny: true"}, "apiVersion: "},
		"kind":               {[2]string{"PluginFile", "Plugin"}, "kind: "},
		"wrong type":         {[2]string{"values: {}", "values: 3"}, "addon.charts[0].values: must be a map"},
		"reserved name":      {[2]string{"acme.", "kubehenge."}, "name: names starting with kubehenge."},
		"version":            {[2]string{"0.1.0", "v0.1"}, "version: "},
		"requires":           {[2]string{">=0.9.0", "0.9.0"}, "requires: "},
		"no digest":          {[2]string{"1.0.0@sha256:" + digest64, "1.0.0"}, "addon.charts[0].version: "},
		"reserved release":   {[2]string{"release: podview", "release: cilium"}, "addon.charts[0].release: cilium is reserved"},
		"reserved namespace": {[2]string{"namespace: podview", "namespace: kube-system"}, "addon.charts[0].namespace: "},
		"repository":         {[2]string{"oci://", "http://"}, "addon.charts[0].repository: "},
		"chart name":         {[2]string{"chart: podview", "chart: ../x"}, "addon.charts[0].chart: "},
		"ref outside": {
			settings(`{type: object, properties: {a: {$ref: "https://example.com/s.json"}}}`),
			"addon.settings.properties.a.$ref: ",
		},
		"ref to a file":   {settings(`{type: object, allOf: [{$ref: "other.json"}]}`), "addon.settings.allOf[0].$ref: "},
		"pins":            {[2]string{"addon:", "pins: {}\naddon:"}, "pins: only official plugins"},
		"provider":        {[2]string{"addon:", "provider: {}\naddon:"}, "provider: only official plugins"},
		"empty range":     {[2]string{">=0.9.0", ">=0.9.0 <0.9.0"}, "requires: "},
		"version range":   {[2]string{"1.0.0@", "1.x@"}, "addon.charts[0].version: "},
		"version word":    {[2]string{"1.0.0@", "latest@"}, "addon.charts[0].version: "},
		"negative memory": {[2]string{"values: {}", "values: {}\n  resources: {memory: -1Gi}"}, "addon.resources.memory: "},
		"too large":       {[2]string{"title:", "#" + strings.Repeat("x", maxFile) + "\ntitle:"}, "larger than 1 MiB"},
		"aliased text": {
			settings("{type: object, x: &s " + strings.Repeat("s", 100_000) + ", y: [" + strings.Repeat("*s, ", 100) + "]}"),
			"aliases",
		},
		"aliased fields": {
			[2]string{"values: {}", "values: {}\n    - &c {" + manyKeys(2000) + "}" + strings.Repeat("\n    - *c", 2000)},
			"aliases",
		},
		"a cycle":       {settings("&a {type: object, x: *a}"), "aliases"},
		"slot":          {[2]string{"values: {}", "values: {}\n  slot: dashboard"}, "addon.open: "},
		"two documents": {[2]string{"values: {}", "values: {}\n---\na: 1"}, "one YAML document"},
	} {
		_, faults := Check([]byte(strings.Replace(filled(t), c.change[0], c.change[1], 1)), Outside)
		all := make([]string, len(faults))
		for i, f := range faults {
			all[i] = f.String()
		}
		if !strings.Contains(strings.Join(all, "\n"), c.want) {
			t.Errorf("%s: faults %q, want %q", name, all, c.want)
		}
	}
	local := settings(`{type: object, $defs: {s: {type: string}}, properties: {$ref: {$ref: "#/$defs/s"}}}`)
	if _, faults := Check([]byte(strings.Replace(filled(t), local[0], local[1], 1)), Outside); len(faults) > 0 {
		t.Errorf("a reference inside the schema: %v", faults)
	}
}

// The official plugin that moves the built-in versions takes their entries as the chart writes them.
func TestPinsTakeEveryBuiltInEntry(t *testing.T) {
	t.Parallel()
	raw, err := os.ReadFile("../../charts/kubehenge/values.yaml")
	if err != nil {
		t.Fatal(err)
	}
	var values struct {
		Addons map[string]any `yaml:"addons"`
	}
	if err = yaml.Unmarshal(raw, &values); err != nil {
		t.Fatal(err)
	}
	for key := range values.Addons {
		if !slices.Contains(pinKeys, key) {
			t.Errorf("pinKeys lacks %s", key)
		}
	}
	file, err := yaml.Marshal(map[string]any{
		"apiVersion": APIVersion, "kind": fileKind, "name": "kubehenge.addons", "version": "1.0.0",
		"requires": ">=0.9.0", "title": "a", "description": "a", "license": "a", "pins": values.Addons,
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, faults := Check(file, Official); len(faults) > 0 {
		t.Fatal(faults)
	}
}

func TestProviderKeysAreTheModules(t *testing.T) {
	t.Parallel()
	raw, err := os.ReadFile("../../management-cluster/variables.tf")
	if err != nil {
		t.Fatal(err)
	}
	for _, key := range append(slices.Clone(versionKeys), imageKeys...) {
		if !regexp.MustCompile(`\b` + regexp.QuoteMeta(key) + `\b`).Match(raw) {
			t.Errorf("the module has no %s", key)
		}
	}
	file := "apiVersion: " + APIVersion + "\nkind: PluginFile\nname: kubehenge.talos\nversion: 1.0.0\n" +
		"requires: \">=0.9.0\"\ntitle: a\ndescription: a\nlicense: a\nprovider:\n" +
		"  versions: {talos: v1.14.0}\n  images: {ControlPlaneProvider/talos: \"x/y@sha256:" + digest64 + "\"}\n" +
		"  releases:\n    v1.34.1+rke2r1: {file: " + digest64 + ", script: " + digest64 + "}\n" +
		"    v1.14.0: {imager: \"sha256:" + digest64 + "\", installerBase: \"sha256:" + digest64 + "\", extensions: \"sha256:" +
		digest64 + "\", guestAgent: \"1@sha256:" + digest64 + "\"}\n"
	if _, faults := Check([]byte(file), Official); len(faults) > 0 {
		t.Fatal(faults)
	}
}

func testKey(tb testing.TB) (ed25519.PrivateKey, []ed25519.PublicKey) {
	tb.Helper()
	pub, key, err := ed25519.GenerateKey(nil)
	if err != nil {
		tb.Fatal(err)
	}
	return key, []ed25519.PublicKey{pub}
}

func TestReadTakesOnlyThePublishersSignature(t *testing.T) {
	t.Parallel()
	key, trusted := testKey(t)
	_, others := testKey(t)
	raw := []byte(filled(t))
	signed := Sign(raw, key)
	if _, err := Read(raw, signature.Sign(raw, key), trusted, Outside); !errors.Is(err, ErrSignature) {
		t.Errorf("a signature made as a release's: %v", err)
	}
	if _, err := Read(raw, signed, trusted, Outside); err != nil {
		t.Fatal(err)
	}
	for _, err := range []error{
		second(Read(raw, signed, others, Outside)),
		second(Read(append(raw, ' '), signed, trusted, Outside)),
		second(ReadIndex(raw, signed, others, Outside)),
	} {
		if !errors.Is(err, ErrSignature) {
			t.Errorf("error %v, want %v", err, ErrSignature)
		}
	}
}

func TestANewerFormatStillSaysWhatItRequires(t *testing.T) {
	t.Parallel()
	newer := strings.Replace(filled(t), "title:", "summary: x\ntitle:", 1)
	f, faults := Check([]byte(newer), Outside)
	if len(faults) == 0 || f.Requires == "" || !f.Fits("99.0.0") || f.Fits("0.0.1") {
		t.Errorf("%+v %v", f, faults)
	}
}

func second[T any](_ T, err error) error { return err }

func index(serial, digest string) string {
	return "apiVersion: " + APIVersion + "\nkind: PluginIndexFile\nserial: " + serial +
		"\nexpires: 2030-01-01T00:00:00Z\nplugins:\n- name: acme.podview\n  publisher: Acme\n" +
		"  publicKey: AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA=\n  versions:\n" +
		"  - {version: 1.0.0, url: \"https://example.com/plugin.yaml\", sha256: " + digest + "}\n"
}

func TestIndex(t *testing.T) {
	t.Parallel()
	key, trusted := testKey(t)
	read := func(raw string) (*Index, error) {
		return ReadIndex([]byte(raw), Sign([]byte(raw), key), trusted, Outside)
	}
	held, err := read(index("2", digest64))
	if err != nil {
		t.Fatal(err)
	}
	for raw, want := range map[string]string{
		index("0", digest64):  "serial: ",
		index("no", digest64): "cannot be read",
	} {
		if _, got := read(raw); got == nil || !strings.Contains(got.Error(), want) {
			t.Errorf("error %v, want %q", got, want)
		}
	}
	newer := strings.Replace(index("1", digest64), "publisher: Acme", "publisher: Acme\n  shiny: 1", 1) + "shiny: 1\n"
	if got, readErr := read(newer); readErr != nil || len(got.Plugins) != 1 || len(got.Skipped) != 0 {
		t.Errorf("fields of a newer index: %+v %v", got, readErr)
	}
	for raw, want := range map[string]string{
		strings.Replace(index("1", digest64), "acme.", "kubehenge.", 1): "reserved",
		index("1", "abc"):                      "sha256: ",
		index("1", digest64) + "- name: [a]\n": "plugins[1]",
	} {
		got, readErr := read(raw)
		if readErr != nil {
			t.Fatal(readErr)
		}
		if _, warnings := Accept(nil, got); len(warnings) != 1 || !strings.Contains(warnings[0], want) {
			t.Errorf("warnings %v, want %q", warnings, want)
		}
	}
	if w := held.Warning(time.Date(2029, 1, 1, 0, 0, 0, 0, time.UTC)); w != "" {
		t.Errorf("warning before expiry: %s", w)
	}
	if held.Warning(time.Date(2031, 1, 1, 0, 0, 0, 0, time.UTC)) == "" {
		t.Error("no warning after expiry")
	}
	older, err := read(index("1", digest64))
	if err != nil {
		t.Fatal(err)
	}
	if got, warnings := Accept(held, older); got != held || len(warnings) != 1 {
		t.Errorf("an older serial: %v %v", got, warnings)
	}
	replaced, err := read(index("3", strings.Repeat("b", 64)))
	if err != nil {
		t.Fatal(err)
	}
	got, warnings := Accept(held, replaced)
	if got.Serial != 3 || got.Plugins[0].Versions[0].SHA256 != digest64 || len(warnings) != 1 {
		t.Errorf("a replaced version: %+v %v", got, warnings)
	}
	rekeyed, err := read(strings.Replace(index("3", digest64), "publicKey: A", "publicKey: B", 1))
	if err != nil {
		t.Fatal(err)
	}
	if _, warnings = Accept(held, rekeyed); len(warnings) != 1 || !strings.Contains(warnings[0], "key of acme.podview") {
		t.Errorf("another key: %v", warnings)
	}
}

func archive(tb testing.TB, files map[string]string) []byte {
	tb.Helper()
	var b bytes.Buffer
	gz := gzip.NewWriter(&b)
	w := tar.NewWriter(gz)
	for name, body := range files {
		if err := w.WriteHeader(&tar.Header{Name: name, Mode: 0o600, Size: int64(len(body))}); err != nil {
			tb.Fatal(err)
		}
		if _, err := w.Write([]byte(body)); err != nil {
			tb.Fatal(err)
		}
	}
	if err := errors.Join(w.Close(), gz.Close()); err != nil {
		tb.Fatal(err)
	}
	return b.Bytes()
}

func TestChartSchemasMayNotPointOutside(t *testing.T) {
	t.Parallel()
	outside := `{"properties":{"a":{"$ref":"https://example.com/s.json"}}}`
	sub := archive(t, map[string]string{"sub/values.schema.json": outside})
	for name, files := range map[string]map[string]string{
		"the chart":           {"c/values.schema.json": outside},
		"a subchart":          {"c/charts/sub/values.schema.json": outside},
		"a packed subchart":   {"c/charts/sub.tgz": string(sub)},
		"backslashes":         {`c\values.schema.json`: outside},
		"a different version": {"c/Chart.yaml": "version: 2.0.0"},
	} {
		var l faults
		if err := l.schemas("x", "1.0.0", archive(t, files)); err != nil || len(l) != 1 {
			t.Errorf("%s: %v %v", name, l, err)
		}
	}
	var l faults
	fine := map[string]string{"c/Chart.yaml": "version: 1.0.0", "c/values.schema.json": `{"$ref":"#/x"}`}
	if err := l.schemas("x", "1.0.0", archive(t, fine)); err != nil || len(l) != 0 {
		t.Error(l, err)
	}
}

func TestAChartUnpacksToNoMoreThanItsLimit(t *testing.T) {
	t.Parallel()
	zeros := strings.Repeat("\x00", maxSubchart)
	files := map[string]string{}
	for i := range maxUnpacked/maxSubchart + 1 {
		files[fmt.Sprintf("c/%d", i)] = zeros
	}
	var l faults
	if err := l.schemas("x", "1.0.0", archive(t, files)); !errors.Is(err, errUnpacked) {
		t.Errorf("error %v, want %v", err, errUnpacked)
	}
}

func TestRenderedImagesBesideAKeyThatIsNoText(t *testing.T) {
	t.Parallel()
	found, err := rendered([]byte("---\nspec: {1: x, containers: [{image: a}]}\n---\n"))
	if err != nil || !found["a"] {
		t.Error(found, err)
	}
}

func TestRunningImages(t *testing.T) {
	t.Parallel()
	var doc any
	if err := yaml.Unmarshal([]byte("spec: {template: {spec: {containers: [{image: a}], initContainers: [{image: b}]}}}"), &doc); err != nil {
		t.Fatal(err)
	}
	found := map[string]bool{}
	runningImages(doc, found)
	if len(found) != 2 || !found["a"] || !found["b"] {
		t.Error(found)
	}
}
