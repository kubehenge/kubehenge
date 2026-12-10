package cli

import (
	"context"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"net/http/httputil"
	"net/netip"
	"net/url"
	"os"

	"github.com/spf13/cobra"

	"github.com/kubehenge/kubehenge/pkg/pve"
)

func newPVEProxyCommand(conn *pve.Config) *cobra.Command {
	var listen string
	var useFallbacks func() error
	cmd := &cobra.Command{
		Use:   "pve-proxy",
		Short: "Pass calls on to the Proxmox VE API, moving to another node's address when one is down",
		Long: `Pass every call on to the Proxmox VE API over verified HTTPS, with the credentials the call carries.
It runs beside a component that takes one Proxmox VE address, such as Cluster API's Proxmox provider
or the cloud controller manager, and gives that component failover between the nodes' addresses.
It holds no token and listens on loopback over plain HTTP.`,
		Args: noArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			if err := useFallbacks(); err != nil {
				return err
			}
			return runPVEProxy(cmd.Context(), conn, listen)
		},
	}
	useFallbacks = proxmoxFlags(cmd.Flags(), conn)
	cmd.Flags().StringVar(&listen, "listen", "127.0.0.1:8006", "address the component reaches the relay on. It must be a loopback address, since calls carry tokens over plain HTTP")
	return cmd
}

// loopbackAddress reports whether listen is a loopback IP address with a port.
func loopbackAddress(listen string) bool {
	host, _, err := net.SplitHostPort(listen)
	if err != nil {
		return false
	}
	ip, err := netip.ParseAddr(host)
	return err == nil && ip.IsLoopback()
}

func runPVEProxy(ctx context.Context, conn *pve.Config, listen string) error {
	if !loopbackAddress(listen) {
		return fmt.Errorf("--listen %q must be a loopback address and port, since calls carry tokens over plain HTTP", listen)
	}
	upstream, transport, err := conn.Upstream()
	if err != nil {
		return fmt.Errorf("reaching Proxmox VE: %w", err)
	}
	log := slog.New(slog.NewJSONHandler(os.Stderr, nil))
	log.Info("serving", "address", listen, "proxmox", upstream.String())
	return serveProxy(ctx, listen, pveRelay(upstream, transport, log))
}

// pveRelay passes every call on to upstream unchanged.
func pveRelay(upstream *url.URL, transport http.RoundTripper, log *slog.Logger) http.Handler {
	return &httputil.ReverseProxy{
		Rewrite:   func(r *httputil.ProxyRequest) { r.SetURL(upstream) },
		Transport: transport,
		ErrorLog:  slog.NewLogLogger(log.Handler(), slog.LevelWarn),
		ErrorHandler: func(w http.ResponseWriter, _ *http.Request, err error) {
			log.Warn("reaching Proxmox VE", "error", err.Error())
			http.Error(w, "Proxmox VE did not answer the relay", http.StatusBadGateway)
		},
	}
}
