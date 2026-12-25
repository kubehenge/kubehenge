package oauth

import (
	"crypto/hmac"
	"encoding/base64"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"unicode"
)

const (
	clientPrefix = "khc_"
	maxName      = 100
)

// registration is what a client ID carries, so that registering stores nothing.
type registration struct {
	Name      string   `json:"n"`
	Redirects []string `json:"r"`
	Issued    int64    `json:"i"`
}

type registrationRequest struct {
	Name       string   `json:"client_name"`
	Redirects  []string `json:"redirect_uris"`
	GrantTypes []string `json:"grant_types"`
	Responses  []string `json:"response_types"`
}

// register is dynamic client registration (RFC 7591) for public clients.
func (s *Server) register(w http.ResponseWriter, r *http.Request) {
	var req registrationRequest
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxBody)).Decode(&req); err != nil {
		status := http.StatusBadRequest
		var tooLarge *http.MaxBytesError
		if errors.As(err, &tooLarge) {
			status = http.StatusRequestEntityTooLarge
		}
		writeError(w, status, errMetadata, "the body is not the JSON of a client")
		return
	}
	if len(req.Redirects) == 0 || slices.ContainsFunc(req.Redirects, func(u string) bool { return !allowedRedirect(u) }) {
		writeError(w, http.StatusBadRequest, "invalid_redirect_uri", "only loopback and vscode.dev addresses can be registered")
		return
	}
	if len([]rune(req.Name)) > maxName || strings.ContainsFunc(req.Name, func(c rune) bool { return !unicode.IsPrint(c) }) ||
		(len(req.GrantTypes) > 0 && !slices.Contains(req.GrantTypes, grantCode)) ||
		(len(req.Responses) > 0 && !slices.Contains(req.Responses, paramCode)) {
		writeError(w, http.StatusBadRequest, errMetadata, "the name, grant types or response types are not supported")
		return
	}
	issued := s.config.Now().Unix()
	// Strings and a number always marshal.
	data, _ := json.Marshal(registration{Name: req.Name, Redirects: req.Redirects, Issued: issued})
	payload := base64.RawURLEncoding.EncodeToString(data)
	w.Header().Set(cacheControl, noStore)
	writeJSON(w, http.StatusCreated, map[string]any{
		paramClient:                  clientPrefix + payload + "." + s.mac("client", payload),
		"client_id_issued_at":        issued,
		"client_name":                req.Name,
		"redirect_uris":              req.Redirects,
		"grant_types":                []string{grantCode, grantRefresh},
		"response_types":             []string{paramCode},
		"token_endpoint_auth_method": "none",
	})
}

// client reads a client ID this server signed. The signature is compared as text, so that no
// second encoding of it passes.
func (s *Server) client(id string) (registration, bool) {
	var reg registration
	rest, ok := strings.CutPrefix(id, clientPrefix)
	payload, signature, found := strings.Cut(rest, ".")
	if !ok || !found || !hmac.Equal([]byte(signature), []byte(s.mac("client", payload))) {
		return reg, false
	}
	data, err := base64.RawURLEncoding.DecodeString(payload)
	return reg, err == nil && json.Unmarshal(data, &reg) == nil
}

// redirectURL parses an address a code may go to at all: http on loopback, or https on vscode.dev.
func redirectURL(raw string) (*url.URL, bool) {
	u, err := url.Parse(raw)
	if err != nil || u.User != nil || u.Opaque != "" || strings.Contains(raw, "#") {
		return nil, false
	}
	switch u.Scheme {
	case "http":
		return u, loopback(u.Hostname())
	case "https":
		return u, u.Host == "vscode.dev" || u.Host == "insiders.vscode.dev"
	default:
		return nil, false
	}
}

func allowedRedirect(raw string) bool {
	_, ok := redirectURL(raw)
	return ok
}

func loopback(host string) bool {
	return host == "localhost" || host == "127.0.0.1" || host == "::1"
}

// registered tells whether raw is one of the client's addresses. A loopback address may have any
// port (RFC 8252 section 7.3), and every other one matches exactly.
func registered(reg registration, raw string) bool {
	u, ok := redirectURL(raw)
	if !ok {
		return false
	}
	return slices.ContainsFunc(reg.Redirects, func(other string) bool {
		o, valid := redirectURL(other)
		if !valid || u.Scheme != "http" || o.Scheme != "http" {
			return other == raw
		}
		return o.Hostname() == u.Hostname() && o.EscapedPath() == u.EscapedPath() &&
			o.RawQuery == u.RawQuery && o.ForceQuery == u.ForceQuery
	})
}
