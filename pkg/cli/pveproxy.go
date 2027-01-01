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
	"time"

	"github.com/spf13/cobra"

	"github.com/kubehenge/kubehenge/pkg/pve"
)

func newPVEProxyCommand(conn *pve.Config) *cobra.Command {
	var listen string
	var errorsAs500 bool
	var useFallbacks func() error
	var locations string
	var timeouts relayTimeouts
	cmd := &cobra.Command{
		Use:   "pve-proxy",
		Short: "Pass calls on to the Proxmox VE API, moving to another node's address when one is down",
		Long: `Pass every call on to the Proxmox VE API over verified HTTPS, with the credentials the call carries.
It runs beside a component that takes one Proxmox VE address, such as Cluster API's Proxmox provider
or the cloud controller manager, and gives that component failover between the nodes' addresses.
It holds no token and listens on loopback over plain HTTP.`,
		Args: noArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			if locations != "" {
				return runLocationProxy(cmd.Context(), locations, listen, timeouts)
			}
			if err := useFallbacks(); err != nil {
				return err
			}
			relay := pveRelay
			if errorsAs500 {
				relay = clusterAPIRelay
			}
			return runPVEProxy(cmd.Context(), conn, listen, relay)
		},
	}
	useFallbacks = proxmoxFlags(cmd.Flags(), conn)
	cmd.Flags().StringVar(&listen, "listen", "127.0.0.1:8006", "address the component reaches the relay on. It must be a loopback address, since calls carry tokens over plain HTTP")
	cmd.Flags().BoolVar(&errorsAs500, "errors-as-500", false, "answer every failure that Cluster API's Proxmox provider would take for success with 500 in plain text")
	cmd.Flags().StringVar(&locations, "locations", "", "directory with <name>.url, .ca, .token and .secret per Proxmox VE, served on /location/<name> and signed with that token")
	cmd.Flags().DurationVar(&timeouts.read, "read-timeout", 10*time.Second, "how long a read through a location may take")
	cmd.Flags().DurationVar(&timeouts.write, "write-timeout", 30*time.Second, "how long a write through a location may take")
	cmd.Flags().DurationVar(&timeouts.probe, "probe-every", 5*time.Second, "how often an unreachable location is asked again")
	return cmd
}

func runLocationProxy(ctx context.Context, dir, listen string, timeouts relayTimeouts) error {
	if !loopbackAddress(listen) {
		return fmt.Errorf("--listen %q must be a loopback address and port, since calls reach every location without a token", listen)
	}
	log := slog.New(slog.NewJSONHandler(os.Stderr, nil))
	log.Info("serving", "address", listen, "locations", dir)
	return serveProxy(ctx, listen, &locationRelay{dir: dir, timeouts: timeouts, log: log, known: map[string]*location{}})
}

func loopbackAddress(listen string) bool {
	host, _, err := net.SplitHostPort(listen)
	if err != nil {
		return false
	}
	ip, err := netip.ParseAddr(host)
	return err == nil && ip.IsLoopback()
}

func runPVEProxy(ctx context.Context, conn *pve.Config, listen string, relay func(*url.URL, http.RoundTripper, *slog.Logger) http.Handler) error {
	if !loopbackAddress(listen) {
		return fmt.Errorf("--listen %q must be a loopback address and port, since calls carry tokens over plain HTTP", listen)
	}
	upstream, transport, err := conn.Upstream()
	if err != nil {
		return fmt.Errorf("reaching Proxmox VE: %w", err)
	}
	log := slog.New(slog.NewJSONHandler(os.Stderr, nil))
	log.Info("serving", "address", listen, "proxmox", upstream.String())
	return serveProxy(ctx, listen, relay(upstream, transport, log))
}

const maxRelayBody = 1 << 20

func pveRelay(upstream *url.URL, transport http.RoundTripper, log *slog.Logger) http.Handler {
	return relayHandler(relayProxy(upstream, transport, log), http.Error)
}

func clusterAPIRelay(upstream *url.URL, transport http.RoundTripper, log *slog.Logger) http.Handler {
	proxy := relayProxy(upstream, transport, log)
	answerErrorsAs500(proxy, log)
	return relayHandler(proxy, func(w http.ResponseWriter, text string, _ int) {
		http.Error(w, text, http.StatusInternalServerError)
	})
}

func relayHandler(proxy http.Handler, refuse func(w http.ResponseWriter, text string, status int)) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Body != nil && r.Body != http.NoBody {
			body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, maxRelayBody))
			if tooLarge := (*http.MaxBytesError)(nil); errors.As(err, &tooLarge) {
				refuse(w, "the request is larger than the relay holds", http.StatusRequestEntityTooLarge)
				return
			} else if err != nil {
				refuse(w, "the relay could not read the request", http.StatusBadRequest)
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
		Rewrite:   func(r *httputil.ProxyRequest) { r.SetURL(upstream) },
		Transport: transport,
		ErrorLog:  slog.NewLogLogger(log.Handler(), slog.LevelWarn),
		ErrorHandler: func(w http.ResponseWriter, _ *http.Request, err error) {
			log.Warn("reaching Proxmox VE", "error", err.Error())
			http.Error(w, "Proxmox VE did not answer the relay", http.StatusBadGateway)
		},
	}
}

func answerErrorsAs500(proxy *httputil.ReverseProxy, log *slog.Logger) {
	rewrite := proxy.Rewrite
	proxy.Rewrite = func(r *httputil.ProxyRequest) {
		rewrite(r)
		// The transport then unpacks a compressed answer, so a failure's text can be repeated.
		r.Out.Header.Del("Accept-Encoding")
	}
	proxy.ModifyResponse = func(resp *http.Response) error { return failAsInternalError(resp, log) }
	proxy.ErrorHandler = func(w http.ResponseWriter, _ *http.Request, err error) {
		log.Warn("reaching Proxmox VE", "error", err.Error())
		http.Error(w, clientSafe("Proxmox VE did not answer the relay: "+err.Error()), http.StatusInternalServerError)
	}
}

// go-proxmox, Cluster API's Proxmox provider's client, takes every status from 400 up but these for success.
func failAsInternalError(resp *http.Response, log *slog.Logger) error {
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
	log.Warn("Proxmox VE answered with an error", "status", resp.Status, "method", resp.Request.Method, "path", resp.Request.URL.Path)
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
