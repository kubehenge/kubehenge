package templates

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"time"
)

// The cosign that checks the signatures of Kubernetes' release, and the identity those are made with.
// It is the pin of node/images.sh, which checks the same signatures on a node that pulls its images.
// Not v3.1.6: it verifies only signatures of cosign's own predicate type, so it refuses the ones
// Kubernetes' release signs its images with.
const (
	// renovate: datasource=github-release-attachments depName=sigstore/cosign
	cosignVersion      = "v3.1.7"
	cosignSHA256       = "51c91de4d1a42872db0067b48518175e8cb08f6c1d53c21bdc8cb1c552f53afe"
	cosignAddress      = "https://github.com/sigstore/cosign/releases/download/" + cosignVersion + "/cosign-linux-amd64"
	releaseIdentity    = "krel-trust@k8s-releng-prod.iam.gserviceaccount.com"
	releaseIssuer      = "https://accounts.google.com"
	sigstoreTUF        = "https://tuf-repo-cdn.sigstore.dev"
	sigstoreAttempts   = 2
	sigstoreFetchLimit = 20 * time.Second
	sigstoreWait       = 5 * time.Second
)

// sigstoreNetwork matches the errors of Go's HTTP client and of go-tuf's fetcher that a later
// attempt can cure. Anything else, an expired root or a bad signature on its metadata, is refused
// the same way every time.
var sigstoreNetwork = regexp.MustCompile(`dial tcp|i/o timeout|connection refused|connection reset|no such host|network is unreachable|TLS handshake timeout|Client\.Timeout|unexpected EOF|: EOF$|proxyconnect|http status code: (429|5[0-9][0-9])`)

// verifyImages checks that every image, named by its digest, carries a signature of Kubernetes'
// release, with the keys and identity the nodes check them with before. The runner checks them
// because the node that bakes the template has no network to do it with.
func (s *Sources) verifyImages(ctx context.Context, refs []string) error {
	if s.VerifyImages != nil {
		return s.VerifyImages(ctx, refs)
	}
	if runtime.GOOS != platformOS || runtime.GOARCH != platformArch {
		return fmt.Errorf("checking the signatures of Kubernetes' images needs cosign, which is pinned for linux/amd64 only, not %s/%s", runtime.GOOS, runtime.GOARCH)
	}
	dir, err := os.MkdirTemp("", "kubehenge-cosign-*")
	if err != nil {
		return fmt.Errorf("making cosign's folder: %w", err)
	}
	defer func() { _ = os.RemoveAll(dir) }()
	cosign := filepath.Join(dir, "cosign")
	if err = s.fetchCosign(ctx, cosign); err != nil {
		return err
	}
	trust, err := trustedRoot(ctx, s, cosign, dir)
	if err != nil {
		return err
	}
	for _, ref := range refs {
		// The release's signature is the image's .sig tag. Images promoted since late 2026 also
		// carry a verification summary as an OCI referrer, signed by another account, and cosign
		// reads only the referrers once it finds one, so it is told to read the tag.
		cmd := exec.CommandContext(ctx, cosign, "verify", "--new-bundle-format=false", "--trusted-root", trust.path, "--certificate-identity", releaseIdentity, //nolint:gosec // a pinned binary, checked by its sum
			"--certificate-oidc-issuer", releaseIssuer, ref)
		env, err := s.cosignEnv("HOME=" + dir)
		if err != nil {
			return err
		}
		cmd.Env = env
		if out, err := cmd.CombinedOutput(); err != nil {
			err = fmt.Errorf("%s has no signature of Kubernetes' release: %w: %s", ref, err, strings.TrimSpace(string(out)))
			if trust.unfetched != nil {
				err = fmt.Errorf("%w. Checked with the trusted root Kubehenge ships, as %w", err, trust.unfetched)
			}
			return err
		}
	}
	return nil
}

// cosignEnv is the process environment with extra, and with Outbound's variables over it, so that
// cosign reaches Sigstore through the proxy and trusts the Site CA the service has saved.
func (s *Sources) cosignEnv(extra ...string) ([]string, error) {
	env := os.Environ()
	if s.Outbound != nil {
		out, err := s.Outbound()
		if err != nil {
			return nil, fmt.Errorf("reading the proxy settings for cosign: %w", err)
		}
		env = append(env, out...)
	}
	return append(env, extra...), nil
}

// fetchCosign downloads the pinned cosign to name and checks its sum.
func (s *Sources) fetchCosign(ctx context.Context, name string) error {
	err := retryingOn(ctx, s, sourcesAttempts, sourcesFirstWait, func() error {
		address := s.at(cosignAddress)
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, address, http.NoBody)
		if err != nil {
			return fmt.Errorf("GET %s: %w", address, err)
		}
		resp, err := s.HTTP.Do(req)
		if err != nil {
			return passing(ctx, fmt.Errorf("GET %s: %w", address, err))
		}
		defer func() { _ = resp.Body.Close() }()
		if resp.StatusCode != http.StatusOK {
			err = fmt.Errorf("GET %s: %s", address, resp.Status)
			if TransientStatus(resp.StatusCode) {
				err = Transient(err)
			}
			return err
		}
		f, err := os.OpenFile(name, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, privateDir) //nolint:gosec // a folder of the runner's own
		if err != nil {
			return fmt.Errorf("writing cosign: %w", err)
		}
		h := sha256.New()
		_, err = io.Copy(io.MultiWriter(f, h), resp.Body)
		if cerr := f.Close(); err == nil {
			err = cerr
		}
		if err != nil {
			return passing(ctx, fmt.Errorf("GET %s: %w", address, err))
		}
		if got := hex.EncodeToString(h.Sum(nil)); got != cosignSHA256 {
			return fmt.Errorf("%s is %s, not the cosign %s pinned here", address, got, cosignVersion)
		}
		return nil
	})
	return err
}

// trust is the file every check reads Sigstore's trusted root from. unfetched is why that is the
// shipped one.
type trust struct {
	path      string
	unfetched error
}

// trustedRoot fetches Sigstore's trusted root first, for the newest keys, and takes the shipped one
// where Sigstore cannot be reached.
func trustedRoot(ctx context.Context, s *Sources, cosign, dir string) (trust, error) {
	root, unfetched := sigstoreRoot(ctx, s, cosign, dir)
	if unfetched == nil {
		return trust{path: root}, nil
	}
	if ctx.Err() != nil {
		return trust{}, ctx.Err() //nolint:wrapcheck // the build was cancelled
	}
	shipped, err := recipeFiles.ReadFile("node/sigstore-trusted-root.json")
	if err != nil {
		return trust{}, fmt.Errorf("reading the shipped trusted root: %w", err)
	}
	root = filepath.Join(dir, "trusted_root.json")
	if err = os.WriteFile(root, shipped, privateFile); err != nil {
		return trust{}, fmt.Errorf("writing the trusted root: %w", err)
	}
	return trust{path: root, unfetched: unfetched}, nil
}

// sigstoreRoot fetches Sigstore's trusted root once, before any image is checked, so that every
// check reads it from disk. A dropped connection to Sigstore is then never read as a missing
// signature. Only a failed connection is retried, and a client that refuses a signature never is.
func sigstoreRoot(ctx context.Context, s *Sources, cosign, dir string) (string, error) {
	tuf := filepath.Join(dir, "tuf")
	for attempt := 1; ; attempt++ {
		_ = os.RemoveAll(tuf)
		if err := os.Mkdir(tuf, privateDir); err != nil {
			return "", fmt.Errorf("making cosign's root folder: %w", err)
		}
		env, err := s.cosignEnv("HOME="+dir, "TUF_ROOT="+tuf)
		if err != nil {
			return "", err
		}
		tctx, cancel := context.WithTimeout(ctx, sigstoreFetchLimit)
		cmd := exec.CommandContext(tctx, cosign, "initialize") //nolint:misspell // the name of cosign's subcommand // spellchecker:disable-line
		cmd.Env = env
		var out bytes.Buffer
		cmd.Stdout, cmd.Stderr = &out, &out
		err = cmd.Run()
		timedOut := tctx.Err() != nil
		cancel()
		if err == nil {
			return findTrustedRoot(tuf, dir)
		}
		if ctx.Err() != nil {
			return "", ctx.Err() //nolint:wrapcheck // the build was cancelled
		}
		retry := timedOut || sigstoreNetwork.Match(out.Bytes())
		if !retry {
			return "", tufError(err, 0, out.String())
		}
		if attempt >= sigstoreAttempts {
			return "", tufError(err, attempt, out.String())
		}
		if err = s.sleep(ctx, sigstoreWait); err != nil {
			return "", err
		}
	}
}

// tufError names the failed fetch of the release metadata and its address, ahead of cosign's own
// words. attempts is 0 where the metadata was refused, not missed.
func tufError(err error, attempts int, out string) error {
	out = strings.TrimSpace(out)
	if attempts == 0 {
		return fmt.Errorf("release metadata from %s refused: %w: %s", sigstoreTUF, err, out)
	}
	return fmt.Errorf("release metadata from %s unreachable after %d tries: %s", sigstoreTUF, attempts, out)
}

// findTrustedRoot copies the trusted root cosign keeps below a folder named for the mirror to one
// line of a file of its own, which is what gh and cosign both read.
func findTrustedRoot(tuf, dir string) (string, error) {
	var found string
	_ = filepath.WalkDir(tuf, func(p string, d fs.DirEntry, err error) error {
		if err == nil && !d.IsDir() && d.Name() == "trusted_root.json" {
			found = p
			return filepath.SkipAll
		}
		return nil
	})
	if found == "" {
		return "", errors.New("cosign fetched no trusted root")
	}
	raw, err := os.ReadFile(found) //nolint:gosec // below the runner's own folder
	if err != nil {
		return "", fmt.Errorf("reading the trusted root: %w", err)
	}
	root := filepath.Join(dir, "trusted_root.json")
	line := append(bytes.ReplaceAll(bytes.ReplaceAll(raw, []byte("\r"), nil), []byte("\n"), nil), '\n')
	if err = os.WriteFile(root, line, privateFile); err != nil { //nolint:gosec // below the runner's own folder
		return "", fmt.Errorf("writing the trusted root: %w", err)
	}
	return root, nil
}
