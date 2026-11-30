package templates

import (
	"archive/tar"
	"compress/gzip"
	"context"
	"fmt"
	"io"
	"path/filepath"
	"strings"

	"github.com/klauspost/compress/zstd"
)

// imageFile is a regular file of an image.
type imageFile struct {
	Mode int64
	Data []byte
}

const (
	// ostreeObjects holds the content of an ostree-based image's files, which the layer's own paths
	// hard-link to, as bootc's images are made.
	ostreeObjects = "sysroot/ostree/repo/objects/"
	// maxImageFile bounds the files read from an image. They are scripts and manifests.
	maxImageFile = 1 << 20
)

// imageFiles reads the regular files under the prefixes from an image's layers, each as its last
// layer has it. It streams every layer once and keeps nothing else.
func (g *registry) imageFiles(ctx context.Context, img *image, prefixes ...string) (map[string]imageFile, error) {
	found := map[string]imageFile{}
	// The objects a link names can sit in an earlier layer, so they and the links outlive a layer.
	objects := map[string]imageFile{}
	links := map[string]string{}
	for _, layer := range img.layers {
		if err := g.layerFiles(ctx, img, layer, prefixes, found, objects, links); err != nil {
			return nil, err
		}
	}
	for name, target := range links {
		// A link to a symbolic link, which ostree stores as an object too, names no file.
		if f, ok := objects[target]; ok {
			found[name] = f
		}
	}
	return found, nil
}

func wanted(name string, prefixes []string) bool {
	for _, p := range prefixes {
		if strings.HasPrefix(name, p) {
			return true
		}
	}
	return false
}

// decompress reads a layer as its media type says it is compressed.
func decompress(mediaType string, in io.Reader) (io.Reader, func(), error) {
	switch {
	case strings.HasSuffix(mediaType, "zstd"):
		z, err := zstd.NewReader(in)
		if err != nil {
			return nil, nil, fmt.Errorf("reading zstd: %w", err)
		}
		return z, z.Close, nil
	case strings.HasSuffix(mediaType, "gzip"):
		z, err := gzip.NewReader(in)
		if err != nil {
			return nil, nil, fmt.Errorf("reading gzip: %w", err)
		}
		return z, func() {}, nil
	}
	return in, func() {}, nil
}

func (g *registry) layerFiles(ctx context.Context, img *image, layer descriptor, prefixes []string, found, objects map[string]imageFile, links map[string]string) error {
	pr, pw := io.Pipe()
	ctx, stop := context.WithCancel(ctx)
	defer stop()
	go func() { pw.CloseWithError(g.blob(ctx, img.ref, layer, pw)) }()
	defer func() { _ = pr.Close() }()
	plain, closeLayer, derr := decompress(layer.MediaType, pr)
	if derr != nil {
		return fmt.Errorf("%s: layer %s: %w", img.ref, layer.Digest, derr)
	}
	defer closeLayer()
	tr := tar.NewReader(plain)
	for {
		h, err := tr.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			return fmt.Errorf("%s: layer %s: %w", img.ref, layer.Digest, err)
		}
		name := strings.TrimPrefix(h.Name, "./")
		// The names become paths on the medium, so one that climbs out of the image is skipped.
		if !filepath.IsLocal(name) {
			continue
		}
		switch {
		case h.Typeflag == tar.TypeLink && wanted(name, prefixes):
			links[name] = strings.TrimPrefix(h.Linkname, "./")
		case h.Typeflag == tar.TypeReg && h.Size <= maxImageFile && (wanted(name, prefixes) || strings.HasPrefix(name, ostreeObjects)):
			data, err := io.ReadAll(tr)
			if err != nil {
				return fmt.Errorf("%s: layer %s: %w", img.ref, layer.Digest, err)
			}
			f := imageFile{Mode: h.Mode, Data: data}
			if wanted(name, prefixes) {
				found[name] = f
			}
			objects[name] = f
		}
	}
	// Reading on lets the digest of the whole layer be checked.
	if _, err := io.Copy(io.Discard, plain); err != nil {
		return fmt.Errorf("%s: layer %s: %w", img.ref, layer.Digest, err)
	}
	if _, err := io.Copy(io.Discard, pr); err != nil {
		return fmt.Errorf("%s: layer %s: %w", img.ref, layer.Digest, err)
	}
	return nil
}
