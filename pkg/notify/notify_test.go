package notify

import (
	"bufio"
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"mime"
	"mime/quotedprintable"
	"net"
	"net/http"
	"net/http/httptest"
	"net/smtp"
	"net/textproto"
	"strings"
	"sync"
	"testing"
	"time"
)

var notice = Notice{
	Key: "c/web/VM paused", Severity: Error, Title: "clusters/web: VM paused",
	Text: "web-cp-0 is paused. Résumé it in Proxmox VE.", Cluster: "clusters/web",
	Link: "https://kubehenge.example/clusters/clusters/web/health", At: time.Date(2026, 11, 1, 9, 0, 0, 0, time.UTC),
}

func TestAWebhookPostsTheNoticeAsJSON(t *testing.T) {
	t.Parallel()
	var got Notice
	var kind string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		kind = r.Header.Get("Content-Type")
		if err := json.NewDecoder(r.Body).Decode(&got); err != nil {
			t.Error(err)
		}
		w.WriteHeader(http.StatusNoContent)
	}))
	defer srv.Close()
	n := notice
	if err := (&Webhook{URL: srv.URL + "/hook/s3cret"}).Send(t.Context(), &n); err != nil {
		t.Fatal(err)
	}
	if kind != "application/json" || got != notice {
		t.Errorf("posted %v as %q, want %v", got, kind, notice)
	}
}

func TestAFailedPostSaysWhatTheServerAnsweredAndNotTheURL(t *testing.T) {
	t.Parallel()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		http.Error(w, "no such hook", http.StatusNotFound)
	}))
	defer srv.Close()
	n := notice
	err := (&Webhook{URL: srv.URL + "/hook/s3cret"}).Send(t.Context(), &n)
	if err == nil || !strings.Contains(err.Error(), "404") || !strings.Contains(err.Error(), "no such hook") {
		t.Errorf("Send gave %v, want the 404 and its text", err)
	}
	srv.Close()
	err = (&Webhook{URL: srv.URL + "/hook/s3cret"}).Send(t.Context(), &n)
	if err == nil || strings.Contains(err.Error(), "s3cret") {
		t.Errorf("Send to a closed server gave %v, want an error without the URL", err)
	}
}

func TestNtfyGetsTheTitlePriorityTagsLinkAndToken(t *testing.T) {
	t.Parallel()
	var h http.Header
	var body string
	srv := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		h = r.Header.Clone()
		b, _ := io.ReadAll(r.Body)
		body = string(b)
	}))
	defer srv.Close()
	n := notice
	n.Title = "clusters/wéb: VM paused"
	if err := (&Ntfy{URL: srv.URL + "/kubehenge", Token: "tk_1"}).Send(t.Context(), &n); err != nil {
		t.Fatal(err)
	}
	title, err := new(mime.WordDecoder).DecodeHeader(h.Get("Title"))
	if err != nil || title != n.Title {
		t.Errorf("Title %q decodes to %q (%v), want %q", h.Get("Title"), title, err, n.Title)
	}
	for k, want := range map[string]string{"Priority": "high", "Tags": "rotating_light", "Click": n.Link, "Authorization": "Bearer tk_1"} {
		if h.Get(k) != want {
			t.Errorf("%s = %q, want %q", k, h.Get(k), want)
		}
	}
	if body != n.Text {
		t.Errorf("body %q, want %q", body, n.Text)
	}
}

func TestNtfyWithoutATokenSendsNoCredentialHeader(t *testing.T) {
	t.Parallel()
	var h http.Header
	srv := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) { h = r.Header.Clone() }))
	defer srv.Close()
	n := notice
	n.Severity, n.Link = Resolved, ""
	if err := (&Ntfy{URL: srv.URL}).Send(t.Context(), &n); err != nil {
		t.Fatal(err)
	}
	if h.Get("Authorization") != "" || h.Get("Click") != "" || h.Get("Priority") != "low" {
		t.Errorf("headers %v", h)
	}
}

// smtpServer is enough of an SMTP server for one mail: STARTTLS and AUTH PLAIN when given a
// certificate, and what it was told.
type smtpServer struct {
	addr string
	tls  *tls.Config

	mu    sync.Mutex
	auth  string
	from  string
	to    []string
	data  string
	tlsOn bool

	quitFails  bool
	rejectRcpt string
}

func newSMTPServer(t *testing.T, cfg *tls.Config) *smtpServer {
	t.Helper()
	l, err := (&net.ListenConfig{}).Listen(t.Context(), "tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = l.Close() })
	s := &smtpServer{addr: l.Addr().String(), tls: cfg}
	go func() {
		for {
			c, aerr := l.Accept()
			if aerr != nil {
				return
			}
			go s.serve(t.Context(), c)
		}
	}()
	return s
}

func (s *smtpServer) serve(ctx context.Context, c net.Conn) {
	defer func() { _ = c.Close() }()
	tp := textproto.NewConn(c)
	_ = tp.PrintfLine("220 test")
	for {
		line, err := tp.ReadLine()
		if err != nil {
			return
		}
		verb, arg, _ := strings.Cut(line, " ")
		s.mu.Lock()
		switch strings.ToUpper(verb) {
		case "EHLO":
			ext := "250-test\r\n250 8BITMIME"
			if s.tls != nil && !s.tlsOn {
				ext = "250-test\r\n250-STARTTLS\r\n250 AUTH PLAIN"
			} else if s.tlsOn {
				ext = "250-test\r\n250 AUTH PLAIN"
			}
			_ = tp.PrintfLine("%s", ext)
		case "STARTTLS":
			_ = tp.PrintfLine("220 go")
			tc := tls.Server(c, s.tls)
			if tc.HandshakeContext(ctx) != nil {
				s.mu.Unlock()
				return
			}
			s.tlsOn = true
			c = tc
			tp = textproto.NewConn(tc)
		case "AUTH":
			s.auth = arg
			_ = tp.PrintfLine("235 ok")
		case "MAIL":
			s.from = arg
			_ = tp.PrintfLine("250 ok")
		case "RCPT":
			if s.rejectRcpt != "" && strings.Contains(arg, s.rejectRcpt) {
				_ = tp.PrintfLine("550 no such mailbox")
				break
			}
			s.to = append(s.to, arg)
			_ = tp.PrintfLine("250 ok")
		case "DATA":
			_ = tp.PrintfLine("354 go")
			s.mu.Unlock()
			b, _ := io.ReadAll(tp.DotReader())
			s.mu.Lock()
			s.data = string(b)
			_ = tp.PrintfLine("250 ok")
		case "QUIT":
			if s.quitFails {
				_ = tp.PrintfLine("421 go away")
			} else {
				_ = tp.PrintfLine("221 bye")
			}
			s.mu.Unlock()
			return
		default:
			_ = tp.PrintfLine("502 no")
		}
		s.mu.Unlock()
	}
}

func TestAnEmailReachesEveryRecipientWithItsSubjectAndText(t *testing.T) {
	t.Parallel()
	s := newSMTPServer(t, nil)
	e := &Email{Server: s.addr, From: "Kubehenge <kubehenge@example.com>", To: []string{"Ops <ops@example.com>", "me@example.com"}}
	n := notice
	if err := e.Send(t.Context(), &n); err != nil {
		t.Fatal(err)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if !strings.HasPrefix(s.from, "FROM:<kubehenge@example.com>") || strings.Join(s.to, " ") != "TO:<ops@example.com> TO:<me@example.com>" {
		t.Errorf("from %q to %q", s.from, s.to)
	}
	msg, err := textproto.NewReader(bufio.NewReader(strings.NewReader(s.data))).ReadMIMEHeader()
	if err != nil {
		t.Fatal(err)
	}
	if subject, _ := new(mime.WordDecoder).DecodeHeader(msg.Get("Subject")); subject != n.Title {
		t.Errorf("Subject %q, want %q", subject, n.Title)
	}
	// The dot reader hands lines over ending in LF.
	_, text, _ := strings.Cut(s.data, "\n\n")
	decoded, err := io.ReadAll(quotedprintable.NewReader(strings.NewReader(text)))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(decoded), n.Text) || !strings.Contains(string(decoded), n.Link) {
		t.Errorf("text %q, want the notice's text and link", decoded)
	}
}

func TestAnEmailSignsInOnlyAfterSTARTTLS(t *testing.T) {
	t.Parallel()
	srv := httptest.NewTLSServer(http.NotFoundHandler())
	defer srv.Close()
	s := newSMTPServer(t, &tls.Config{Certificates: srv.TLS.Certificates, MinVersion: tls.VersionTLS12})
	e, err := Parse(PurposeEmail, map[string][]byte{
		"server": []byte(s.addr), "from": []byte("kubehenge@example.com"), "to": []byte("ops@example.com"),
		"username": []byte("kh"), "password": []byte("pw"),
	}, srv.Client())
	if err != nil {
		t.Fatal(err)
	}
	n := notice
	if err = e.Send(t.Context(), &n); err != nil {
		t.Fatal(err)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	want := "PLAIN " + base64.StdEncoding.EncodeToString([]byte("\x00kh\x00pw"))
	if !s.tlsOn || s.auth != want {
		t.Errorf("TLS %v, AUTH %q; want TLS and %q", s.tlsOn, s.auth, want)
	}
}

func TestAnEmailWithoutSTARTTLSNeedsTheTickOffLoopback(t *testing.T) {
	t.Parallel()
	const host = "mail.example.com"
	srv := httptest.NewTLSServer(http.NotFoundHandler())
	t.Cleanup(srv.Close)
	for name, c := range map[string]struct {
		tick, starttls bool
		user, refused  string
	}{
		"no tick":                {user: "kh", refused: "Allow unencrypted"},
		"tick":                   {tick: true},
		"tick with a password":   {tick: true, user: "kh"},
		"tick, STARTTLS offered": {tick: true, starttls: true, user: "kh"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			var cfg *tls.Config
			if c.starttls {
				cfg = &tls.Config{Certificates: srv.TLS.Certificates, MinVersion: tls.VersionTLS12}
			}
			s := newSMTPServer(t, cfg)
			values := map[string][]byte{"server": []byte(host + ":25"), "from": []byte("kh@example.com"), "to": []byte("ops@example.com")}
			if c.tick {
				values["unencrypted"] = []byte("true")
			}
			if c.user != "" {
				values["username"], values["password"] = []byte(c.user), []byte("pw")
			}
			target, err := Parse(PurposeEmail, values, nil)
			if err != nil {
				t.Fatal(err)
			}
			e, ok := target.(*Email)
			if !ok {
				t.Fatalf("%T is no email", target)
			}
			e.TLS = &tls.Config{RootCAs: trusted(srv), ServerName: "example.com", MinVersion: tls.VersionTLS12}
			conn, err := (&net.Dialer{}).DialContext(t.Context(), "tcp", s.addr)
			if err != nil {
				t.Fatal(err)
			}
			client, err := smtp.NewClient(conn, host)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = client.Close() })
			err = e.open(client, conn, host)
			if c.refused != "" {
				if err == nil || !strings.Contains(err.Error(), c.refused) {
					t.Fatalf("open gave %v, want %q", err, c.refused)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if err = e.deliver(client, []byte("hello")); err != nil {
				t.Fatal(err)
			}
			s.mu.Lock()
			defer s.mu.Unlock()
			if s.tlsOn != c.starttls || (s.auth != "") != (c.user != "") || s.data == "" {
				t.Errorf("TLS %v, AUTH %q, data %q", s.tlsOn, s.auth, s.data)
			}
		})
	}
}

func trusted(srv *httptest.Server) *x509.CertPool {
	pool := x509.NewCertPool()
	pool.AddCert(srv.Certificate())
	return pool
}

func TestAnEmailServerThatIsNotTrustedIsRefused(t *testing.T) {
	t.Parallel()
	srv := httptest.NewTLSServer(http.NotFoundHandler())
	defer srv.Close()
	s := newSMTPServer(t, &tls.Config{Certificates: srv.TLS.Certificates, MinVersion: tls.VersionTLS12})
	e := &Email{Server: s.addr, From: "kubehenge@example.com", To: []string{"ops@example.com"}, Username: "kh", Password: "pw"}
	n := notice
	if err := e.Send(t.Context(), &n); err == nil || !strings.Contains(err.Error(), "STARTTLS") {
		t.Errorf("Send gave %v, want STARTTLS refused", err)
	}
}

func TestParseChecksEveryTargetsValues(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		purpose string
		values  map[string]string
		want    string
	}{
		{PurposeWebhook, map[string]string{"url": "https://hooks.example.com/x"}, ""},
		{PurposeWebhook, map[string]string{"url": "ftp://hooks.example.com/x"}, "https://"},
		{PurposeNtfy, map[string]string{"url": "https://ntfy.sh/kh"}, ""},
		{PurposeNtfy, map[string]string{"url": "ntfy.sh/kh"}, "https://"},
		{PurposeEmail, map[string]string{"server": "smtp.example.com:587", "from": "kh@example.com", "to": "a@example.com, b@example.com"}, ""},
		{PurposeEmail, map[string]string{"server": "smtp.example.com", "from": "kh@example.com", "to": "a@example.com"}, "host:port"},
		{PurposeEmail, map[string]string{"server": "smtp.example.com:587", "from": "kh@example.com", "to": " , "}, "recipient"},
		{PurposeEmail, map[string]string{"server": "smtp.example.com:587", "from": "kh@example.com", "to": "a@example.com", "username": "kh"}, "both"},
		{PurposeEmail, map[string]string{"server": "smtp.example.com:25", "from": "kh@example.com", "to": "a@example.com", "unencrypted": "yes"}, "true or false"},
	} {
		values := map[string][]byte{}
		for k, v := range c.values {
			values[k] = []byte(v)
		}
		_, err := Parse(c.purpose, values, nil)
		if (c.want == "") != (err == nil) || (err != nil && !strings.Contains(err.Error(), c.want)) {
			t.Errorf("%s %v gave %v, want %q", c.purpose, c.values, err, c.want)
		}
	}
}

func TestAWebhookThatRedirectsIsAFailure(t *testing.T) {
	t.Parallel()
	var hits int
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/hook" {
			http.Redirect(w, r, "/moved", http.StatusMovedPermanently)
			return
		}
		hits++
	}))
	defer srv.Close()
	n := notice
	err := (&Webhook{URL: srv.URL + "/hook"}).Send(t.Context(), &n)
	if err == nil || !strings.Contains(err.Error(), "301") || hits != 0 {
		t.Errorf("Send gave %v after %d follow-ups, want the 301 as a failure", err, hits)
	}
}

func TestAnEmailIsDeliveredWhenOnlyQuitFailsAndWhenOneRecipientIsRejected(t *testing.T) {
	t.Parallel()
	s := newSMTPServer(t, nil)
	s.quitFails = true
	s.rejectRcpt = "bad@example.com"
	e := &Email{Server: s.addr, From: "kubehenge@example.com", To: []string{"bad@example.com", "ops@example.com"}}
	n := notice
	var rejected *RejectedError
	if err := e.Send(t.Context(), &n); !errors.As(err, &rejected) || !strings.Contains(err.Error(), "bad@example.com") {
		t.Fatalf("Send gave %v, want the rejected recipient as an error", err)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.data == "" {
		t.Error("no message arrived")
	}
}

func TestAnEmailFailsWhenNoRecipientIsAccepted(t *testing.T) {
	t.Parallel()
	s := newSMTPServer(t, nil)
	s.rejectRcpt = "bad@example.com"
	e := &Email{Server: s.addr, From: "kubehenge@example.com", To: []string{"bad@example.com"}}
	n := notice
	if err := e.Send(t.Context(), &n); err == nil || !strings.Contains(err.Error(), "bad@example.com") {
		t.Errorf("Send gave %v, want the rejected recipient", err)
	}
}

func TestAnEmailServerWithoutSTARTTLSIsRefusedOffLoopback(t *testing.T) {
	t.Parallel()
	for host, want := range map[string]bool{"127.0.0.1": false, "localhost": false, "[::1]": false, "mail.example.com": true, "192.0.2.1": true} {
		if got := !isLoopback(strings.Trim(host, "[]")); got != want {
			t.Errorf("%s: refused %v, want %v", host, got, want)
		}
	}
}
