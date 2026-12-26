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

// ConsentPath is the page of the interface that shows a pending request, named by its "request" parameter.
const ConsentPath = "/assistants/consent"

const (
	resourcePath  = "/mcp"
	resourceScope = "kubehenge"
	// The metadata of RFC 9728 and RFC 8414.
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

// The error codes and parameter names of the standards.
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

	// A public client has no authentication of its own.
	authNone   = "none"
	schemeHTTP = "http"
)

var (
	// ErrNoGrant is what a Store answers for a grant that is gone.
	ErrNoGrant = errors.New("no such grant")
	// ErrUnavailable means the appliance cannot answer now.
	ErrUnavailable = errors.New("the appliance cannot answer now")
	// ErrInvalidToken means an access token opens nothing.
	ErrInvalidToken = errors.New("invalid access token")
	// ErrNoRequest means a pending request is gone, decided or another user's.
	ErrNoRequest = errors.New("no such request")
	// ErrUnrecorded is what Make and Save answer when they kept the change but have not yet recorded that.
	ErrUnrecorded = errors.New("kept, not yet recorded")
)

// Store is what the server needs from the appliance.
type Store interface {
	// Ready fails while the appliance cannot answer.
	Ready(ctx context.Context) error
	// Make makes a grant from the consent page's answer and returns its ID, which counts with ErrUnrecorded too.
	Make(ctx context.Context, client Client, answer json.RawMessage) (string, error)
	// Grant returns a live grant, or ErrNoGrant.
	Grant(ctx context.Context, id string) (Grant, error)
	// Save keeps a grant's tokens, and returns ErrNoGrant for a grant that has ended.
	Save(ctx context.Context, id string, tokens *Tokens) error
	// End ends a grant.
	End(ctx context.Context, id string) error
	// EndUnused ends each grant made through OAuth before the given time that has no tokens.
	EndUnused(ctx context.Context, before time.Time) error
	// ProofKey returns the SHA-256 of the key or access token whose own SHA-256 is hashed, expired
	// ones included, or nil. Its cost must not grow with the number of grants.
	ProofKey(ctx context.Context, hashed [sha256.Size]byte) ([]byte, error)
}

// Client is a registered client.
type Client struct {
	ID   string
	Name string
}

// Grant is what one consent allows.
type Grant struct {
	// Ends is zero for a grant without an end date.
	Ends time.Time
	// Stopped keeps the grant's tokens but lets none work.
	Stopped bool
	Tokens  Tokens
}

// Tokens are the hashes of a grant's tokens, kept with the grant.
type Tokens struct {
	Client   string    `json:"client"`
	Access   string    `json:"access"`
	Refresh  string    `json:"refresh"`
	Previous string    `json:"previous,omitempty"`
	Rotated  time.Time `json:"rotated"`
}

// Config is what New needs.
type Config struct {
	// Public returns the public address, the issuer. OAuth is off while it is empty.
	Public func() string
	// Covers tells whether the certificate served names host, under which the server answers too.
	Covers func(host string) bool
	// Key signs registrations and refresh tokens, and has to outlast restarts.
	Key   []byte
	Store Store
	Now   func() time.Time
	// Address is the viewer's address, which limits the requests one sender holds open.
	Address func(*http.Request) string
	// Fingerprint returns the SHA-256 of the certificate served, and whether a proxy in front shows
	// the client another one.
	Fingerprint func(*http.Request) (sum []byte, proxied bool)
}

// Server serves the paths under /.well-known/ and /oauth/.
type Server struct {
	config Config
	mux    *http.ServeMux

	// mu guards pending and codes, and is never held across a call to the store.
	mu      sync.Mutex
	pending map[string]*pending
	codes   map[string]*code
	// consume lets one request at a time use up a code or a token.
	consume sync.Mutex
}

// New returns the server.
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

// ServeHTTP answers 404 for every unknown path, and without a public address for all but the
// proof, which clients with a key ask for too.
func (s *Server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if s.issuer() == "" && r.URL.Path != proofPath {
		http.NotFound(w, r)
		return
	}
	s.mux.ServeHTTP(w, r)
}

// Refuse answers a request for /mcp that Access or the key check turned down.
func (s *Server) Refuse(w http.ResponseWriter, r *http.Request, err error) {
	if errors.Is(err, ErrUnavailable) {
		unavailable(w)
		return
	}
	challenge := `Bearer scope="` + resourceScope + `"`
	if issuer := s.issuerFor(r); issuer != "" {
		challenge += `, resource_metadata="` + issuer + resourceMetadata + resourcePath + `"`
	}
	// RFC 6750 names no error for a request without credentials.
	if r.Header.Get("Authorization") != "" {
		challenge += `, error="invalid_token"`
	}
	w.Header().Set("WWW-Authenticate", challenge)
	w.WriteHeader(http.StatusUnauthorized)
}

// issuer is the public address, never the Host header, which the client chooses.
func (s *Server) issuer() string {
	public := strings.TrimSuffix(s.config.Public(), "/")
	u, err := url.Parse(public)
	if err != nil || u.Scheme != "https" || u.Host == "" || u.Path != "" || u.User != nil || strings.ContainsAny(public, "?#") {
		return ""
	}
	return u.String()
}

// issuerFor is the name the request came under where the certificate covers it, else the public
// address.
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

// writeError answers with an error of RFC 6749 section 5.2 or RFC 7591 section 3.2.2.
func writeError(w http.ResponseWriter, status int, code, description string) {
	writeJSON(w, status, map[string]string{keyError: code, "error_description": description})
}

func unavailable(w http.ResponseWriter) {
	w.Header().Set("Retry-After", retryAfter)
	writeError(w, http.StatusServiceUnavailable, errUnavailable, ErrUnavailable.Error())
}
