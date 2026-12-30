package templates

import (
	"context"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"time"
)

const KubernetesRegistry = "https://registry.k8s.io"

const (
	signatureCacheFor  = 6 * time.Hour
	signatureCacheSize = 256
	nearestSearch      = 16
)

type ReleaseSignatures struct {
	Registry string
	HTTP     *http.Client

	mu   sync.Mutex
	seen map[string]signatureAnswer
}

type releaseSignature int

const (
	releaseSigned releaseSignature = iota
	releaseUnsigned
	releaseMissing
	releaseUnknown
)

type signatureAnswer struct {
	state releaseSignature
	at    time.Time
}

func (r *ReleaseSignatures) Check(ctx context.Context, version string) (string, error) {
	state, unanswered := r.state(ctx, version)
	switch state {
	case releaseSigned:
		return "", nil
	case releaseUnknown:
		return "release signature unchecked: " + unanswered, nil
	case releaseMissing:
		return "", fmt.Errorf("%s is no Kubernetes release", version)
	case releaseUnsigned:
	}
	if near := r.nearest(ctx, version); near != "" {
		return "", fmt.Errorf("%s has no signature of Kubernetes' release. Use %s", version, near)
	}
	return "", fmt.Errorf("%s has no signature of Kubernetes' release", version)
}

func (r *ReleaseSignatures) nearest(ctx context.Context, version string) string {
	var minor, patch int
	if _, err := fmt.Sscanf(version, "v1.%d.%d", &minor, &patch); err != nil {
		return ""
	}
	newer := true
	for d := 1; d <= nearestSearch && (newer || patch >= d); d++ {
		for _, p := range [...]int{patch + d, patch - d} {
			if p < 0 || p > patch && !newer {
				continue
			}
			v := fmt.Sprintf("v1.%d.%d", minor, p)
			switch state, _ := r.state(ctx, v); {
			case state == releaseUnknown:
				return ""
			case state == releaseSigned:
				return v
			case state == releaseMissing && p > patch:
				newer = false
			}
		}
	}
	return ""
}

func (r *ReleaseSignatures) state(ctx context.Context, version string) (releaseSignature, string) {
	r.mu.Lock()
	cached, ok := r.seen[version]
	r.mu.Unlock()
	if ok && time.Since(cached.at) < signatureCacheFor {
		return cached.state, ""
	}
	state := releaseSigned
	for i, image := range [...]string{"kube-apiserver", "kube-controller-manager", "kube-scheduler", "kube-proxy"} {
		digest, found, err := r.head(ctx, image+"/manifests/"+version)
		if err != nil {
			return releaseUnknown, err.Error()
		}
		if !found {
			state = releaseUnsigned
			if i == 0 {
				state = releaseMissing
			}
			break
		}
		hex, ok := strings.CutPrefix(digest, "sha256:")
		if !ok {
			return releaseUnknown, image + " " + version + " has no sha256 digest"
		}
		if _, signed, err := r.head(ctx, image+"/manifests/sha256-"+hex+".sig"); err != nil {
			return releaseUnknown, err.Error()
		} else if !signed {
			state = releaseUnsigned
			break
		}
	}
	r.mu.Lock()
	if r.seen == nil || len(r.seen) >= signatureCacheSize {
		r.seen = map[string]signatureAnswer{}
	}
	r.seen[version] = signatureAnswer{state: state, at: time.Now()}
	r.mu.Unlock()
	return state, ""
}

const manifestTypes = "application/vnd.oci.image.index.v1+json, application/vnd.docker.distribution.manifest.list.v2+json, " +
	"application/vnd.oci.image.manifest.v1+json, application/vnd.docker.distribution.manifest.v2+json"

func (r *ReleaseSignatures) head(ctx context.Context, path string) (string, bool, error) {
	url := r.Registry + "/v2/" + path
	req, err := http.NewRequestWithContext(ctx, http.MethodHead, url, http.NoBody)
	if err != nil {
		return "", false, fmt.Errorf("reading %s: %w", url, err)
	}
	req.Header.Set("Accept", manifestTypes)
	resp, err := r.HTTP.Do(req)
	if err != nil {
		return "", false, fmt.Errorf("reading %s: %w", url, err)
	}
	_ = resp.Body.Close()
	switch resp.StatusCode {
	case http.StatusOK:
		return resp.Header.Get("Docker-Content-Digest"), true, nil
	case http.StatusNotFound:
		return "", false, nil
	}
	return "", false, fmt.Errorf("%s: %s", url, resp.Status)
}
