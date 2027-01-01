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

var sigstoreNetwork = regexp.MustCompile(`dial tcp|i/o timeout|connection refused|connection reset|no such host|network is unreachable|TLS handshake timeout|Client\.Timeout|unexpected EOF|: EOF$|proxyconnect|http status code: (429|5[0-9][0-9])`)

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
		// cosign reads only the OCI referrers once an image has one, so it is told to read the tag.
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

type trust struct {
	path      string
	unfetched error
}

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

func tufError(err error, attempts int, out string) error {
	out = strings.TrimSpace(out)
	if attempts == 0 {
		return fmt.Errorf("release metadata from %s refused: %w: %s", sigstoreTUF, err, out)
	}
	return fmt.Errorf("release metadata from %s unreachable after %d tries: %s", sigstoreTUF, attempts, out)
}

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
