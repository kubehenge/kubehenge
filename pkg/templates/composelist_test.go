package templates

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"testing"
)

// layerOf packs files as bootc's images do: the content under ostree's objects, and the files'
// own paths as hard links to it.
func layerOf(t *testing.T, files map[string]string) []byte {
	t.Helper()
	var buf bytes.Buffer
	zw := gzip.NewWriter(&buf)
	tw := tar.NewWriter(zw)
	i := 0
	for name, content := range files {
		i++
		object := ostreeObjects + "ab/" + strings.Repeat("0", 8) + string(rune('a'+i)) + ".file"
		if err := tw.WriteHeader(&tar.Header{Name: object, Typeflag: tar.TypeReg, Mode: 0o644, Size: int64(len(content))}); err != nil {
			t.Fatal(err)
		}
		if _, err := tw.Write([]byte(content)); err != nil {
			t.Fatal(err)
		}
		if err := tw.WriteHeader(&tar.Header{Name: name, Typeflag: tar.TypeLink, Linkname: object}); err != nil {
			t.Fatal(err)
		}
	}
	// A link to a symbolic link names no file.
	if err := tw.WriteHeader(&tar.Header{Name: composeDir + "default.yaml", Typeflag: tar.TypeLink, Linkname: ostreeObjects + "ab/missing.file"}); err != nil {
		t.Fatal(err)
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

// fakeRegistry serves one image, with an index in front of it, to anonymous clients over TLS, and
// gives the image's reference.
func fakeRegistry(t *testing.T, layers ...[]byte) (*registry, imageRef) {
	t.Helper()
	blobs := map[string][]byte{}
	descs := make([]descriptor, 0, len(layers))
	for _, l := range layers {
		d := sha256Digest(l)
		blobs[d] = l
		descs = append(descs, descriptor{MediaType: "application/vnd.oci.image.layer.v1.tar+gzip", Digest: d, Size: int64(len(l))})
	}
	config := []byte("{}")
	blobs[sha256Digest(config)] = config
	manifest, err := json.Marshal(map[string]any{
		"config": descriptor{MediaType: "application/vnd.oci.image.config.v1+json", Digest: sha256Digest(config), Size: int64(len(config))},
		"layers": descs,
	})
	if err != nil {
		t.Fatal(err)
	}
	manifestDigest := sha256Digest(manifest)
	index, err := json.Marshal(map[string]any{"manifests": []map[string]any{
		{"digest": "sha256:" + strings.Repeat("1", 64), "platform": map[string]string{"os": "linux", "architecture": "arm64"}},
		{"digest": manifestDigest, "platform": map[string]string{"os": "linux", "architecture": "amd64"}},
	}})
	if err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer anonymous" {
			w.Header().Set("WWW-Authenticate", `Bearer realm="https://`+r.Host+`/token",service="fake",scope="repository:tools:pull"`)
			http.Error(w, "unauthorised", http.StatusUnauthorized)
			return
		}
		switch p := r.URL.Path; {
		case p == "/v2/tools/manifests/stream10", p == "/v2/tools/manifests/"+sha256Digest(index):
			_, _ = w.Write(index)
		case p == "/v2/tools/manifests/"+manifestDigest:
			_, _ = w.Write(manifest)
		case strings.HasPrefix(p, "/v2/tools/blobs/"):
			if b, ok := blobs[strings.TrimPrefix(p, "/v2/tools/blobs/")]; ok {
				_, _ = w.Write(b)
				return
			}
			http.NotFound(w, r)
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(srv.Close)
	// The token endpoint is the same server, which the handler above must answer before it asks for a token.
	handler := srv.Config.Handler
	srv.Config.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/token" {
			_, _ = w.Write([]byte(`{"token":"anonymous"}`))
			return
		}
		handler.ServeHTTP(w, r)
	})
	u, err := url.Parse(srv.URL)
	if err != nil {
		t.Fatal(err)
	}
	ref, err := parseImageRef(u.Host + "/tools:stream10")
	if err != nil {
		t.Fatal(err)
	}
	return &registry{http: srv.Client()}, ref
}

func TestComposePackagesFromImage(t *testing.T) {
	t.Parallel()
	g, ref := fakeRegistry(t,
		layerOf(t, map[string]string{composeDir + "other.yaml": "packages: [ignored]\n"}),
		layerOf(t, map[string]string{
			composeDir + "minimal/manifest.yaml":         "include:\n  - kernel.yaml\n  - ../standard/extra.yaml\npackages:\n  - coreutils\n  - /usr/bin/dnf\n",
			composeDir + "minimal/kernel.yaml":           "packages:\n - kernel\nexclude-packages:\n  - kernel-debug\n",
			composeDir + "standard/extra.yaml":           "packages:\n  - sssd-client sssd-ad\npackages-x86_64:\n  - irqbalance\npackages-aarch64:\n  - arm-only\n",
			"usr/libexec/bootc-base-imagectl":            "#!/usr/bin/python3\n",
			"usr/share/doc/unrelated/should-not-be-kept": "x",
			composeDir + "../../../../../../escape.yaml": "x",
		}))
	img, err := g.image(context.Background(), ref)
	if err != nil {
		t.Fatal(err)
	}
	files, err := g.imageFiles(context.Background(), img, composeDir, "usr/libexec/bootc-base-imagectl")
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := files["usr/share/doc/unrelated/should-not-be-kept"]; ok {
		t.Error("a file nobody asked for was kept")
	}
	for name := range files {
		if strings.Contains(name, "escape") {
			t.Errorf("a file outside the image was kept: %s", name)
		}
	}
	if got := string(files["usr/libexec/bootc-base-imagectl"].Data); got != "#!/usr/bin/python3\n" {
		t.Errorf("the compose script is %q", got)
	}
	files[composeDir+"kubehenge-node.yaml"] = imageFile{Data: []byte("packages:\n  - cloud-utils-growpart\ninclude:\n  - minimal/manifest.yaml\n")}
	got, err := composePackages(files, "kubehenge-node.yaml")
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"/usr/bin/dnf", "cloud-utils-growpart", "coreutils", "irqbalance", "kernel", "sssd-ad", "sssd-client"}
	if !slices.Equal(got, want) {
		t.Errorf("packages = %v, want %v", got, want)
	}
}

func TestImageDigestIsChecked(t *testing.T) {
	t.Parallel()
	g, ref := fakeRegistry(t, layerOf(t, map[string]string{"a": "b"}))
	ref.tag, ref.digest = "", "sha256:"+strings.Repeat("2", 64)
	if _, err := g.image(context.Background(), ref); err == nil {
		t.Error("an image the registry does not hold under the pinned digest was accepted")
	}
}

func TestComposePackagesMissingInclude(t *testing.T) {
	t.Parallel()
	files := map[string]imageFile{composeDir + "a.yaml": {Data: []byte("include: [b.yaml]\n")}}
	if _, err := composePackages(files, "a.yaml"); err == nil {
		t.Error("an include the image lacks was accepted")
	}
}
