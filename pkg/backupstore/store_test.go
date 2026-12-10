package backupstore

import (
	"bytes"
	"crypto/sha256"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"filippo.io/age"

	"github.com/kubehenge/kubehenge/pkg/provisioner"
)

func newStore(t *testing.T) *Client {
	t.Helper()
	srv := httptest.NewServer((&Server{Dir: t.TempDir(), Token: "secret"}).Handler())
	t.Cleanup(srv.Close)
	return &Client{Base: srv.URL, Token: "secret", HTTP: srv.Client()}
}

func TestBackupStoreKeepsObjects(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	c := newStore(t)
	n, err := c.Put(ctx, "management/etcd/a.db", strings.NewReader("hello"), map[string]string{"sha256": "x"})
	if err != nil || n != 5 {
		t.Fatalf("put: %d, %v", n, err)
	}
	if _, err = c.Put(ctx, "management/export/b.json", strings.NewReader("{}"), nil); err != nil {
		t.Fatal(err)
	}
	list, err := c.List(ctx, "management/etcd/")
	if err != nil || len(list) != 1 || list[0].Key != "management/etcd/a.db" || list[0].Size != 5 {
		t.Fatalf("list under the prefix: %+v, %v", list, err)
	}
	st, err := c.Stat(ctx, "management/etcd/a.db")
	if err != nil || st.Size != 5 || st.Metadata["sha256"] != "x" {
		t.Fatalf("stat: %+v, %v", st, err)
	}
	r, err := c.Get(ctx, "management/etcd/a.db")
	if err != nil {
		t.Fatal(err)
	}
	body, _ := io.ReadAll(r)
	_ = r.Close()
	if string(body) != "hello" {
		t.Fatalf("got %q back", body)
	}
	if err := c.Remove(ctx, "management/etcd/a.db"); err != nil {
		t.Fatal(err)
	}
	if err := c.Remove(ctx, "management/etcd/a.db"); err != nil {
		t.Fatalf("removing a removed object: %v", err)
	}
	if _, err := c.Get(ctx, "management/etcd/a.db"); !errors.Is(err, provisioner.ErrNoObject) {
		t.Fatalf("a removed object reads as %v, want ErrNoObject", err)
	}
}

func TestDirSweepsOldUploadFilesAndKeepsNewOnes(t *testing.T) {
	t.Parallel()
	d := Dir{Root: t.TempDir()}
	dir := filepath.Join(d.Root, "objects", "c")
	if err := os.MkdirAll(dir, privateDir); err != nil {
		t.Fatal(err)
	}
	old, fresh, object := filepath.Join(dir, ".put-old"), filepath.Join(dir, ".put-new"), filepath.Join(dir, "a.db")
	for _, name := range []string{old, fresh, object} {
		if err := os.WriteFile(name, []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	past := time.Now().Add(-2 * time.Hour)
	for _, name := range []string{old, object} {
		if err := os.Chtimes(name, past, past); err != nil {
			t.Fatal(err)
		}
	}
	if err := d.SweepTemp("", time.Now()); err != nil {
		t.Fatal(err)
	}
	for name, want := range map[string]bool{old: false, fresh: true, object: true} {
		if _, err := os.Stat(name); (err == nil) != want {
			t.Errorf("%s exists: %v, want %v", filepath.Base(name), err == nil, want)
		}
	}
	// Removing an object clears the old files beside it.
	if err := os.WriteFile(old, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(old, past, past); err != nil {
		t.Fatal(err)
	}
	if err := d.Remove(t.Context(), "c/a.db"); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(old); err == nil {
		t.Error("an old upload file stayed after a remove beside it")
	}
}

func TestDirPutLeavesNoObjectWithoutItsMetadata(t *testing.T) {
	t.Parallel()
	d := Dir{Root: t.TempDir()}
	// A file where the metadata's folder belongs makes its write fail.
	if err := os.MkdirAll(filepath.Join(d.Root, "metadata"), privateDir); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(d.Root, "metadata", "c"), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := d.Put(t.Context(), "c/a.db", strings.NewReader("hello"), nil); err == nil {
		t.Fatal("the put succeeded without a place for its metadata")
	}
	if _, err := d.Stat(t.Context(), "c/a.db"); !errors.Is(err, provisioner.ErrNoObject) {
		t.Errorf("the object stayed: %v", err)
	}
}

func TestBackupStoreRefusesWithoutTheToken(t *testing.T) {
	t.Parallel()
	c := newStore(t)
	c.Token = "wrong"
	_, err := c.Put(t.Context(), "a", strings.NewReader("x"), nil)
	if err == nil || !strings.Contains(err.Error(), "401") {
		t.Fatalf("a wrong token stored an object: %v", err)
	}
	req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, c.Base+"/list", http.NoBody)
	if err != nil {
		t.Fatal(err)
	}
	resp, err := c.HTTP.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("a listing without the token: %s", resp.Status)
	}
}

func TestBackupStoreRefusesKeysOutsideIt(t *testing.T) {
	t.Parallel()
	for _, key := range []string{"", "../x", "a/../../x", "a//b", "/a", "a/.put-1", `a\b`} {
		if ValidKey(key) {
			t.Errorf("%q passes as a key", key)
		}
	}
	c := newStore(t)
	req, _ := http.NewRequestWithContext(t.Context(), http.MethodPut, c.Base+"/objects/a/%2e%2e/%2e%2e/x", strings.NewReader("x"))
	req.Header.Set(TokenHeader, c.Token)
	resp, err := c.HTTP.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("an escaping key: %s", resp.Status)
	}
}

// The etcd snapshot code stores, lists and prunes on the volume as on a bucket.
func TestBackupStoreHoldsEtcdSnapshots(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	c := newStore(t)
	id, err := age.GenerateX25519Identity()
	if err != nil {
		t.Fatal(err)
	}
	for i := range 3 {
		taken := &provisioner.EtcdSnapshot{
			Name:              provisioner.EtcdSnapshotName(time.Date(2026, 1, 1, i, 0, 0, 0, time.UTC), "v1.37.2"),
			KubernetesVersion: "v1.37.2", Distribution: "talos",
		}
		// etcd sends the database, then its SHA-256.
		db := []byte("etcd database")
		sum := sha256.Sum256(db)
		if err = provisioner.StoreEtcdSnapshot(ctx, c, "management/etcd", taken, bytes.NewReader(append(db, sum[:]...)), id.Recipient()); err != nil {
			t.Fatal(err)
		}
	}
	if _, err = provisioner.PruneEtcdSnapshots(ctx, c, "management/etcd", 2, time.Now()); err != nil {
		t.Fatal(err)
	}
	list, err := provisioner.ListEtcdSnapshots(ctx, c, "management/etcd")
	if err != nil || len(list) != 2 {
		t.Fatalf("after pruning to 2: %+v, %v", list, err)
	}
}
