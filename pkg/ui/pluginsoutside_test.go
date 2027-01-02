package ui

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"log/slog"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/google/go-containerregistry/pkg/name"
	"github.com/google/go-containerregistry/pkg/registry"
	"github.com/google/go-containerregistry/pkg/v1/empty"
	"github.com/google/go-containerregistry/pkg/v1/mutate"
	"github.com/google/go-containerregistry/pkg/v1/remote"
	"github.com/google/go-containerregistry/pkg/v1/static"

	"github.com/kubehenge/kubehenge/pkg/assist"
	"github.com/kubehenge/kubehenge/pkg/plugin"
)

const webChartFile = `apiVersion: kubehenge.dev/v1beta1
kind: PluginFile
name: acme.web
version: 1.0.0
requires: ">=0.9.0"
title: Web
description: A web server.
license: Apache-2.0
addon:
  charts:
    - release: web
      namespace: web
      repository: oci://REGISTRY/charts
      chart: web
      version: 1.0.0@DIGEST
`

func chartArchive(t *testing.T) []byte {
	t.Helper()
	var archive bytes.Buffer
	gz := gzip.NewWriter(&archive)
	packed := tar.NewWriter(gz)
	const meta = "apiVersion: v2\nname: web\nversion: 1.0.0\n"
	if err := packed.WriteHeader(&tar.Header{Name: "web/Chart.yaml", Mode: 0o600, Size: int64(len(meta))}); err != nil {
		t.Fatal(err)
	}
	if _, err := packed.Write([]byte(meta)); err != nil {
		t.Fatal(err)
	}
	if err := packed.Close(); err != nil {
		t.Fatal(err)
	}
	if err := gz.Close(); err != nil {
		t.Fatal(err)
	}
	return archive.Bytes()
}

// signedPlugin is the body that installs a signed plugin file whose chart a local registry holds.
func signedPlugin(t *testing.T) string {
	t.Helper()
	server := httptest.NewServer(registry.New(registry.Logger(slog.NewLogLogger(slog.DiscardHandler, slog.LevelInfo))))
	t.Cleanup(server.Close)
	host := strings.TrimPrefix(server.URL, "http://")
	chart := static.NewLayer(chartArchive(t), "application/vnd.cncf.helm.chart.content.v1.tar+gzip")
	image, err := mutate.AppendLayers(empty.Image, chart)
	if err != nil {
		t.Fatal(err)
	}
	ref, err := name.ParseReference(host + "/charts/web:1.0.0")
	if err != nil {
		t.Fatal(err)
	}
	if err = remote.Write(ref, image); err != nil {
		t.Fatal(err)
	}
	digest, err := image.Digest()
	if err != nil {
		t.Fatal(err)
	}
	file := strings.NewReplacer("REGISTRY", host, "DIGEST", digest.String()).Replace(webChartFile)
	public, key, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	body, err := json.Marshal(pluginFrom{
		File: file, Signature: plugin.Sign([]byte(file), key), PublicKey: base64.StdEncoding.EncodeToString(public),
	})
	if err != nil {
		t.Fatal(err)
	}
	return string(body)
}

func outsidePluginCase(t *testing.T) (*harness, []routeCall) {
	t.Helper()
	public, _, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	index, err := json.Marshal(map[string]string{
		"url": "https://plugins.example.com/index.yaml", "publicKey": base64.StdEncoding.EncodeToString(public),
	})
	if err != nil {
		t.Fatal(err)
	}
	step := func(target, step, body string) routeCall {
		return call("change_plugin", &assist.Args{Plugin: target, Step: step, Body: []byte(body)})
	}
	return newHarness(t), []routeCall{
		step("acme", "add_index", string(index)),
		step("acme", "remove_index", ""),
		step("acme.web", "install", signedPlugin(t)),
		step("acme.web", "updates", `{"updates":"all"}`),
		step("acme.web", "remove", ""),
	}
}
