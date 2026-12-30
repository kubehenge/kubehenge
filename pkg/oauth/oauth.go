// Package oauth is the OAuth 2.1 authorisation server of the endpoint /mcp.
package oauth

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"
)

const ConsentPath = "/assistants/consent"

const (
	resourcePath      = "/mcp"
	resourceScope     = "kubehenge"
	resourceMetadata  = "/.well-known/oauth-protected-resource"
	serverMetadata    = "/.well-known/oauth-authorization-server"
	registerPath      = "/oauth/register"
	authorisationPath = "/oauth/authorize"
	tokenPath         = "/oauth/token" //nolint:gosec // a path, not a credential
	revokePath        = "/oauth/revoke"

	maxBody    = 8 << 10
	retryAfter = "30"
	minKey     = 32
)

const (
	errRequest     = "invalid_request"
	errGrant       = "invalid_grant"
	errTarget      = "invalid_target"
	errMetadata    = "invalid_client_metadata"
	errUnavailable = "temporarily_unavailable"

	paramClient   = "client_id"
	paramRedirect = "redirect_uri"
	paramResource = "resource"
	paramCode     = "code"
	paramState    = "state"
	keyError      = "error"
	paramToken    = "token"

	cacheControl = "Cache-Control"
	noStore      = "no-store"

	authNone   = "none"
	schemeHTTP = "http"
)

var (
	ErrNoGrant      = errors.New("no such grant")
	ErrUnavailable  = errors.New("the appliance cannot answer now")
	ErrInvalidToken = errors.New("invalid access token")
	ErrNoRequest    = errors.New("no such request")
	ErrUnrecorded   = errors.New("kept, not yet recorded")
)

type Store interface {
	Ready(ctx context.Context) error
	Make(ctx context.Context, client Client, answer json.RawMessage) (string, error)
	Grant(ctx context.Context, id string) (Grant, error)
	Save(ctx context.Context, id string, tokens *Tokens) error
	End(ctx context.Context, id string) error
	EndUnused(ctx context.Context, before time.Time) error
	ProofKey(ctx context.Context, hashed [sha256.Size]byte) ([]byte, error)
}

type Client struct {
	ID   string
	Name string
}

type Grant struct {
	Ends    time.Time
	Stopped bool
	Tokens  Tokens
}

type Tokens struct {
	Client   string    `json:"client"`
	Access   string    `json:"access"`
	Refresh  string    `json:"refresh"`
	Previous string    `json:"previous,omitempty"`
	Rotated  time.Time `json:"rotated"`
}

type Config struct {
	Public      func() string
	Covers      func(host string) bool
	Key         []byte
	Store       Store
	Now         func() time.Time
	Address     func(*http.Request) string
	Fingerprint func(*http.Request) (sum []byte, proxied bool)
}

type Server struct {
	config Config
	mux    *http.ServeMux

	mu      sync.Mutex
	pending map[string]*pending
	codes   map[string]*code
	consume sync.Mutex
}

func New(config *Config) (*Server, error) {
	if config.Public == nil || config.Store == nil || config.Now == nil || config.Address == nil || len(config.Key) < minKey {
		return nil, errors.New("oauth: the public address, a store, a clock, the viewer's address and a key of 32 bytes are needed")
	}
	s := &Server{config: *config, mux: http.NewServeMux(), pending: map[string]*pending{}, codes: map[string]*code{}}
	s.mux.HandleFunc("GET "+resourceMetadata, s.protectedResource)
	s.mux.HandleFunc("GET "+resourceMetadata+resourcePath, s.protectedResource)
	s.mux.HandleFunc("GET "+serverMetadata, s.authorisationServer)
	s.mux.HandleFunc("POST "+registerPath, s.register)
	s.mux.HandleFunc("GET "+authorisationPath, s.authorise)
	s.mux.HandleFunc("POST "+tokenPath, s.token)
	s.mux.HandleFunc("POST "+revokePath, s.revoke)
	s.mux.HandleFunc("POST "+proofPath, s.proof)
	return s, nil
}

func (s *Server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if s.issuer() == "" && r.URL.Path != proofPath {
		http.NotFound(w, r)
		return
	}
	s.mux.ServeHTTP(w, r)
}

func (s *Server) Refuse(w http.ResponseWriter, r *http.Request, err error) {
	if errors.Is(err, ErrUnavailable) {
		unavailable(w)
		return
	}
	challenge := `Bearer scope="` + resourceScope + `"`
	if issuer := s.issuerFor(r); issuer != "" {
		challenge += `, resource_metadata="` + issuer + resourceMetadata + resourcePath + `"`
	}
	// RFC 6750 section 3.1 wants no error code for a request without credentials.
	if r.Header.Get("Authorization") != "" {
		challenge += `, error="invalid_token"`
	}
	w.Header().Set("WWW-Authenticate", challenge)
	w.WriteHeader(http.StatusUnauthorized)
}

func (s *Server) issuer() string {
	public := strings.TrimSuffix(s.config.Public(), "/")
	u, err := url.Parse(public)
	if err != nil || u.Scheme != "https" || u.Host == "" || u.Path != "" || u.User != nil || strings.ContainsAny(public, "?#") {
		return ""
	}
	return u.String()
}

func (s *Server) issuerFor(r *http.Request) string {
	public := s.issuer()
	if public == "" || s.config.Covers == nil {
		return public
	}
	host := strings.ToLower(r.Host)
	u, err := url.Parse("https://" + host)
	if err != nil || u.Host != host || u.User != nil || !s.config.Covers(u.Hostname()) {
		return public
	}
	return u.String()
}

func (s *Server) protectedResource(w http.ResponseWriter, r *http.Request) {
	issuer := s.issuerFor(r)
	writeJSON(w, http.StatusOK, map[string]any{
		paramResource:              issuer + resourcePath,
		"authorization_servers":    []string{issuer},
		"bearer_methods_supported": []string{"header"},
		"scopes_supported":         []string{resourceScope},
		"resource_name":            "Kubehenge",
	})
}

func (s *Server) authorisationServer(w http.ResponseWriter, r *http.Request) {
	issuer := s.issuerFor(r)
	writeJSON(w, http.StatusOK, map[string]any{
		"issuer":                                         issuer,
		"authorization_endpoint":                         issuer + authorisationPath,
		"token_endpoint":                                 issuer + tokenPath,
		"registration_endpoint":                          issuer + registerPath,
		"revocation_endpoint":                            issuer + revokePath,
		"response_types_supported":                       []string{paramCode},
		"grant_types_supported":                          []string{grantCode, grantRefresh},
		"code_challenge_methods_supported":               []string{"S256"},
		"token_endpoint_auth_methods_supported":          []string{authNone},
		"revocation_endpoint_auth_methods_supported":     []string{authNone},
		"scopes_supported":                               []string{resourceScope, "offline_access"},
		"authorization_response_iss_parameter_supported": true,
	})
}

func (s *Server) ready(ctx context.Context) bool {
	err := s.config.Store.Ready(ctx)
	if err != nil {
		slog.DebugContext(ctx, "OAuth cannot answer", keyError, err)
	}
	return err == nil
}

func (s *Server) mac(purpose, data string) string {
	h := hmac.New(sha256.New, s.config.Key)
	_, _ = h.Write([]byte(purpose + "\x00" + data))
	return base64.RawURLEncoding.EncodeToString(h.Sum(nil))
}

func hash(secret string) string {
	sum := sha256.Sum256([]byte(secret))
	return base64.RawURLEncoding.EncodeToString(sum[:])
}

func writeJSON(w http.ResponseWriter, status int, body any) {
	raw, err := json.Marshal(body)
	if err != nil {
		http.Error(w, "the answer could not be encoded", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_, _ = w.Write(append(raw, '\n'))
}

func writeError(w http.ResponseWriter, status int, code, description string) {
	writeJSON(w, status, map[string]string{keyError: code, "error_description": description})
}

func unavailable(w http.ResponseWriter) {
	w.Header().Set("Retry-After", retryAfter)
	writeError(w, http.StatusServiceUnavailable, errUnavailable, ErrUnavailable.Error())
}
