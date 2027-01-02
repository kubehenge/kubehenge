package ui

import (
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net"
	"net/http"
	"os"
	"strconv"
	"sync"
	"time"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/types"
	clusterv1 "sigs.k8s.io/cluster-api/api/core/v1beta2"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/kubehenge/kubehenge/pkg/provisioner"
)

const (
	dashboardIdle      = time.Hour
	dashboardTidyEvery = time.Minute
	// A local port below this needs root to bind, so the port-forward command moves it up.
	firstUnprivilegedPort = 1024
	privilegedPortShift   = 8000
)

// Dashboards serves each cluster's outside dashboard on a port of its own, from First to Last.
type Dashboards struct {
	First, Last   int
	InterfacePort int
	Host          string
	TLS           *tls.Config
	// StateFile keeps each cluster's port across restarts, empty to keep them in memory alone.
	StateFile string
	Dial      DashboardDial

	mu    sync.Mutex
	ports map[types.UID]int
	open  map[types.UID]*dashboardListener
}

type dashboardListener struct {
	uid     types.UID
	cluster client.ObjectKey
	port    int
	server  *http.Server
	socket  net.Listener
	cancel  context.CancelFunc

	mu     sync.Mutex
	used   time.Time
	active int
	route  dashboardRoute
	seen   map[string]seenEntry
}

var errNoDashboardPort = errors.New("every dashboard port is in use")

func dashboardCommand(d *provisioner.Dashboard) string {
	local := d.Port
	if local < firstUnprivilegedPort {
		local += privilegedPortShift
	}
	return fmt.Sprintf("kubectl -n %s port-forward svc/%s %d:%d", d.Namespace, d.Service, local, d.Port)
}

type dashboardOpened struct {
	URL     string `json:"url,omitempty"`
	Command string `json:"command,omitempty"`
}

func (s *Server) openDashboard(w http.ResponseWriter, r *http.Request, u user) {
	c, _, ok := s.cluster(w, r, u)
	if !ok {
		return
	}
	d, err := provisioner.ClusterDashboard(r.Context(), u.kube, s.ClassNamespace, c)
	if err != nil {
		s.kubeError(w, r, err)
		return
	}
	if d == nil {
		writeError(w, http.StatusNotFound, "this cluster has no dashboard")
		return
	}
	port, err := s.dashboardPort(r.Context(), c)
	if err != nil {
		s.Log.WarnContext(r.Context(), "dashboard", "cluster", c.Namespace+"/"+c.Name, "error", err)
		writeJSON(w, http.StatusOK, dashboardOpened{Command: dashboardCommand(d)})
		return
	}
	// The dashboard has to be on the host the browser is on, or the session's cookie stays behind.
	writeJSON(w, http.StatusOK, dashboardOpened{URL: originOf(r, port) + "/"})
}

// originOf is the scheme, the host the browser asked for and another port of it.
func originOf(r *http.Request, port int) string {
	scheme, standard := schemeHTTPS, httpsPort
	if r.TLS == nil {
		scheme, standard = "http", 80
	}
	host := browserHost(r)
	if port != 0 && port != standard {
		host += ":" + strconv.Itoa(port)
	}
	return scheme + "://" + host
}

// dashboardPort opens the cluster's listener, if it is not open, and says its port.
func (s *Server) dashboardPort(ctx context.Context, c *clusterv1.Cluster) (int, error) {
	d := s.Dashboards
	if d == nil {
		return 0, errors.New("dashboard ports are switched off")
	}
	s.tidyDashboards(ctx)
	d.mu.Lock()
	defer d.mu.Unlock()
	if l := d.open[c.UID]; l != nil {
		l.touch(s.now(), 0)
		return l.port, nil
	}
	d.load()
	taken := map[int]bool{}
	for uid, port := range d.ports {
		taken[port] = uid != c.UID
	}
	candidates := make([]int, 0, d.Last-d.First+1)
	if kept, ok := d.ports[c.UID]; ok && kept >= d.First && kept <= d.Last {
		candidates = append(candidates, kept)
	}
	for port := d.First; port <= d.Last; port++ {
		candidates = append(candidates, port)
	}
	for _, port := range candidates {
		if taken[port] {
			continue
		}
		l, err := s.listenDashboard(ctx, c, port)
		if err != nil {
			s.Log.WarnContext(ctx, "dashboard port", "port", port, "error", err)
			taken[port] = true
			continue
		}
		d.open[c.UID] = l
		d.ports[c.UID] = port
		if err := d.save(); err != nil {
			s.Log.WarnContext(ctx, "keeping the dashboard ports", "error", err)
		}
		return port, nil
	}
	return 0, errNoDashboardPort
}

func (s *Server) listenDashboard(request context.Context, c *clusterv1.Cluster, port int) (*dashboardListener, error) {
	d := s.Dashboards
	ctx, cancel := context.WithCancel(context.WithoutCancel(request))
	var lc net.ListenConfig
	ln, err := lc.Listen(ctx, "tcp", net.JoinHostPort(d.Host, strconv.Itoa(port)))
	if err != nil {
		cancel()
		return nil, fmt.Errorf("listening for a dashboard: %w", err)
	}
	if d.TLS != nil {
		ln = tls.NewListener(ln, d.TLS)
	}
	l := &dashboardListener{uid: c.UID, cluster: client.ObjectKeyFromObject(c), port: port, socket: ln, cancel: cancel, used: s.now(), seen: map[string]seenEntry{}}
	l.server = &http.Server{
		Handler:           withRequestID(s.withClientAddress(s.dashboardGate(l))),
		BaseContext:       func(net.Listener) context.Context { return ctx },
		ReadHeaderTimeout: dashboardHeaderTimeout,
		IdleTimeout:       dashboardTidyEvery,
	}
	go func() {
		if err := l.server.Serve(ln); !errors.Is(err, http.ErrServerClosed) && ctx.Err() == nil {
			s.Log.ErrorContext(ctx, "dashboard listener", "port", port, "error", err)
		}
	}()
	return l, nil
}

const dashboardHeaderTimeout = 10 * time.Second

func (l *dashboardListener) touch(now time.Time, active int) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.used = now
	l.active += active
}

func (l *dashboardListener) idle(now time.Time) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.active == 0 && now.Sub(l.used) >= dashboardIdle
}

func (l *dashboardListener) close() {
	l.cancel()
	// The server closes only a listener it already serves.
	_ = l.socket.Close()
	_ = l.server.Close()
	l.route.closeIdle()
}

// tidyDashboards closes the idle listeners and those of clusters that are gone, and frees the
// ports of the latter.
func (s *Server) tidyDashboards(ctx context.Context) {
	d := s.Dashboards
	var living map[types.UID]bool
	if kube := s.currentKube(); kube != nil {
		clusters, err := s.managedClusters(ctx, kube)
		if err != nil {
			s.Log.WarnContext(ctx, "dashboard ports", "error", err)
		} else {
			living = map[types.UID]bool{}
			for i := range clusters {
				living[clusters[i].UID] = true
			}
		}
	}
	gone := func(uid types.UID) bool { return living != nil && !living[uid] }
	d.mu.Lock()
	defer d.mu.Unlock()
	d.load()
	maps.DeleteFunc(d.open, func(uid types.UID, l *dashboardListener) bool {
		if !gone(uid) && !l.idle(s.now()) {
			return false
		}
		l.close()
		return true
	})
	kept := len(d.ports)
	maps.DeleteFunc(d.ports, func(uid types.UID, _ int) bool { return gone(uid) })
	if len(d.ports) != kept {
		if err := d.save(); err != nil {
			s.Log.WarnContext(ctx, "keeping the dashboard ports", "error", err)
		}
	}
}

func (s *Server) tidyDashboardsEvery(ctx context.Context, every time.Duration) {
	tick := time.NewTicker(every)
	defer tick.Stop()
	for {
		select {
		case <-ctx.Done():
			s.Dashboards.Close()
			return
		case <-tick.C:
			s.tidyDashboards(ctx)
		}
	}
}

// Close closes every listener and keeps the ports.
func (d *Dashboards) Close() {
	d.mu.Lock()
	defer d.mu.Unlock()
	for _, l := range d.open {
		l.close()
	}
	clear(d.open)
}

func (d *Dashboards) load() {
	if d.open == nil {
		d.open = map[types.UID]*dashboardListener{}
	}
	if d.ports != nil {
		return
	}
	d.ports = map[types.UID]int{}
	if d.StateFile == "" {
		return
	}
	raw, err := os.ReadFile(d.StateFile)
	if err == nil && json.Unmarshal(raw, &d.ports) != nil || d.ports == nil {
		d.ports = map[types.UID]int{}
	}
}

func (d *Dashboards) save() error {
	if d.StateFile == "" {
		return nil
	}
	raw, err := json.Marshal(d.ports)
	if err != nil {
		return fmt.Errorf("the dashboard ports: %w", err)
	}
	return writePublicFile(d.StateFile, raw)
}

// dashboardCluster is the listener's cluster as long as it is the one the listener was opened for.
func (s *Server) dashboardCluster(ctx context.Context, kube client.Client, l *dashboardListener) (*clusterv1.Cluster, error) {
	managed, err := s.namespaces(ctx, kube)
	if err != nil {
		return nil, err
	}
	c := &clusterv1.Cluster{}
	err = kube.Get(ctx, l.cluster, c)
	if apierrors.IsNotFound(err) || err == nil && (c.UID != l.uid || !managed.has(c.Namespace) || !provisioner.Owns(c, s.ClassNamespace)) {
		return nil, errors.New("no such cluster")
	}
	if err != nil {
		return nil, fmt.Errorf("reading the cluster: %w", err)
	}
	return c, nil
}
