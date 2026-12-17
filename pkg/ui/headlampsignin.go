package ui

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"sync"
	"time"

	authenticationv1 "k8s.io/api/authentication/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	clusterv1 "sigs.k8s.io/cluster-api/api/core/v1beta2"

	"github.com/kubehenge/kubehenge/pkg/provisioner"
)

type headlampSignIn struct {
	mu      sync.Mutex
	token   string
	expires time.Time
	retry   time.Time
	done    <-chan struct{}
	cancel  context.CancelFunc
	user    string
	cluster string
}

func (in *headlampSignIn) end() {
	if in.cancel != nil {
		in.cancel()
	}
}

func (h *Headlamp) forgetSignIns(match func(key string, in *headlampSignIn) bool) []*headlampSignIn {
	var forgotten []*headlampSignIn
	for k, in := range h.signIns {
		if match(k, in) {
			delete(h.signIns, k)
			forgotten = append(forgotten, in)
		}
	}
	return forgotten
}

func (h *Headlamp) dropSignIns(match func(key string, in *headlampSignIn) bool) {
	for _, in := range h.forgetSignIns(match) {
		in.end()
	}
}

const (
	headlampTokenLifetime = time.Hour
	minTokenLifetime      = 10 * time.Minute
	headlampTokenMargin   = 5 * time.Minute
)

var headlampCookieName = regexp.MustCompile(`[^a-zA-Z0-9_-]`)

const maxHeadlampCookieCluster = 50

const headlampOpenPath = "/kubehenge/open/"

func (s *Server) signInToHeadlamp(r *http.Request, u user) <-chan struct{} {
	rest, ok := strings.CutPrefix(r.URL.Path, "/clusters/")
	if !ok {
		return nil
	}
	cluster, _, ok := strings.Cut(rest, "/")
	if !ok || r.Header.Get("Authorization") != "" || ownHeadlampToken(r, cluster) {
		return nil
	}
	token, in, err := s.headlampToken(r.Context(), u, cluster)
	if err != nil {
		s.Log.WarnContext(r.Context(), "headlamp sign-in", "user", u.ticket.Username, "cluster", cluster, "error", err)
	}
	if token == "" || in == nil {
		return nil
	}
	r.Header.Set("Authorization", "Bearer "+token)
	return in.done
}

func ownHeadlampToken(r *http.Request, cluster string) bool {
	name := headlampCookieName.ReplaceAllString(cluster, "")
	if len(name) > maxHeadlampCookieCluster {
		name = name[:maxHeadlampCookieCluster]
	}
	c, err := r.Cookie("headlamp-auth-" + name + ".0")
	return err == nil && c.Value != ""
}

func signedOutKey(u user, cluster string) string { return u.session.id + "\x00" + cluster }

func (s *Server) headlampToken(ctx context.Context, u user, cluster string) (string, *headlampSignIn, error) {
	access, err := s.headlampAccess(ctx, u, cluster)
	if err != nil || !access.admin {
		return "", nil, err
	}
	h := s.Headlamp
	h.mu.Lock()
	uid, known := h.uids[cluster]
	_, signedOut := h.signedOut[signedOutKey(u, cluster)]
	if !known {
		prefix := signedOutKey(u, cluster) + "\x00"
		h.dropSignIns(func(k string, _ *headlampSignIn) bool { return strings.HasPrefix(k, prefix) })
	}
	if !known || signedOut {
		h.mu.Unlock()
		return "", nil, nil
	}
	key := signedOutKey(u, cluster) + "\x00" + string(uid)
	in := h.signIns[key]
	if in == nil {
		if h.signIns == nil {
			h.signIns = map[string]*headlampSignIn{}
		}
		in = &headlampSignIn{user: u.ticket.Username, cluster: cluster}
		life, stop := context.WithCancel(context.Background())
		in.done, in.cancel = life.Done(), stop
		h.signIns[key] = in
	}
	h.mu.Unlock()

	in.mu.Lock()
	defer in.mu.Unlock()
	now := s.now()
	kept := ""
	if now.Before(in.expires) {
		kept = in.token
	}
	if (kept != "" && in.expires.Sub(now) > headlampTokenMargin) || now.Before(in.retry) {
		return kept, in, nil
	}
	in.retry = now.Add(headlampPrivilegeTTL)
	c := &clusterv1.Cluster{UID: uid}
	c.Namespace, c.Name, _ = strings.Cut(cluster, ".")
	token, expires, err := s.mintHeadlampToken(ctx, u, c, now)
	switch {
	case err != nil:
		return kept, in, err
	case token == "":
		in.token, in.expires = "", time.Time{}
		return "", nil, nil
	}
	in.token, in.expires = token, expires
	return token, in, nil
}

func (s *Server) mintHeadlampToken(ctx context.Context, u user, c *clusterv1.Cluster, now time.Time) (string, time.Time, error) {
	kube := s.currentKube()
	if kube == nil {
		return "", time.Time{}, nil
	}
	issuer, _, err := s.reach(ctx, kube, c, provisioner.IdentityHeadlampIssuer)
	if err != nil || issuer == nil {
		return "", time.Time{}, err
	}
	lifetime := max(min(headlampTokenLifetime, u.session.created.Add(s.sessions.maxAge).Sub(now)), minTokenLifetime)
	seconds := int64(lifetime / time.Second)
	made, err := issuer.Kube.CoreV1().ServiceAccounts(metav1.NamespaceSystem).CreateToken(ctx, provisioner.HeadlampAccount,
		&authenticationv1.TokenRequest{Spec: authenticationv1.TokenRequestSpec{ExpirationSeconds: &seconds}}, metav1.CreateOptions{})
	if err != nil {
		return "", time.Time{}, fmt.Errorf("making a token of %s: %w", provisioner.HeadlampAccount, err)
	}
	if made.Status.Token == "" {
		return "", time.Time{}, errors.New("the cluster made no token")
	}
	expires := made.Status.ExpirationTimestamp.Time
	s.Log.InfoContext(ctx, "headlamp sign-in", "user", u.ticket.Username, "cluster", c.Namespace+"/"+c.Name,
		"credentialID", credentialID(made.Status.Token), "expires", expires.UTC().Format(time.RFC3339))
	return made.Status.Token, expires, nil
}

func credentialID(token string) string {
	_, rest, ok := strings.Cut(token, ".")
	payload, signature, ok2 := strings.Cut(rest, ".")
	if !ok || !ok2 || strings.Contains(signature, ".") {
		return ""
	}
	raw, err := base64.RawURLEncoding.DecodeString(payload)
	if err != nil {
		return ""
	}
	var claims struct {
		JTI string `json:"jti"`
	}
	if json.Unmarshal(raw, &claims) != nil || claims.JTI == "" {
		return ""
	}
	return "JTI=" + claims.JTI
}

func (s *Server) headlampEncoded(w http.ResponseWriter, r *http.Request, u user, tail string) bool {
	encoded, route, _ := strings.Cut(tail, "/")
	raw, err := base64.RawURLEncoding.DecodeString(encoded)
	if err != nil || len(raw) == 0 {
		http.Error(w, "malformed cluster", http.StatusBadRequest)
		return false
	}
	cluster := string(raw)
	post := r.Method == http.MethodPost
	read := r.Method == http.MethodGet || r.Method == http.MethodHead
	offered := (post && (route == "clear-token" || route == "oidc-logout")) || (read && route == "oidc-logout/redirect")
	if !offered {
		http.Error(w, "not offered here", http.StatusForbidden)
		return false
	}
	if !s.headlampSees(w, r, u, cluster) {
		return false
	}
	if route == "clear-token" {
		s.signOutOfHeadlamp(r.Context(), u, cluster)
	}
	return true
}

func (s *Server) signOutOfHeadlamp(ctx context.Context, u user, cluster string) {
	h := s.Headlamp
	key := signedOutKey(u, cluster)
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.signedOut == nil {
		h.signedOut = map[string]time.Time{}
	}
	h.signedOut[key] = u.session.created.Add(s.sessions.maxAge)
	h.dropSignIns(func(k string, _ *headlampSignIn) bool { return strings.HasPrefix(k, key+"\x00") })
	s.Log.InfoContext(ctx, "headlamp sign-out", "user", u.ticket.Username, "cluster", cluster)
}

func (s *Server) openInHeadlamp(w http.ResponseWriter, r *http.Request, u user) {
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	cluster, rest, _ := strings.Cut(strings.TrimPrefix(r.URL.Path, headlampOpenPath), "/")
	if !s.headlampSees(w, r, u, cluster) {
		return
	}
	h := s.Headlamp
	h.mu.Lock()
	delete(h.signedOut, signedOutKey(u, cluster))
	h.mu.Unlock()
	to := "/c/" + cluster
	if rest != "" {
		to += "/" + rest
	}
	http.Redirect(w, r, (&url.URL{Path: to}).String(), http.StatusSeeOther)
}

func (h *Headlamp) pruneHeadlampSignIns(now time.Time) {
	h.mu.Lock()
	defer h.mu.Unlock()
	for key, in := range h.signIns {
		if !in.mu.TryLock() {
			continue
		}
		if !now.Before(in.expires) && !now.Before(in.retry) {
			delete(h.signIns, key)
			in.end()
		}
		in.mu.Unlock()
	}
	for key, until := range h.signedOut {
		if !now.Before(until) {
			delete(h.signedOut, key)
		}
	}
}
