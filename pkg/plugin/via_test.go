package plugin

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"
)

func TestReachOfAnUnreachableChartComesFromItsMirrorOrIsSaid(t *testing.T) {
	t.Parallel()
	var archive bytes.Buffer
	gz := gzip.NewWriter(&archive)
	packed := tar.NewWriter(gz)
	body := "apiVersion: v2\nname: web\nversion: 1.0.0\n"
	if err := packed.WriteHeader(&tar.Header{Name: "web/Chart.yaml", Mode: 0o600, Size: int64(len(body))}); err != nil {
		t.Fatal(err)
	}
	if _, err := packed.Write([]byte(body)); err != nil {
		t.Fatal(err)
	}
	if err := packed.Close(); err != nil {
		t.Fatal(err)
	}
	if err := gz.Close(); err != nil {
		t.Fatal(err)
	}
	mirror := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/index.yaml" {
			_, _ = w.Write([]byte("entries: {web: [{version: 1.0.0, urls: [web.tgz]}]}"))
			return
		}
		_, _ = w.Write(archive.Bytes())
	}))
	t.Cleanup(mirror.Close)
	blocked := httptest.NewServer(http.NotFoundHandler())
	t.Cleanup(blocked.Close)
	f := &File{Addon: &Addon{Charts: []Chart{{
		Release: "web", Namespace: "web", Repository: blocked.URL, Chart: "web",
		Version: fmt.Sprintf("1.0.0@sha256:%x", sha256.Sum256(archive.Bytes())),
	}}}}

	if got := ReachOf(context.Background(), f, Via{}); !slices.Equal(got.Unread, []string{"web"}) {
		t.Errorf("without a mirror: %+v", got)
	}
	via := Via{Mirror: func(string) string { return mirror.URL }}
	if got := ReachOf(context.Background(), f, via); len(got.Unread) != 0 {
		t.Errorf("with a mirror: %+v", got)
	}
}
