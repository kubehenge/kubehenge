package templates

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"sync"
)

// registry reads images from a registry that serves them anonymously, as the registries of the
// images a build needs do. It goes through the HTTP client of the build's sources, so the site's
// proxy and authorities apply, and it checks every blob against the digest the manifest names.
type registry struct {
	http *http.Client
	mu   sync.Mutex
	// tokens are the bearer tokens by registry and repository.
	tokens map[string]string
}

// platformOS and platformArch are the one platform the templates are built for.
const (
	platformOS   = "linux"
	platformArch = "amd64"
)

// imageRef is an image's address: registry/repository, a tag, a digest, or both.
type imageRef struct {
	registry, repository, tag, digest string
}

func parseImageRef(s string) (imageRef, error) {
	s, digest, _ := strings.Cut(s, "@")
	host, rest, ok := strings.Cut(s, "/")
	if !ok || !strings.ContainsAny(host, ".:") {
		return imageRef{}, fmt.Errorf("image %q: name its registry, as registry.example/repository:tag", s)
	}
	ref := imageRef{registry: host, digest: digest}
	ref.repository = rest
	if i := strings.LastIndex(rest, ":"); i > strings.LastIndex(rest, "/") {
		ref.repository, ref.tag = rest[:i], rest[i+1:]
	}
	if ref.tag == "" && digest == "" {
		return imageRef{}, fmt.Errorf("image %q names neither a tag nor a digest", s)
	}
	return ref, nil
}

func (r imageRef) String() string {
	s := r.registry + "/" + r.repository
	if r.tag != "" {
		s += ":" + r.tag
	}
	if r.digest != "" {
		s += "@" + r.digest
	}
	return s
}

// reference is what a manifest request names: the digest if the image has one.
func (r imageRef) reference() string {
	if r.digest != "" {
		return r.digest
	}
	return r.tag
}

// descriptor is a blob a manifest names.
type descriptor struct {
	MediaType string    `json:"mediaType"`
	Digest    string    `json:"digest"`
	Size      int64     `json:"size"`
	Platform  *platform `json:"platform,omitempty"`
}

// platform is what a descriptor of an index says its image runs on.
type platform struct {
	OS           string `json:"os"`
	Architecture string `json:"architecture"`
}

// image is a single-platform image: its manifest as the registry served it, which its digest is
// the hash of, its config and its layers.
type image struct {
	ref      imageRef
	digest   string
	manifest []byte
	config   descriptor
	layers   []descriptor
}

const manifestAccept = "application/vnd.oci.image.index.v1+json, application/vnd.docker.distribution.manifest.list.v2+json, " +
	"application/vnd.oci.image.manifest.v1+json, application/vnd.docker.distribution.manifest.v2+json"

func sha256Digest(b []byte) string {
	sum := sha256.Sum256(b)
	return "sha256:" + hex.EncodeToString(sum[:])
}

// image resolves ref to the linux/amd64 image its manifest, or the index it names, holds. A ref with
// a digest must serve exactly that digest.
func (g *registry) image(ctx context.Context, ref imageRef) (*image, error) {
	body, err := g.manifest(ctx, ref, ref.reference())
	if err != nil {
		return nil, err
	}
	digest := sha256Digest(body)
	if ref.digest != "" && ref.digest != digest {
		return nil, fmt.Errorf("%s: the registry served %s", ref, digest)
	}
	var m struct {
		Manifests []descriptor `json:"manifests"`
		Config    descriptor   `json:"config"`
		Layers    []descriptor `json:"layers"`
	}
	if err = json.Unmarshal(body, &m); err != nil {
		return nil, fmt.Errorf("%s: reading its manifest: %w", ref, err)
	}
	if len(m.Manifests) > 0 {
		for _, d := range m.Manifests {
			if d.Platform != nil && d.Platform.OS == platformOS && d.Platform.Architecture == platformArch {
				one := ref
				one.tag, one.digest = "", d.Digest
				return g.image(ctx, one)
			}
		}
		return nil, fmt.Errorf("%s has no image for linux/amd64", ref)
	}
	if m.Config.Digest == "" {
		return nil, fmt.Errorf("%s: its manifest names no config", ref)
	}
	return &image{ref: ref, digest: digest, manifest: body, config: m.Config, layers: m.Layers}, nil
}

func (g *registry) manifest(ctx context.Context, ref imageRef, reference string) ([]byte, error) {
	resp, err := g.get(ctx, ref, "manifests/"+reference, manifestAccept)
	if err != nil {
		return nil, err
	}
	defer func() { _ = resp.Body.Close() }()
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxResponseBytes))
	if err != nil {
		return nil, fmt.Errorf("%s: reading its manifest: %w", ref, err)
	}
	return body, nil
}

// blob streams the blob d into w, and fails if what arrived is not d.
func (g *registry) blob(ctx context.Context, ref imageRef, d descriptor, w io.Writer) error {
	resp, err := g.get(ctx, ref, "blobs/"+d.Digest, "")
	if err != nil {
		return err
	}
	defer func() { _ = resp.Body.Close() }()
	h := sha256.New()
	if _, err = io.Copy(io.MultiWriter(w, h), resp.Body); err != nil {
		return fmt.Errorf("%s: downloading %s: %w", ref, d.Digest, err)
	}
	if got := "sha256:" + hex.EncodeToString(h.Sum(nil)); got != d.Digest {
		return fmt.Errorf("%s: the blob %s arrived as %s", ref, d.Digest, got)
	}
	return nil
}

// get asks for path under the repository, with the anonymous bearer token the registry hands out.
func (g *registry) get(ctx context.Context, ref imageRef, path, accept string) (*http.Response, error) {
	address := "https://" + ref.registry + "/v2/" + ref.repository + "/" + path
	key := ref.registry + "/" + ref.repository
	for attempt := 0; ; attempt++ {
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, address, http.NoBody)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", address, err)
		}
		if accept != "" {
			req.Header.Set("Accept", accept)
		}
		if token := g.bearer(key); token != "" {
			req.Header.Set("Authorization", "Bearer "+token)
		}
		resp, err := g.http.Do(req)
		if err != nil {
			return nil, passing(ctx, fmt.Errorf("%s: %w", address, err))
		}
		switch {
		case resp.StatusCode == http.StatusUnauthorized && attempt == 0:
			challenge := resp.Header.Get("WWW-Authenticate")
			_ = resp.Body.Close()
			token, terr := g.token(ctx, challenge)
			if terr != nil {
				return nil, fmt.Errorf("%s: %w", address, terr)
			}
			g.keepBearer(key, token)
		case resp.StatusCode == http.StatusOK:
			return resp, nil
		default:
			_ = resp.Body.Close()
			err = fmt.Errorf("%s: %s", address, resp.Status)
			if TransientStatus(resp.StatusCode) {
				err = Transient(err)
			}
			return nil, err
		}
	}
}

// bearer is the token kept for a repository, or none.
func (g *registry) bearer(key string) string {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.tokens[key]
}

// keepBearer keeps a repository's token for the requests after.
func (g *registry) keepBearer(key, token string) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.tokens == nil {
		g.tokens = map[string]string{}
	}
	g.tokens[key] = token
}

// token answers a registry's Bearer challenge anonymously.
func (g *registry) token(ctx context.Context, challenge string) (string, error) {
	params, ok := strings.CutPrefix(challenge, "Bearer ")
	if !ok {
		return "", fmt.Errorf("the registry asks for %q, which is not an anonymous token", challenge)
	}
	fields := map[string]string{}
	for p := range strings.SplitSeq(params, ",") {
		k, v, _ := strings.Cut(strings.TrimSpace(p), "=")
		fields[k] = strings.Trim(v, `"`)
	}
	realm, err := url.Parse(fields["realm"])
	if err != nil || realm.Scheme != "https" {
		return "", fmt.Errorf("the registry's token service %q is not an https address", fields["realm"])
	}
	q := realm.Query()
	for _, k := range []string{"service", "scope"} {
		if fields[k] != "" {
			q.Set(k, fields[k])
		}
	}
	realm.RawQuery = q.Encode()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, realm.String(), http.NoBody)
	if err != nil {
		return "", fmt.Errorf("the token service: %w", err)
	}
	resp, err := g.http.Do(req)
	if err != nil {
		return "", passing(ctx, fmt.Errorf("the token service: %w", err))
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("the token service: %s", resp.Status)
	}
	var t struct {
		Token       string `json:"token"`
		AccessToken string `json:"access_token"`
	}
	if err = json.NewDecoder(io.LimitReader(resp.Body, maxResponseBytes)).Decode(&t); err != nil {
		return "", fmt.Errorf("the token service: %w", err)
	}
	if t.Token == "" {
		t.Token = t.AccessToken
	}
	if t.Token == "" {
		return "", errors.New("the token service gave no token")
	}
	return t.Token, nil
}
