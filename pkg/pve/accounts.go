package pve

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"
)

var ErrAuthentication = errors.New("authentication failure")

// ErrNodesDisagree exists since Proxmox VE accepts a ticket aged minus five minutes to two hours, so a fresh ticket it refuses
// means the checking node's clock runs behind the signing node's.
var ErrNodesDisagree = fmt.Errorf("%w: Proxmox VE nodes disagree about the time", ErrAuthentication)

const freshTicket = 10 * time.Second

const renewedTicket = 5 * time.Minute

var ErrForbidden = errors.New("permission denied")

const TicketLifetime = 2 * time.Hour

const (
	userRequestTimeout = 30 * time.Second
	maxResponseBytes   = mebibyte
	mebibyte           = 1 << 20
	halfTicketParts    = 3
)

type Accounts struct {
	base         string
	http         *http.Client
	probeTimeout time.Duration
}

func NewAccounts(cfg Config) (*Accounts, error) {
	base, httpClient, err := cfg.transport()
	if err != nil {
		return nil, err
	}
	httpClient.Timeout = userRequestTimeout
	return &Accounts{base: base, http: httpClient}, nil
}

type Ticket struct {
	Username string
	Ticket   string
	CSRF     string
	Issued   time.Time
	Renewed  bool
	Token    string
}

func (t *Ticket) authorise(req *http.Request) {
	if t.Token != "" {
		req.Header.Set("Authorization", "PVEAPIToken="+t.Token)
		return
	}
	req.Header.Set("Cookie", "PVEAuthCookie="+t.Ticket)
	if req.Method != http.MethodGet {
		req.Header.Set("Csrfpreventiontoken", t.CSRF)
	}
}

func (a *Accounts) TokenUser(ctx context.Context, token string) (*Ticket, error) {
	id, _, ok := strings.Cut(token, "=")
	if !ok || !strings.Contains(id, "@") || !strings.Contains(id, "!") {
		return nil, ErrAuthentication
	}
	t := &Ticket{Username: id, Token: token, Issued: time.Now()}
	var version map[string]any
	if err := a.get(ctx, t, "/version", &version); err != nil {
		return nil, err
	}
	return t, nil
}

type Challenge struct {
	Username string
	TOTP     bool
	Yubico   bool
	WebAuthn bool
	Recovery []int
	ticket   string
}

type ticketResponse struct {
	Username string `json:"username"`
	Ticket   string `json:"ticket"`
	CSRF     string `json:"CSRFPreventionToken"`
	NeedTFA  int    `json:"NeedTFA"`
}

type APIError struct {
	Method, Path, Status string
	Errors               map[string]string
}

func (e *APIError) Error() string {
	return fmt.Sprintf("proxmox VE %s %s: %s", e.Method, e.Path, e.Status)
}

func (a *Accounts) SignIn(ctx context.Context, username, password string) (*Ticket, *Challenge, error) {
	now := time.Now()
	res, err := a.postTicket(ctx, username, password, "")
	if err != nil {
		return nil, nil, err
	}
	if res.NeedTFA == 0 {
		return &Ticket{Username: res.Username, Ticket: res.Ticket, CSRF: res.CSRF, Issued: now}, nil, nil
	}
	c, err := parseChallenge(res.Ticket)
	if err != nil {
		return nil, nil, err
	}
	c.Username, c.ticket = res.Username, res.Ticket
	return nil, c, nil
}

func (a *Accounts) Answer(ctx context.Context, c *Challenge, kind, code string) (*Ticket, error) {
	switch kind {
	case "totp", "yubico", "recovery":
	default:
		return nil, fmt.Errorf("unknown second factor %q", kind)
	}
	now := time.Now()
	res, err := a.postTicket(ctx, c.Username, kind+":"+code, c.ticket)
	if err != nil {
		return nil, err
	}
	if res.NeedTFA != 0 {
		return nil, ErrAuthentication
	}
	return &Ticket{Username: res.Username, Ticket: res.Ticket, CSRF: res.CSRF, Issued: now}, nil
}

func (a *Accounts) OpenIDAuthURL(ctx context.Context, realm, redirect string) (string, error) {
	var authURL string
	if err := a.postForm(ctx, "/access/openid/auth-url", url.Values{"realm": {realm}, "redirect-url": {redirect}}, &authURL); err != nil {
		return "", err
	}
	if !strings.HasPrefix(authURL, "https://") && !strings.HasPrefix(authURL, "http://") {
		return "", fmt.Errorf("proxmox VE returned no sign-in URL for realm %s", realm)
	}
	return authURL, nil
}

func (a *Accounts) OpenIDLogin(ctx context.Context, code, state, redirect string) (*Ticket, error) {
	now := time.Now()
	var res ticketResponse
	err := a.postForm(ctx, "/access/openid/login", url.Values{"code": {code}, "state": {state}, "redirect-url": {redirect}}, &res)
	if apiErr, ok := errors.AsType[*APIError](err); ok {
		return nil, fmt.Errorf("%w: %s", ErrAuthentication, apiErr.Status)
	}
	if err != nil {
		return nil, err
	}
	if res.Ticket == "" || res.Username == "" {
		return nil, ErrAuthentication
	}
	return &Ticket{Username: res.Username, Ticket: res.Ticket, CSRF: res.CSRF, Issued: now}, nil
}

func (a *Accounts) Renew(ctx context.Context, t *Ticket) (*Ticket, error) {
	if t.Token != "" {
		return a.TokenUser(ctx, t.Token)
	}
	now := time.Now()
	res, err := a.postTicket(ctx, t.Username, t.Ticket, "")
	if err != nil {
		return nil, err
	}
	if res.NeedTFA != 0 {
		return nil, ErrAuthentication
	}
	return &Ticket{Username: res.Username, Ticket: res.Ticket, CSRF: res.CSRF, Issued: now, Renewed: true}, nil
}

type Privileges map[string]bool

func (p Privileges) Has(privs ...string) bool {
	for _, priv := range privs {
		if !p[priv] {
			return false
		}
	}
	return true
}

func (a *Accounts) Privileges(ctx context.Context, t *Ticket, path string) (Privileges, error) {
	var res map[string]map[string]int
	if err := a.get(ctx, t, "/access/permissions?"+url.Values{"path": {path}}.Encode(), &res); err != nil {
		return nil, err
	}
	return held(res[path]), nil
}

func (a *Accounts) Version(ctx context.Context, t *Ticket) (string, error) {
	var res struct {
		Version string `json:"version"`
	}
	if err := a.get(ctx, t, "/version", &res); err != nil {
		return "", err
	}
	return res.Version, nil
}

func (a *Accounts) AllPrivileges(ctx context.Context, t *Ticket) (map[string]Privileges, error) {
	var res map[string]map[string]int
	if err := a.get(ctx, t, "/access/permissions", &res); err != nil {
		return nil, err
	}
	all := make(map[string]Privileges, len(res))
	for path, privs := range res {
		all[path] = held(privs)
	}
	return all, nil
}

func (a *Accounts) postTicket(ctx context.Context, username, password, challenge string) (*ticketResponse, error) {
	form := url.Values{"username": {username}, "password": {password}}
	if challenge != "" {
		form.Set("tfa-challenge", challenge)
	}
	var res ticketResponse
	if err := a.postForm(ctx, "/access/ticket", form, &res); err != nil {
		return nil, err
	}
	if res.Ticket == "" || res.Username == "" {
		return nil, errors.New("proxmox VE returned no ticket")
	}
	return &res, nil
}

func (a *Accounts) postForm(ctx context.Context, path string, form url.Values, out any) error {
	req, err := a.newRequest(ctx, http.MethodPost, path, strings.NewReader(form.Encode()))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	return a.do(req, out)
}

func (a *Accounts) get(ctx context.Context, t *Ticket, path string, out any) error {
	req, err := a.newRequest(ctx, http.MethodGet, path, http.NoBody)
	if err != nil {
		return err
	}
	t.authorise(req)
	return t.refused(a.do(req, out))
}

func (t *Ticket) refused(err error) error {
	within := freshTicket
	if t.Renewed {
		within = renewedTicket
	}
	if t.Token == "" && errors.Is(err, ErrAuthentication) && time.Since(t.Issued) < within {
		return ErrNodesDisagree
	}
	return err
}

func (a *Accounts) newRequest(ctx context.Context, method, path string, body io.Reader) (*http.Request, error) {
	req, err := http.NewRequestWithContext(ctx, method, a.base+path, body)
	if err != nil {
		return nil, fmt.Errorf("proxmox VE %s %s: %w", method, path, err)
	}
	return req, nil
}

func (a *Accounts) do(req *http.Request, out any) error {
	resp, err := a.http.Do(req)
	if err != nil {
		return fmt.Errorf("asking proxmox VE: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxResponseBytes+1))
	if err != nil {
		return fmt.Errorf("proxmox VE %s %s: reading the answer: %w", req.Method, req.URL.Path, err)
	}
	if len(body) > maxResponseBytes {
		return fmt.Errorf("proxmox VE %s %s: the answer is larger than %d MiB", req.Method, req.URL.Path, maxResponseBytes/mebibyte)
	}
	switch {
	case resp.StatusCode == http.StatusUnauthorized:
		return ErrAuthentication
	case resp.StatusCode == http.StatusForbidden:
		return ErrForbidden
	case resp.StatusCode != http.StatusOK:
		var refusal struct {
			Errors map[string]string `json:"errors"`
		}
		_ = json.Unmarshal(body, &refusal)
		return &APIError{Method: req.Method, Path: req.URL.Path, Status: resp.Status, Errors: refusal.Errors}
	}
	var envelope struct {
		Data json.RawMessage `json:"data"`
	}
	if err := json.Unmarshal(body, &envelope); err != nil {
		return fmt.Errorf("proxmox VE %s %s: %w", req.Method, req.URL.Path, err)
	}
	if err := json.Unmarshal(envelope.Data, out); err != nil {
		return fmt.Errorf("proxmox VE %s %s: %w", req.Method, req.URL.Path, err)
	}
	return nil
}

func parseChallenge(ticket string) (*Challenge, error) {
	parts := strings.SplitN(ticket, ":", halfTicketParts)
	if len(parts) < halfTicketParts || !strings.HasPrefix(parts[1], "!tfa!") {
		return nil, errors.New("proxmox VE asked for a second factor without a challenge")
	}
	raw, err := url.PathUnescape(strings.TrimPrefix(parts[1], "!tfa!"))
	if err != nil {
		return nil, fmt.Errorf("second-factor challenge: %w", err)
	}
	var data struct {
		TOTP     bool            `json:"totp"`
		Yubico   bool            `json:"yubico"`
		WebAuthn json.RawMessage `json:"webauthn"`
		Recovery *[]int          `json:"recovery"`
	}
	if err := json.Unmarshal([]byte(raw), &data); err != nil {
		return nil, fmt.Errorf("second-factor challenge: %w", err)
	}
	c := &Challenge{TOTP: data.TOTP, Yubico: data.Yubico, WebAuthn: len(data.WebAuthn) > 0 && string(data.WebAuthn) != "null"}
	if data.Recovery != nil {
		c.Recovery = append([]int{}, *data.Recovery...)
	}
	return c, nil
}

// A privilege from a pool's ACL, or one set without propagate, comes with 0 and is held all the same.
func held(granted map[string]int) Privileges {
	privs := make(Privileges, len(granted))
	for name := range granted {
		privs[name] = true
	}
	return privs
}
