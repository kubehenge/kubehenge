package ui

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/http/httputil"
	"net/url"
	"strings"
	"time"

	corev1 "k8s.io/api/core/v1"
	discoveryv1 "k8s.io/api/discovery/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/rest"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/kubehenge/kubehenge/pkg/podforward"
	"github.com/kubehenge/kubehenge/pkg/provisioner"
)

// DashboardTarget is the pod and port behind a dashboard's Service, and how to reach them.
type DashboardTarget struct {
	Server    string
	CA        []byte
	Token     string
	Namespace string
	Pod       string
	Port      int
}

// DashboardDial connects to a dashboard's pod.
type DashboardDial func(ctx context.Context, t *DashboardTarget) (net.Conn, error)

const (
	dashboardRouteTTL    = 30 * time.Second
	dashboardSessionPoll = time.Second
	dashboardIdleConns   = 8
	// Browsers share cookies between the ports of a host, so each cluster's are renamed with this.
	dashboardCookiePrefix = "kh-dash-"
)

type dashboardRoute struct {
	target    DashboardTarget
	transport *http.Transport
	until     time.Time
}

func (r *dashboardRoute) closeIdle() {
	if r.transport != nil {
		r.transport.CloseIdleConnections()
	}
}

// Headers a dashboard could take as proof of who is asking.
var identityHeaders = []string{"X-Forwarded-", "X-Auth-Request-", "X-Remote-", "X-Webauth-", "Remote-", "Impersonate-"}

// fromHere says whether a browser request comes from a page of the origin it asks, or from no page.
// A request without either header is no browser's page.
func fromHere(r *http.Request, public string) bool {
	if site := r.Header.Get("Sec-Fetch-Site"); site != "" {
		return site == "same-origin" || site == "none"
	}
	origin := r.Header.Get("Origin")
	if origin == "" {
		return true
	}
	u, err := url.Parse(origin)
	if err != nil || u.Host == "" {
		return false
	}
	if strings.EqualFold(u.Host, r.Host) {
		return true
	}
	at, err := url.Parse(public)
	return err == nil && strings.EqualFold(u.Host, at.Host)
}

// ownPages refuses changes and WebSockets from other origins. Another port of this host is the same
// site, so the cookie alone does not tell them apart.
func (s *Server) ownPages(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		read := r.Method == http.MethodGet || r.Method == http.MethodHead || r.Method == http.MethodOptions
		if (!read || r.Header.Get("Upgrade") != "") && r.URL.Path != "/mcp" && !fromHere(r, s.PublicAddress()) {
			writeError(w, http.StatusForbidden, "refused: not from Kubehenge's pages")
			return
		}
		next.ServeHTTP(w, r)
	})
}

func navigation(r *http.Request) bool {
	if r.Method != http.MethodGet || r.Header.Get("Upgrade") != "" {
		return false
	}
	if mode := r.Header.Get("Sec-Fetch-Mode"); mode != "" {
		return mode == "navigate" && r.Header.Get("Sec-Fetch-Dest") == "document"
	}
	return strings.Contains(r.Header.Get("Accept"), "text/html")
}

func (s *Server) dashboardGate(l *dashboardListener) http.Handler {
	prefix := dashboardCookiePrefix + string(l.uid) + "."
	proxy := &httputil.ReverseProxy{
		Rewrite:        func(pr *httputil.ProxyRequest) { rewriteDashboard(pr, prefix) },
		ModifyResponse: func(resp *http.Response) error { keepDashboardApart(resp, prefix); return nil },
		Transport:      dashboardTransport{s: s, l: l},
		ErrorHandler: func(w http.ResponseWriter, r *http.Request, err error) {
			s.Log.WarnContext(r.Context(), "dashboard", "cluster", l.cluster.String(), "error", err)
			http.Error(w, "The dashboard does not answer yet. Reload in a moment.", http.StatusBadGateway)
		},
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h := w.Header()
		h.Set("Strict-Transport-Security", hsts)
		h.Set("X-Content-Type-Options", "nosniff")
		h.Set("Referrer-Policy", "same-origin")
		h.Set("X-Frame-Options", "SAMEORIGIN")
		h.Set("Content-Security-Policy", "frame-ancestors 'self'")
		h.Set("Cross-Origin-Resource-Policy", "same-origin")
		h.Set("Cross-Origin-Opener-Policy", "same-origin")
		// A service worker would outlive the cluster on a port the next one gets.
		if r.Header.Get("Service-Worker") != "" {
			http.Error(w, "not offered here", http.StatusForbidden)
			return
		}
		if !fromHere(r, "") && !navigation(r) {
			http.Error(w, "refused: not from this dashboard's pages", http.StatusForbidden)
			return
		}
		u, ok := s.dashboardUser(w, r, l)
		if !ok {
			return
		}
		visible, err := s.dashboardVisible(r.Context(), u, l)
		if err != nil {
			s.proxmoxError(w, r, err)
			return
		}
		if !visible {
			http.Error(w, "no such cluster", http.StatusNotFound)
			return
		}
		l.touch(s.now(), 1)
		defer func() { l.touch(s.now(), -1) }()
		ctx, cancel := context.WithCancel(r.Context())
		defer cancel()
		go s.cancelOnSignOut(ctx, cancel, r)
		proxy.ServeHTTP(w, r.WithContext(ctx))
	})
}

// cancelOnSignOut ends a WebSocket or a stream once its session is over.
func (s *Server) cancelOnSignOut(ctx context.Context, cancel context.CancelFunc, r *http.Request) {
	tick := time.NewTicker(dashboardSessionPoll)
	defer tick.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
			if s.sessions.lookup(r) == nil {
				cancel()
				return
			}
		}
	}
}

func (s *Server) dashboardUser(w http.ResponseWriter, r *http.Request, l *dashboardListener) (user, bool) {
	sess, _ := s.acting(r)
	if sess != nil {
		if ticket := s.sessions.signedIn(r.Context(), sess); ticket != nil {
			return user{session: sess, ticket: ticket}, true
		}
	}
	switch {
	case !navigation(r):
		http.Error(w, "not signed in", http.StatusUnauthorized)
	case r.Header.Get("Sec-Fetch-Site") == "cross-site":
		// The session's cookie is strict, so a link from elsewhere arrives without it. Loading the
		// page once more from here sends it.
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_, _ = w.Write([]byte(`<!doctype html><meta http-equiv="refresh" content="0"><title>Dashboard</title>`))
	default:
		page := originOf(r, s.Dashboards.InterfacePort) + "/clusters/" + url.PathEscape(l.cluster.Namespace) + "/" + url.PathEscape(l.cluster.Name) + "/dashboard"
		http.Redirect(w, r, page, http.StatusSeeOther) //nolint:gosec // to the host the browser asked for, checked as a host name
	}
	return user{}, false
}

// dashboardVisible is who may open Headlamp for the cluster: whoever sees its pool.
func (s *Server) dashboardVisible(ctx context.Context, u user, l *dashboardListener) (bool, error) {
	pool, err := s.poolPath(l.cluster.Namespace, l.cluster.Name)
	if err != nil {
		return false, err
	}
	now := s.now()
	l.mu.Lock()
	e, cached := l.seen[u.ticket.Username]
	l.mu.Unlock()
	if cached && now.Before(e.until) {
		return e.visible, nil
	}
	privs, err := s.Accounts.Privileges(ctx, u.ticket, pool)
	if err != nil {
		return false, fmt.Errorf("the privileges on %s: %w", pool, err)
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	l.seen[u.ticket.Username] = seenEntry{visible: privs.Has(privSee), until: now.Add(headlampPrivilegeTTL)}
	return privs.Has(privSee), nil
}

func rewriteDashboard(pr *httputil.ProxyRequest, prefix string) {
	pr.Out.URL.Scheme, pr.Out.URL.Host = "http", "dashboard.invalid"
	pr.Out.Host = pr.In.Host
	for name := range pr.Out.Header {
		plain := http.CanonicalHeaderKey(strings.ReplaceAll(name, "_", "-"))
		for _, identity := range identityHeaders {
			if strings.HasPrefix(plain, identity) {
				delete(pr.Out.Header, name)
			}
		}
	}
	pr.SetXForwarded()
	pr.Out.Header.Del("Cookie")
	for _, c := range pr.In.Cookies() {
		if name, ok := strings.CutPrefix(c.Name, prefix); ok && name != "" {
			c.Name = name
			pr.Out.AddCookie(c)
		}
	}
}

func keepDashboardApart(resp *http.Response, prefix string) {
	cookies := resp.Cookies()
	resp.Header.Del("Set-Cookie")
	for _, c := range cookies {
		c.Name, c.Domain = prefix+c.Name, ""
		c.Secure, c.HttpOnly = true, true
		resp.Header.Add("Set-Cookie", c.String())
	}
	// Clearing site data would sign the browser out of the interface too.
	for _, name := range []string{
		"Clear-Site-Data", "Service-Worker-Allowed", "Strict-Transport-Security",
		"Access-Control-Allow-Origin", "Access-Control-Allow-Credentials",
	} {
		resp.Header.Del(name)
	}
}

// dashboardTransport sends a request to the pod behind the cluster's dashboard Service.
type dashboardTransport struct {
	s *Server
	l *dashboardListener
}

func (t dashboardTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	transport, err := t.s.dashboardRouteOf(r.Context(), t.l)
	if err != nil {
		return nil, err
	}
	resp, err := transport.RoundTrip(r)
	if err != nil {
		t.l.mu.Lock()
		t.l.route.until = time.Time{}
		t.l.mu.Unlock()
		return nil, fmt.Errorf("the dashboard: %w", err)
	}
	return resp, nil
}

// dashboardRouteOf is the transport to the dashboard's pod, looked up again every half minute.
func (s *Server) dashboardRouteOf(ctx context.Context, l *dashboardListener) (*http.Transport, error) {
	l.mu.Lock()
	route := l.route
	l.mu.Unlock()
	if s.now().Before(route.until) {
		return route.transport, nil
	}
	target, err := s.dashboardTarget(ctx, l)
	if err != nil {
		return nil, err
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	old := &l.route
	if old.transport == nil || old.target.Pod != target.Pod || old.target.Port != target.Port || old.target.Token != target.Token {
		old.closeIdle()
		dial := s.Dashboards.Dial
		if dial == nil {
			dial = forwardDashboard
		}
		l.route.transport = &http.Transport{
			DialContext:         func(ctx context.Context, _, _ string) (net.Conn, error) { return dial(ctx, target) },
			DisableCompression:  true,
			IdleConnTimeout:     dashboardTidyEvery,
			MaxIdleConnsPerHost: dashboardIdleConns,
		}
	}
	l.route.target, l.route.until = *target, s.now().Add(dashboardRouteTTL)
	return l.route.transport, nil
}

func (s *Server) dashboardTarget(ctx context.Context, l *dashboardListener) (*DashboardTarget, error) {
	kube := s.currentKube()
	if kube == nil {
		return nil, errors.New("the management cluster is not set up yet")
	}
	c, err := s.dashboardCluster(ctx, kube, l)
	if err != nil {
		return nil, err
	}
	d, err := provisioner.ClusterDashboard(ctx, kube, s.ClassNamespace, c)
	if err != nil {
		return nil, fmt.Errorf("the cluster's dashboard: %w", err)
	}
	if d == nil {
		return nil, errors.New("the cluster has no dashboard")
	}
	secret := &corev1.Secret{}
	name := provisioner.IdentitySecretName(c.Name, provisioner.IdentityDashboard)
	if err = kube.Get(ctx, client.ObjectKey{Namespace: c.Namespace, Name: name}, secret); err != nil {
		return nil, fmt.Errorf("reading Secret %s: %w", name, err)
	}
	if secret.Annotations[provisioner.DashboardTargetAnnotation] != d.Target() {
		return nil, errors.New("the dashboard's identity is not ready")
	}
	t := &DashboardTarget{
		Server: string(secret.Data[provisioner.IdentityServerKey]), CA: secret.Data[provisioner.IdentityCAKey],
		Token: string(secret.Data[provisioner.IdentityTokenKey]), Namespace: d.Namespace,
	}
	return t, s.findDashboardPod(ctx, t, d)
}

// findDashboardPod fills in a ready pod of the Service and the port it listens on.
func (s *Server) findDashboardPod(ctx context.Context, t *DashboardTarget, d *provisioner.Dashboard) error {
	workload, err := s.connect(t.Server, t.CA, t.Token)
	if err != nil {
		return err
	}
	defer workload.close()
	service, err := workload.Kube.CoreV1().Services(d.Namespace).Get(ctx, d.Service, metav1.GetOptions{})
	if err != nil {
		return fmt.Errorf("the dashboard's Service: %w", err)
	}
	var portName string
	for _, p := range service.Spec.Ports {
		if int(p.Port) == d.Port {
			portName = p.Name
		}
	}
	list, err := workload.Kube.DiscoveryV1().EndpointSlices(d.Namespace).List(ctx, metav1.ListOptions{LabelSelector: discoveryv1.LabelServiceName + "=" + d.Service})
	if err != nil {
		return fmt.Errorf("the dashboard's endpoints: %w", err)
	}
	for i := range list.Items {
		if pod, port, ok := readyEndpoint(&list.Items[i], portName); ok {
			t.Pod, t.Port = pod, port
			return nil
		}
	}
	return fmt.Errorf("no pod of Service %s is ready", d.Target())
}

func readyEndpoint(slice *discoveryv1.EndpointSlice, portName string) (string, int, bool) {
	var port int
	for _, p := range slice.Ports {
		if p.Port != nil && (p.Name == nil && portName == "" || p.Name != nil && *p.Name == portName) {
			port = int(*p.Port)
		}
	}
	for _, e := range slice.Endpoints {
		ready := e.Conditions.Ready == nil || *e.Conditions.Ready
		if port != 0 && ready && e.TargetRef != nil && e.TargetRef.Kind == "Pod" {
			return e.TargetRef.Name, port, true
		}
	}
	return "", 0, false
}

func forwardDashboard(_ context.Context, t *DashboardTarget) (net.Conn, error) {
	cfg := &rest.Config{Host: t.Server, BearerToken: t.Token, UserAgent: "kubehenge-interface"}
	cfg.CAData = t.CA
	conn, err := podforward.Dial(cfg, t.Namespace, t.Pod)
	if err != nil {
		return nil, fmt.Errorf("reaching the dashboard: %w", err)
	}
	return podforward.Port(conn, t.Pod, t.Port, 0) //nolint:wrapcheck // Port names the pod
}
