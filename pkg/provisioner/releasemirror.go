package provisioner

import (
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"time"

	clusterv1 "sigs.k8s.io/cluster-api/api/core/v1beta2"
)

type ReleaseMirror struct {
	URL      string
	CABundle string
}

const releaseMirrorCAPath = "/etc/kubehenge/release-mirror-ca.pem"

const releaseMirrorVariable = "releaseMirror"

func ClusterReleaseMirror(c *clusterv1.Cluster) (ReleaseMirror, bool, error) {
	v, set, err := optionalVariable[struct {
		URL      string `json:"url"`
		CABundle string `json:"caBundle"`
	}](c, releaseMirrorVariable)
	return ReleaseMirror{URL: v.URL, CABundle: v.CABundle}, set, err
}

func (m ReleaseMirror) WithSiteCA(siteCA string) ReleaseMirror {
	if m.CABundle == "" && strings.HasPrefix(m.URL, schemeHTTPS+"://") {
		m.CABundle = siteCA
	}
	return m
}

var releaseMirrorAddress = regexp.MustCompile(`^[A-Za-z0-9._~:/\[\]-]+$`)

func (m ReleaseMirror) Enabled() bool { return m.URL != "" }

func (m ReleaseMirror) Check(now time.Time) error {
	if err := m.CheckAddress(); err != nil {
		return err
	}
	return m.CheckAuthority(now)
}

func (m ReleaseMirror) CheckAddress() error {
	if m.URL == "" {
		if m.CABundle != "" {
			return errors.New("the release mirror's authority needs a release mirror")
		}
		return nil
	}
	u, err := url.Parse(m.URL)
	switch {
	case err != nil || (u.Scheme != schemeHTTP && u.Scheme != schemeHTTPS) || u.Host == "":
		return errors.New("the release mirror is no http:// or https:// address with a host")
	case u.User != nil:
		return errors.New("the release mirror holds credentials. Give the address alone")
	case !releaseMirrorAddress.MatchString(m.URL):
		return errors.New("the release mirror has a query, a fragment or characters other than letters, digits and - . _ ~ : / [ ]")
	case strings.HasSuffix(m.URL, "/"):
		return errors.New("the release mirror ends in /. Give it without")
	case !proxyHost.MatchString(u.Host):
		return errors.New("the release mirror's host is no name or address with an optional port")
	}
	if m.CABundle == "" {
		return nil
	}
	if u.Scheme != schemeHTTPS {
		return errors.New("the release mirror's authority is for an https:// mirror")
	}
	return nil
}

func (m ReleaseMirror) CheckAuthority(now time.Time) error {
	if m.CABundle == "" {
		return nil
	}
	if err := checkCertificates(m.CABundle, now); err != nil {
		return fmt.Errorf("the release mirror's authority %w", err)
	}
	return nil
}

func (m ReleaseMirror) Trust(t *http.Transport) error {
	if m.CABundle == "" {
		return nil
	}
	if t.TLSClientConfig == nil {
		t.TLSClientConfig = &tls.Config{MinVersion: tls.VersionTLS12}
	}
	pool := t.TLSClientConfig.RootCAs
	if pool == nil {
		system, err := x509.SystemCertPool()
		if err != nil {
			return fmt.Errorf("the system's authorities: %w", err)
		}
		pool = system
	} else {
		pool = pool.Clone()
	}
	if !pool.AppendCertsFromPEM([]byte(m.CABundle)) {
		return errors.New("the release mirror's authority holds no PEM certificate")
	}
	t.TLSClientConfig.RootCAs = pool
	return nil
}

func (m ReleaseMirror) releaseURL(github, repository, version, name string) string {
	if m.Enabled() {
		github = m.URL
	}
	return github + "/" + repository + "/releases/download/" + version + "/" + name
}

func (m ReleaseMirror) scriptURL(raw, repository, version string) string {
	if m.Enabled() {
		return m.URL + "/" + repository + "/raw/" + version + "/install.sh"
	}
	return raw + "/" + repository + "/" + version + "/install.sh"
}
