package cli

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httputil"
	"net/netip"
	"net/url"
	"os"
	"strconv"
	"strings"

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

const maxRelayBody = 1 << 20

func pveRelay(upstream *url.URL, transport http.RoundTripper, log *slog.Logger) http.Handler {
	proxy := relayProxy(upstream, transport, log)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Body != nil && r.Body != http.NoBody {
			body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, maxRelayBody))
			if tooLarge := (*http.MaxBytesError)(nil); errors.As(err, &tooLarge) {
				http.Error(w, "the request is larger than the relay holds", http.StatusRequestEntityTooLarge)
				return
			} else if err != nil {
				http.Error(w, "the relay could not read the request", http.StatusBadRequest)
				return
			}
			r.Body = io.NopCloser(bytes.NewReader(body))
			r.GetBody = func() (io.ReadCloser, error) { return io.NopCloser(bytes.NewReader(body)), nil }
		}
		proxy.ServeHTTP(w, r)
	})
}

func relayProxy(upstream *url.URL, transport http.RoundTripper, log *slog.Logger) *httputil.ReverseProxy {
	return &httputil.ReverseProxy{
		Rewrite: func(r *httputil.ProxyRequest) {
			r.SetURL(upstream)
			// The transport then unpacks a compressed answer, so a failure's text can be repeated.
			r.Out.Header.Del("Accept-Encoding")
		},
		Transport:      transport,
		ModifyResponse: failAsInternalError,
		ErrorLog:       slog.NewLogLogger(log.Handler(), slog.LevelWarn),
		ErrorHandler: func(w http.ResponseWriter, _ *http.Request, err error) {
			log.Warn("reaching Proxmox VE", "error", err.Error())
			http.Error(w, clientSafe("Proxmox VE did not answer the relay: "+err.Error()), http.StatusInternalServerError)
		},
	}
}

// go-proxmox, Cluster API's Proxmox provider's client, takes every status from 400 up but these for success.
func failAsInternalError(resp *http.Response) error {
	switch resp.StatusCode {
	case http.StatusBadRequest, http.StatusUnauthorized, http.StatusForbidden, http.StatusInternalServerError, http.StatusNotImplemented:
		return nil
	}
	if resp.StatusCode < http.StatusBadRequest {
		return nil
	}
	answer, err := io.ReadAll(io.LimitReader(resp.Body, maxRelayBody))
	_ = resp.Body.Close()
	if err != nil {
		return fmt.Errorf("reading the answer %s: %w", resp.Status, err)
	}
	text := clientSafe("Proxmox VE answered " + resp.Status + ": " + string(answer))
	resp.StatusCode = http.StatusInternalServerError
	resp.Header = http.Header{"Content-Type": {"text/plain; charset=utf-8"}, "Content-Length": {strconv.Itoa(len(text))}}
	resp.Body, resp.ContentLength = io.NopCloser(strings.NewReader(text)), int64(len(text))
	return nil
}

// Cluster API's Proxmox provider takes an error with these words to mean the VM is gone.
func clientSafe(text string) string {
	return strings.ReplaceAll(text, "does not exist", "is missing")
}
