package oauth

import (
	"crypto/hmac"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"unicode"
)

const (
	clientPrefix = "khc_"
	maxName      = 100
	maxRedirects = 8
	maxRedirect  = 256
)

var knownClients = map[string]string{
	"https://claude.ai/api/mcp/auth_callback":               "Claude (claude.ai)",
	"https://chatgpt.com/connector_platform_oauth_redirect": "ChatGPT",
	"https://www.cursor.com/agents/mcp/oauth/callback":      "Cursor",
}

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

func (s *Server) register(w http.ResponseWriter, r *http.Request) {
	var req registrationRequest
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, maxBody))
	if err == nil {
		err = json.Unmarshal(body, &req)
	}
	if err != nil {
		status := http.StatusBadRequest
		if _, tooLarge := errors.AsType[*http.MaxBytesError](err); tooLarge {
			status = http.StatusRequestEntityTooLarge
		}
		writeError(w, status, errMetadata, "the body is not the JSON of a client")
		return
	}
	// RFC 7591 section 3.2.1 lets the server replace the metadata a client asks for.
	redirects := slices.DeleteFunc(req.Redirects, func(u string) bool { return len(u) > maxRedirect || !allowedRedirect(u) })
	if len(redirects) == 0 || len(redirects) > maxRedirects {
		writeError(w, http.StatusBadRequest, "invalid_redirect_uri", "register 1 to 8 short addresses: loopback, vscode.dev, claude.ai, ChatGPT or Cursor")
		return
	}
	if (len(req.GrantTypes) > 0 && !slices.Contains(req.GrantTypes, grantCode)) ||
		(len(req.Responses) > 0 && !slices.Contains(req.Responses, paramCode)) {
		writeError(w, http.StatusBadRequest, errMetadata, "the grant types or response types are not supported")
		return
	}
	name, issuedSec := cleanName(req.Name), s.config.Now().Unix()
	data, err := json.Marshal(registration{Name: name, Redirects: redirects, Issued: issuedSec})
	if err != nil {
		writeError(w, http.StatusBadRequest, errMetadata, "the metadata cannot be kept")
		return
	}
	payload := base64.RawURLEncoding.EncodeToString(data)
	w.Header().Set(cacheControl, noStore)
	writeJSON(w, http.StatusCreated, map[string]any{
		paramClient:                  clientPrefix + payload + "." + s.mac("client", payload),
		"client_id_issued_at":        issuedSec,
		"client_name":                name,
		"redirect_uris":              redirects,
		"grant_types":                []string{grantCode, grantRefresh},
		"response_types":             []string{paramCode},
		"token_endpoint_auth_method": authNone,
	})
}

func cleanName(name string) string {
	kept := []rune(strings.Map(func(c rune) rune {
		if unicode.IsPrint(c) {
			return c
		}
		return -1
	}, strings.Join(strings.Fields(name), " ")))
	return strings.TrimSpace(string(kept[:min(len(kept), maxName)]))
}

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

func (s *Server) ClientName(id string) string {
	reg, ok := s.client(id)
	if !ok {
		return ""
	}
	for _, redirect := range reg.Redirects {
		if name := knownClient(redirect); name != "" {
			return name
		}
	}
	return reg.Name
}

func (s *Server) Loopback(id string) bool {
	reg, ok := s.client(id)
	return ok && !slices.ContainsFunc(reg.Redirects, func(raw string) bool {
		u, valid := redirectURL(raw)
		return !valid || u.Scheme != schemeHTTP
	})
}

var chatGPTConnector = regexp.MustCompile(`^https://chatgpt\.com/connector/oauth/[A-Za-z0-9_-]+$`)

func knownClient(raw string) string {
	if chatGPTConnector.MatchString(raw) {
		return "ChatGPT"
	}
	return knownClients[raw]
}

func redirectURL(raw string) (*url.URL, bool) {
	u, err := url.Parse(raw)
	if err != nil || u.User != nil || u.Opaque != "" || strings.Contains(raw, "#") {
		return nil, false
	}
	switch u.Scheme {
	case schemeHTTP:
		return u, loopback(u.Hostname())
	case "https":
		return u, knownClient(raw) != "" || (u.Host == "vscode.dev" || u.Host == "insiders.vscode.dev") && u.EscapedPath() == "/redirect"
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

func registered(reg registration, raw string) bool {
	u, ok := redirectURL(raw)
	if !ok {
		return false
	}
	return slices.ContainsFunc(reg.Redirects, func(other string) bool {
		o, valid := redirectURL(other)
		if !valid || u.Scheme != schemeHTTP || o.Scheme != schemeHTTP {
			return other == raw
		}
		return o.Hostname() == u.Hostname() && o.EscapedPath() == u.EscapedPath() &&
			o.RawQuery == u.RawQuery && o.ForceQuery == u.ForceQuery
	})
}
