// Package client talks to Kubehenge's interface.
package client

import (
	"bytes"
	"cmp"
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/kubehenge/kubehenge/pkg/appliance"
	"github.com/kubehenge/kubehenge/pkg/mcpbridge"
)

const (
	URLEnv        = "KUBEHENGE_URL"
	CAEnv         = "KUBEHENGE_CA"
	TokenEnv      = "KUBEHENGE_PROXMOX_TOKEN" //nolint:gosec // the name of a variable, not a credential
	VersionHeader = "X-Kubehenge-Version"

	PollEvery  = 2 * time.Second
	PollOutage = 5 * time.Minute
)

func EnvLogin(ctx context.Context) (*mcpbridge.Login, bool, error) {
	addr := os.Getenv(URLEnv)
	if addr == "" {
		return nil, false, nil
	}
	l := &mcpbridge.Login{URL: mcpbridge.InterfaceURL(addr), Token: os.Getenv(TokenEnv)}
	if l.Token == "" {
		return nil, false, fmt.Errorf("%s is set but %s is not: set both to sign in from the environment", URLEnv, TokenEnv)
	}
	caFile := os.Getenv(CAEnv)
	if installer := mcpbridge.TrustIn(ctx).InstallerCert; caFile == "" && IsFile(installer) {
		caFile = installer
	}
	if caFile != "" {
		raw, err := os.ReadFile(caFile) //nolint:gosec // the file the user named
		if err != nil {
			return nil, false, fmt.Errorf("%s: %w", CAEnv, err)
		}
		if l.CAFile, err = filepath.Abs(caFile); err != nil {
			return nil, false, fmt.Errorf("%s: %w", CAEnv, err)
		}
		l.CA = string(raw)
	}
	return l, true, nil
}

func IsFile(path string) bool {
	info, err := os.Stat(path)
	return err == nil && info.Mode().IsRegular()
}

type Client struct {
	url   string
	token string
	http  *http.Client
}

func FromEnv(ctx context.Context) (*Client, error) {
	l, set, err := EnvLogin(ctx)
	if err != nil {
		return nil, err
	}
	if !set {
		return nil, fmt.Errorf("%s is not set: set it to the interface's address and %s to a Proxmox VE API token", URLEnv, TokenEnv)
	}
	h, err := mcpbridge.HTTPClient(ctx, l)
	if err != nil {
		return nil, err //nolint:wrapcheck // worded where it arose
	}
	return &Client{url: strings.TrimSuffix(l.URL, "/"), token: l.Token, http: h}, nil
}

type RefusalError struct {
	Status       int                     `json:"-"`
	Kubehenge    bool                    `json:"-"`
	Message      string                  `json:"error"`
	Code         string                  `json:"code"`
	MissingRoots []appliance.MissingRoot `json:"missingRoots"`
}

func (r *RefusalError) Error() string { return r.Message }

func ParseRefusal(status string, answer []byte) *RefusalError {
	r := &RefusalError{}
	if json.Unmarshal(answer, r) != nil || r.Message == "" {
		return &RefusalError{Message: "the interface answered " + status}
	}
	return r
}

func (c *Client) Call(ctx context.Context, method, path string, body, out any) error {
	var payload io.Reader = http.NoBody
	if body != nil {
		raw, err := json.Marshal(body)
		if err != nil {
			return fmt.Errorf("encoding the request: %w", err)
		}
		payload = bytes.NewReader(raw)
	}
	req, err := http.NewRequestWithContext(ctx, method, c.url+path, payload)
	if err != nil {
		return fmt.Errorf("the interface's address: %w", err)
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	req.Header.Set("Authorization", "PVEAPIToken="+c.token)
	res, err := c.http.Do(req)
	if err != nil {
		return fmt.Errorf("reaching the interface: %w", err)
	}
	defer func() { _ = res.Body.Close() }()
	answer, err := io.ReadAll(io.LimitReader(res.Body, mcpbridge.MaxAnswer))
	if err != nil {
		return fmt.Errorf("reading the interface's answer: %w", err)
	}
	if res.StatusCode >= http.StatusBadRequest {
		refusal := ParseRefusal(res.Status, answer)
		refusal.Status, refusal.Kubehenge = res.StatusCode, res.Header.Get(VersionHeader) != ""
		return refusal
	}
	if out != nil {
		if err := json.Unmarshal(answer, out); err != nil {
			return fmt.Errorf("the interface's answer: %w", err)
		}
	}
	return nil
}

func Passing(err error) bool {
	if _, untrusted := errors.AsType[*tls.CertificateVerificationError](err); untrusted {
		return false
	}
	refusal, refused := errors.AsType[*RefusalError](err)
	return !refused || refusal.Status >= http.StatusInternalServerError
}

func Follow(ctx context.Context, timeout time.Duration, what, where string, poll func(context.Context) (done bool, err error)) error {
	ctx, cancel := context.WithTimeoutCause(ctx, timeout, fmt.Errorf("%s did not end within %s", what, timeout))
	defer cancel()
	stopped := func(err error) error {
		return fmt.Errorf("stopped following %s, which goes on in %s: %w", what, where, cmp.Or(context.Cause(ctx), err))
	}
	var failingSince time.Time
	for {
		done, err := poll(ctx)
		switch {
		case done:
			return err
		case err == nil:
			failingSince = time.Time{}
		default:
			if failingSince.IsZero() {
				failingSince = time.Now()
			}
			if ctx.Err() != nil || time.Since(failingSince) > PollOutage {
				return stopped(err)
			}
		}
		select {
		case <-ctx.Done():
			return stopped(ctx.Err())
		case <-time.After(PollEvery):
		}
	}
}
