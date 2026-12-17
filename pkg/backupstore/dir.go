package backupstore

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/kubehenge/kubehenge/pkg/provisioner"
)

type Dir struct {
	Root string
}

var _ provisioner.ObjectStore = Dir{}

// The longest key in bytes, as S3 allows.
const maxKey = 1024

const (
	metaSuffix = ".json"
	// The longest file name in bytes that common file systems take.
	maxFileName = 255
)

const tempPrefix = ".put-"

const privateDir = 0o700

func ValidKey(key string) bool {
	if key == "" || len(key) > maxKey || strings.ContainsAny(key, "\\\x00") {
		return false
	}
	return !slices.ContainsFunc(strings.Split(key, "/"), func(part string) bool {
		return part == "" || strings.HasPrefix(part, ".") || len(part)+len(metaSuffix) > maxFileName
	})
}

func checkKey(key string) error {
	if !ValidKey(key) {
		return fmt.Errorf("%q is no object's key: use slash-separated names that do not start with a dot", key)
	}
	return nil
}

func (d Dir) Put(ctx context.Context, key string, r io.Reader, metadata map[string]string) (int64, error) {
	if err := checkKey(key); err != nil {
		return 0, err
	}
	size, err := writeAtomic(ctx, d.objectPath(key), r)
	if err != nil {
		return 0, fmt.Errorf("storing %s: %w", key, err)
	}
	raw, err := json.Marshal(metadata)
	if err == nil {
		_, err = writeAtomic(ctx, d.metaPath(key), strings.NewReader(string(raw)))
	}
	if err != nil {
		_ = os.Remove(d.objectPath(key))
		return 0, fmt.Errorf("storing %s's metadata: %w", key, err)
	}
	return size, nil
}

func writeAtomic(ctx context.Context, name string, r io.Reader) (int64, error) {
	if err := os.MkdirAll(filepath.Dir(name), privateDir); err != nil {
		return 0, err //nolint:wrapcheck // the caller names the object
	}
	f, err := os.CreateTemp(filepath.Dir(name), tempPrefix+"*")
	if err != nil {
		return 0, err //nolint:wrapcheck // the caller names the object
	}
	size, err := io.Copy(f, &ctxReader{ctx: ctx, r: r})
	if err == nil {
		err = f.Sync()
	}
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err == nil {
		err = os.Rename(f.Name(), name)
	}
	if err != nil {
		_ = os.Remove(f.Name())
		return 0, fmt.Errorf("writing %s: %w", filepath.Base(name), err)
	}
	return size, nil
}

type ctxReader struct {
	ctx context.Context //nolint:containedctx // bounds one copy
	r   io.Reader
}

func (c *ctxReader) Read(p []byte) (int, error) {
	if err := c.ctx.Err(); err != nil {
		return 0, err //nolint:wrapcheck // the context's own
	}
	return c.r.Read(p) //nolint:wrapcheck // io.Reader's own errors, io.EOF among them
}

func (d Dir) Stat(_ context.Context, key string) (provisioner.StoredObject, error) {
	f, err := d.open(key)
	if err != nil {
		return provisioner.StoredObject{}, err
	}
	defer func() { _ = f.Close() }()
	info, err := f.Stat()
	if err != nil {
		return provisioner.StoredObject{}, fmt.Errorf("reading %s: %w", key, err)
	}
	return provisioner.StoredObject{Key: key, Size: info.Size(), Modified: info.ModTime().UTC(), Metadata: d.metadata(key)}, nil
}

func (d Dir) Get(_ context.Context, key string) (io.ReadCloser, error) {
	return d.open(key)
}

const staleTemp = time.Hour

func (d Dir) SweepTemp(dir string, now time.Time) error {
	if dir == "" {
		dir = d.Root
	}
	err := filepath.WalkDir(dir, func(name string, e fs.DirEntry, walkErr error) error {
		if walkErr != nil || e.IsDir() || !strings.HasPrefix(e.Name(), tempPrefix) {
			return walkErr
		}
		info, err := e.Info()
		if err == nil && now.Sub(info.ModTime()) > staleTemp {
			err = os.Remove(name) //nolint:gosec // G122: only unlinks a stale temp file of the store's own folder
		}
		if errors.Is(err, fs.ErrNotExist) {
			return nil
		}
		return err //nolint:wrapcheck // reported below
	})
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return fmt.Errorf("removing old upload files: %w", err)
	}
	return nil
}

func (d Dir) Remove(_ context.Context, key string) error {
	if err := checkKey(key); err != nil {
		return err
	}
	_ = d.SweepTemp(filepath.Dir(d.objectPath(key)), time.Now())
	for _, name := range []string{d.objectPath(key), d.metaPath(key)} {
		if err := os.Remove(name); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return fmt.Errorf("deleting %s: %w", key, err)
		}
	}
	return nil
}

func (d Dir) List(ctx context.Context, prefix string) ([]provisioner.StoredObject, error) {
	root := filepath.Join(d.Root, "objects")
	out := []provisioner.StoredObject{}
	err := filepath.WalkDir(root, func(name string, e fs.DirEntry, walkErr error) error {
		if errors.Is(walkErr, fs.ErrNotExist) && name == root {
			return fs.SkipAll
		}
		if walkErr != nil || e.IsDir() || strings.HasPrefix(e.Name(), ".") {
			return walkErr
		}
		if err := ctx.Err(); err != nil {
			return err //nolint:wrapcheck // the context's own
		}
		rel, err := filepath.Rel(root, name)
		if err != nil {
			return err //nolint:wrapcheck // reported below
		}
		key := path.Clean(filepath.ToSlash(rel))
		if !strings.HasPrefix(key, prefix) {
			return nil
		}
		info, err := e.Info()
		if err != nil {
			return err //nolint:wrapcheck // reported below
		}
		out = append(out, provisioner.StoredObject{Key: key, Size: info.Size(), Modified: info.ModTime().UTC()})
		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("listing %s: %w", prefix, err)
	}
	return out, nil
}

func (Dir) PresignGet(context.Context, string, time.Duration) (string, error) {
	return "", ErrNoPresign
}

func (d Dir) Size(ctx context.Context) (int64, error) {
	list, err := d.List(ctx, "")
	var n int64
	for _, o := range list {
		n += o.Size
	}
	return n, err
}

func (d Dir) objectPath(key string) string {
	return filepath.Join(d.Root, "objects", filepath.FromSlash(key))
}

func (d Dir) metaPath(key string) string {
	return filepath.Join(d.Root, "metadata", filepath.FromSlash(key)+metaSuffix)
}

func (d Dir) open(key string) (*os.File, error) {
	if err := checkKey(key); err != nil {
		return nil, err
	}
	f, err := os.Open(d.objectPath(key))
	if errors.Is(err, fs.ErrNotExist) {
		return nil, fmt.Errorf("%s: %w", key, provisioner.ErrNoObject)
	}
	if err != nil {
		return nil, fmt.Errorf("reading %s: %w", key, err)
	}
	return f, nil
}

func (d Dir) metadata(key string) map[string]string {
	raw, err := os.ReadFile(d.metaPath(key))
	if err != nil {
		return nil
	}
	var meta map[string]string
	_ = json.Unmarshal(raw, &meta)
	return meta
}
