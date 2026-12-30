package ui

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"mime/multipart"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"

	corev1 "k8s.io/api/core/v1"
	clusterv1 "sigs.k8s.io/cluster-api/api/core/v1beta2"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/kubehenge/kubehenge/pkg/acme"
	"github.com/kubehenge/kubehenge/pkg/appliance"
	"github.com/kubehenge/kubehenge/pkg/assist"
)

// The secrets a person enters on the card, by the body field each fills.
const (
	cardNewPassphrase    = "newPassphrase"
	cardExportPassphrase = "exportPassphrase"
	cardPrivateKey       = "privateKey"
	cardKeyPassphrase    = "keyPassphrase"
	cardDNSCredential    = "dnsCredentials."
	cardBindingKey       = "externalAccountBinding.hmacKey"
)

const kindPart = "Appliance part"

const routeRestoreSnapshot = "POST /api/appliance/etcd-backups/snapshots/{name}/restore"

// uploadedCertificate is a certificate chain as an assistant hands it in, the key left to a person.
type uploadedCertificate struct {
	Certificate string `json:"certificate"`
	Encrypted   bool   `json:"encrypted,omitempty"`
}

// pemMarks finds a PEM block's marks and what is between them.
var pemMarks = regexp.MustCompile(`(-----BEGIN [A-Z ]+-----)\s*([^-]*?)\s*(-----END [A-Z ]+-----)`)

// certificateUploadOf is a chain and its key as the certificate page uploads them. A key typed into a
// field of one line lost its line breaks, which PEM needs around its marks.
func certificateUploadOf(body []byte) ([]byte, string, error) {
	var req struct {
		Certificate   string `json:"certificate"`
		PrivateKey    string `json:"privateKey"`
		KeyPassphrase string `json:"keyPassphrase"`
	}
	if err := json.Unmarshal(body, &req); err != nil {
		return nil, "", fmt.Errorf("reading the upload: %w", err)
	}
	var out bytes.Buffer
	form := multipart.NewWriter(&out)
	for _, file := range []struct{ name, data string }{{"certificate.pem", req.Certificate}, {"key.pem", req.PrivateKey}} {
		part, err := form.CreateFormFile("file", file.name)
		if err == nil {
			_, err = part.Write([]byte(pemMarks.ReplaceAllString(file.data, "$1\n$2\n$3\n")))
		}
		if err != nil {
			return nil, "", fmt.Errorf("writing the upload: %w", err)
		}
	}
	if err := errors.Join(form.WriteField("passphrase", req.KeyPassphrase), form.Close()); err != nil {
		return nil, "", fmt.Errorf("writing the upload: %w", err)
	}
	return out.Bytes(), form.FormDataContentType(), nil
}

// previewOffered previews the certificate, the credentials, the management cluster and accepted
// upgrade findings, and names their secrets.
func (s *Server) previewOffered(ctx context.Context, u user, rep *assist.Replay) (*preview, []string, *previewRefusal) {
	switch {
	case credentialRoute(rep.Route):
		return s.previewCredential(ctx, u, rep)
	case strings.Contains(rep.Route, " /api/appliance/certificate"):
		return s.previewCertificate(ctx, u, rep)
	}
	switch rep.Route {
	case "POST /api/clusters/{namespace}/{name}/upgrade-checks/accept":
		p, no := s.previewAccept(ctx, u, rep)
		return p, nil, no
	case "PUT /api/appliance/upgrades/management", "POST /api/appliance/upgrades/management/token":
		return s.previewKeepUnattended(ctx, u, rep)
	case "PUT /api/appliance/etcd-backups":
		return s.previewManagementBackups(ctx, u, rep)
	}
	return s.previewManagement(ctx, u, rep)
}

// credentialRoute tells whether the route stores or removes a credential or a backup target's key.
func credentialRoute(route string) bool {
	return strings.Contains(route, "/credentials/{purpose}") || strings.Contains(route, "/backup-targets/{target}/key")
}

// purposeOf is the purpose of the route's credential: a backup target's key is a backup one.
func purposeOf(rep *assist.Replay) string {
	return cmp.Or(rep.Values["purpose"], backupPurpose)
}

// previewPart previews a change of one part of the appliance. check answers as the handler does and
// gives the part as it is.
func previewPart(ctx context.Context, part string, check func(http.ResponseWriter, *http.Request) (any, bool)) (*preview, *previewRefusal) {
	var was any
	no := ask(ctx, nil, func(w http.ResponseWriter, r *http.Request) bool {
		var ok bool
		was, ok = check(w, r)
		return ok
	})
	if no != nil {
		return nil, no
	}
	p := &preview{}
	p.readValue(kindPart, part, was)
	p.touch(kindPart, part)
	return p, nil
}

func unprocessable(message string) *previewRefusal {
	return &previewRefusal{Status: http.StatusUnprocessableEntity, Message: message}
}

func (s *Server) previewCertificate(ctx context.Context, u user, rep *assist.Replay) (*preview, []string, *previewRefusal) {
	var view certificateView
	p, no := previewPart(ctx, "interface certificate", func(w http.ResponseWriter, r *http.Request) (any, bool) {
		var c *InterfaceCertificate
		if strings.Contains(rep.Route, "/acme") {
			c = s.acmeTarget(w, r, u)
		} else {
			c = s.certificateToChange(w, r, u)
		}
		if c == nil {
			return nil, false
		}
		view = s.certificateViewOf(r.Context(), c)
		was := []string{view.Source, view.Fingerprint, view.PublicURL}
		if a := view.ACME; a != nil {
			was = append(was, a.Directory, a.Proof, a.DNSProvider)
		}
		return was, true
	})
	if no != nil {
		return nil, nil, no
	}
	secrets, no := certificateChange(p, rep, &view)
	if no != nil {
		return nil, nil, no
	}
	p, no = p.done()
	return p, secrets, no
}

// certificateChange describes the change on the preview and names what a person enters for it.
func certificateChange(p *preview, rep *assist.Replay, view *certificateView) ([]string, *previewRefusal) {
	switch rep.Route {
	case "DELETE /api/appliance/certificate":
		p.change("certificate", view.Source, "installer")
		replaceCertificate(p, view)
		if view.ApplianceCA != nil {
			p.lose(kindPart, "the appliance CA and its key")
		}
	case "POST /api/appliance/certificate/self-signed":
		p.change("certificate", view.Source, certificateSelfSigned)
		replaceCertificate(p, view)
	case "POST /api/appliance/certificate/appliance-ca":
		p.change("certificate", view.Source, certificateApplianceCA)
		replaceCertificate(p, view)
	case "POST /api/appliance/certificate/acme/order":
		p.change("certificate", view.Source, "new order")
		loseUploaded(p, view)
	case "PUT /api/appliance/certificate/address":
		return nil, addressChange(p, rep.Body, view.PublicURL)
	case "PUT /api/appliance/certificate":
		return uploadChange(p, rep.Body, view)
	case "PUT /api/appliance/certificate/acme":
		return acmeChange(p, rep.Body, view)
	}
	return nil, nil
}

func addressChange(p *preview, body []byte, was string) *previewRefusal {
	var req addressRequest
	if no := readSettings(body, &req); no != nil {
		return no
	}
	host, ok := addressHost(req.Name)
	if !ok {
		return unprocessable("name is not a DNS name or an IP address")
	}
	p.change("address", was, host)
	return nil
}

func loseUploaded(p *preview, view *certificateView) {
	if view.Source == certificateUploaded {
		p.lose(kindPart, "the uploaded certificate and its key")
	}
}

// replaceCertificate reports what goes with a certificate that ends ACME.
func replaceCertificate(p *preview, view *certificateView) {
	loseUploaded(p, view)
	if a := view.ACME; a != nil && (len(a.DNSCredentialsSet) > 0 || a.ExternalAccountBinding != nil && a.ExternalAccountBinding.HMACKeySet) {
		p.lose(kindPart, "the ACME setting and its DNS credentials")
	}
}

// loseSaved reports the saved ACME secrets that a new setting drops.
func loseSaved(p *preview, req *acme.Request, saved *acme.View) {
	if saved == nil {
		return
	}
	dropped := func(name string) bool {
		_, kept := req.DNSCredentials[name]
		return !kept && req.DNSCredentials != nil
	}
	if len(saved.DNSCredentialsSet) > 0 && (req.DNSProvider != saved.DNSProvider || slices.ContainsFunc(saved.DNSCredentialsSet, dropped)) {
		p.lose(kindPart, "saved DNS credentials")
	}
	if b := saved.ExternalAccountBinding; b != nil && b.HMACKeySet && (req.ExternalAccountBinding == nil || req.ExternalAccountBinding.KeyID != b.KeyID) {
		p.lose(kindPart, "saved HMAC key")
	}
}

func uploadChange(p *preview, body []byte, view *certificateView) ([]string, *previewRefusal) {
	var req uploadedCertificate
	if no := readSettings(body, &req); no != nil {
		return nil, no
	}
	switch {
	case strings.Contains(req.Certificate, "PRIVATE KEY"):
		return nil, unprocessable(errNeedsSecret.Error())
	case !strings.Contains(req.Certificate, "BEGIN CERTIFICATE"):
		return nil, unprocessable("certificate holds no PEM certificate")
	}
	p.change("certificate", view.Source, certificateUploaded)
	replaceCertificate(p, view)
	if req.Encrypted {
		return []string{cardPrivateKey, cardKeyPassphrase}, nil
	}
	return []string{cardPrivateKey}, nil
}

func acmeChange(p *preview, body []byte, view *certificateView) ([]string, *previewRefusal) {
	var req acme.Request
	if no := readSettings(body, &req); no != nil {
		return nil, no
	}
	secrets, no := acmeSecrets(&req, view.ACME)
	if no != nil {
		return nil, no
	}
	p.change("certificate", view.Source, "ACME")
	loseUploaded(p, view)
	loseSaved(p, &req, view.ACME)
	p.change("directory", "", req.Directory)
	p.change("proof", "", req.Proof)
	if req.DNSProvider != "" {
		p.change("DNS provider", "", req.DNSProvider)
	}
	return secrets, nil
}

// acmeSecrets names what a person enters for an ACME setting: what is not saved already.
func acmeSecrets(req *acme.Request, saved *acme.View) ([]string, *previewRefusal) {
	var secrets []string
	for _, name := range slices.Sorted(maps.Keys(req.DNSCredentials)) {
		switch {
		case req.DNSCredentials[name] != "":
			return nil, unprocessable(errNeedsSecret.Error())
		case saved == nil || saved.DNSProvider != req.DNSProvider || !slices.Contains(saved.DNSCredentialsSet, name):
			secrets = append(secrets, cardDNSCredential+name)
		}
	}
	b := req.ExternalAccountBinding
	if b == nil || b.KeyID == "" {
		return secrets, nil
	}
	if b.HMACKey != "" {
		return nil, unprocessable(errNeedsSecret.Error())
	}
	if saved == nil || saved.ExternalAccountBinding == nil || saved.ExternalAccountBinding.KeyID != b.KeyID || !saved.ExternalAccountBinding.HMACKeySet {
		secrets = append(secrets, cardBindingKey)
	}
	return secrets, nil
}

// askedCredential is the credential a request names, and its Secret where one is stored.
func (s *Server) askedCredential(ctx context.Context, u user, rep *assist.Replay) (*credentialTarget, *corev1.Secret, *previewRefusal) {
	var t *credentialTarget
	var held *corev1.Secret
	no := ask(ctx, rep.Values, func(w http.ResponseWriter, r *http.Request) bool {
		switch {
		case rep.Values["target"] != "":
			t = s.targetKeyTarget(w, r, u)
		case rep.Values["name"] == "":
			t = s.applianceCredentialTarget(w, r, u)
		default:
			t = s.changedClusterCredential(w, r, u)
		}
		if t == nil {
			return false
		}
		if u.kube == nil {
			writeError(w, http.StatusServiceUnavailable, "the management cluster is not set up yet")
			return false
		}
		secret, has, err := stored(r.Context(), u.kube, t)
		if err != nil {
			s.credentialError(w, r, err)
			return false
		}
		if has {
			held = secret
		}
		return true
	})
	return t, held, no
}

func (s *Server) previewCredential(ctx context.Context, u user, rep *assist.Replay) (*preview, []string, *previewRefusal) {
	name := purposeOf(rep)
	t, held, no := s.askedCredential(ctx, u, rep)
	if no != nil {
		return nil, nil, no
	}
	version, was := "", ""
	if held != nil {
		version, was = held.ResourceVersion, "stored"
	}
	p := &preview{}
	p.readValue("Credential", t.describe(), version)
	if t.cluster != nil {
		s.previewCluster(ctx, u, p, t.cluster)
	}
	p.touch("Credential", t.describe())
	if t.target != "" {
		users, err := s.clustersUsing(ctx, t.target)
		if err != nil {
			return nil, nil, s.failed(ctx, err)
		}
		for _, c := range users {
			s.previewCluster(ctx, u, p, c)
		}
	}
	var secrets []string
	if rep.Method == http.MethodDelete {
		p.change(name, was, "removed")
		p.lose("Credential", t.describe())
	} else {
		if secrets, no = credentialSecrets(t, name, rep.Body); no != nil {
			return nil, nil, no
		}
		p.change(name, was, "new")
	}
	p, no = p.done()
	return p, secrets, no
}

// credentialSecrets names the values a person enters for the keys a call sets.
func credentialSecrets(t *credentialTarget, name string, body []byte) ([]string, *previewRefusal) {
	var req struct {
		Keys []string `json:"keys"`
	}
	if no := readSettings(body, &req); no != nil {
		return nil, no
	}
	known := slices.Concat(t.purpose.Keys, t.purpose.Optional)
	keys := req.Keys
	if len(keys) == 0 {
		keys = t.purpose.Keys
	}
	if len(keys) == 0 {
		keys = t.purpose.Optional
	}
	if len(keys) == 0 {
		return nil, unprocessable("name the keys of " + name)
	}
	var secrets []string
	for _, key := range keys {
		if len(known) > 0 && !slices.Contains(known, key) {
			return nil, unprocessable(name + " takes " + strings.Join(known, ", "))
		}
		secrets = append(secrets, name+"."+key)
	}
	return secrets, nil
}

func (s *Server) previewAccept(ctx context.Context, u user, rep *assist.Replay) (*preview, *previewRefusal) {
	to, err := url.Parse(rep.Path)
	if err != nil {
		return nil, unprocessable(err.Error())
	}
	version := to.Query().Get("version")
	var lines []string
	key := client.ObjectKey{Namespace: rep.Values["namespace"], Name: rep.Values["name"]}
	p, _, no := s.previewOn(ctx, u, clusterPath(key), func(w http.ResponseWriter, r *http.Request) (*clusterv1.Cluster, bool) {
		c, ok := s.liveCluster(w, r, u, privChange)
		if !ok {
			return nil, false
		}
		found := s.checkUpgrade(r.Context(), u, c, version)
		if len(found.Unchecked) > 0 {
			writeError(w, http.StatusConflict, "the upgrade checks could not be made: "+strings.Join(found.Unchecked, ", "))
			return nil, false
		}
		lines = found.Lines()
		return c, true
	})
	if no != nil {
		return nil, no
	}
	p.change("accepted for "+version, "", strings.Join(lines, "; "))
	return p.done()
}

func (s *Server) previewKeepUnattended(ctx context.Context, u user, rep *assist.Replay) (*preview, []string, *previewRefusal) {
	token := rep.Method == http.MethodPost
	p, no := previewPart(ctx, "automatic management cluster upgrades", func(w http.ResponseWriter, r *http.Request) (any, bool) {
		a := s.Appliance
		if a == nil || s.Upgrades == nil {
			writeError(w, http.StatusNotFound, "Automatic upgrades run only on the appliance.")
			return nil, false
		}
		if !s.require(w, r, u, "/", setupPrivileges...) {
			return nil, false
		}
		kept := a.UnattendedOn()
		on := kept != nil && !a.UnattendedChoice().Off
		switch {
		case token && (a.SavedSettings() == nil || !on || kept.KeyLost):
			writeError(w, http.StatusConflict, "automatic upgrades are not on, or lost their key. Switch them on first")
			return nil, false
		case !token && !a.Ready():
			writeError(w, http.StatusConflict, "no management cluster to upgrade yet")
			return nil, false
		}
		return on, true
	})
	if no != nil {
		return nil, nil, no
	}
	var secrets []string
	if token {
		p.change("token", "", "new")
	} else {
		p.change("automatic upgrades", "", onOff(true))
		if s.Appliance.PassphraseRequired() {
			secrets = []string{cardPassphrase}
		}
	}
	p, no = p.done()
	return p, secrets, no
}

// backupsRequest is what an assistant may send of the management cluster's backups, never a secret.
type backupsRequest struct {
	Target         string   `json:"target"`
	EveryHours     int      `json:"everyHours"`
	Keep           int      `json:"keep"`
	SpecRecipients []string `json:"specRecipients"`
	UseTargetKey   *bool    `json:"useTargetKey"`
}

func (s *Server) previewManagementBackups(ctx context.Context, u user, rep *assist.Replay) (*preview, []string, *previewRefusal) {
	var req backupsRequest
	if no := readSettings(rep.Body, &req); no != nil {
		return nil, nil, no
	}
	var now managementBackupsView
	p, no := previewPart(ctx, "management cluster backups", func(w http.ResponseWriter, r *http.Request) (any, bool) {
		if !s.mayBackUpManagement(w, r, u) {
			return nil, false
		}
		if !s.Appliance.Ready() {
			return nil, !refuse(w, "there is no management cluster to back up yet")
		}
		settings := appliance.EtcdBackupSettings{Target: req.Target, EveryHours: req.EveryHours, Keep: req.Keep, SpecRecipients: req.SpecRecipients}
		if err := settings.Validate(s.Appliance.SavedSettings().BackupTargets); err != nil {
			return nil, !refuse(w, err.Error())
		}
		now = s.managementBackupsOf(r.Context())
		return []any{now.Settings, now.KeysStored, now.FollowsTarget, now.TargetKeys}, true
	})
	if no != nil {
		return nil, nil, no
	}
	was, old := now.Settings, switchedOff
	ownStored := now.KeysStored && !now.FollowsTarget
	using, secrets, no := s.backupsKey(&req, &now)
	if no != nil {
		return nil, nil, no
	}
	var recipients []string
	if was != nil {
		old, recipients = was.Target, was.SpecRecipients
		if req.Keep < was.Keep {
			p.lose(kindSetting, "management cluster snapshots beyond the newest "+strconv.Itoa(req.Keep))
		}
	}
	if req.UseTargetKey != nil && *req.UseTargetKey && ownStored {
		p.lose("Credential", "key of the management cluster backups")
	}
	p.change("management cluster backups", old, fmt.Sprintf("%s every %d hours, keeping %d, with %s", req.Target, req.EveryHours, req.Keep, using))
	if !slices.Equal(recipients, req.SpecRecipients) {
		p.change("extra recipients of stored specs", strings.Join(recipients, ", "), strings.Join(req.SpecRecipients, ", "))
	}
	p, no = p.done()
	return p, secrets, no
}

// backupsKey says which key the backups would use, and names what a person enters.
func (s *Server) backupsKey(req *backupsRequest, now *managementBackupsView) (string, []string, *previewRefusal) {
	const targets = "the target's key"
	hasTarget := slices.Contains(now.TargetKeys, req.Target) ||
		now.FollowsTarget && now.Settings != nil && now.Settings.Target == req.Target
	secrets := s.entered()
	switch {
	case req.UseTargetKey != nil && *req.UseTargetKey:
		if !hasTarget {
			return "", nil, unprocessable("backup target " + req.Target + " has no stored key")
		}
		return targets, secrets, nil
	case req.UseTargetKey == nil && now.KeysStored && !now.FollowsTarget:
		return "the key kept", secrets, nil
	case req.UseTargetKey == nil && hasTarget:
		return targets, secrets, nil
	}
	return "a key of their own", append(secrets, "accessKeyID", "secretAccessKey"), nil
}

// managementRequest is every field an assistant may send with a change of the management cluster.
type managementRequest struct {
	Required      bool     `json:"required"`
	Bundle        []byte   `json:"bundle"`
	Nodes         []string `json:"nodes"`
	RemoveBackups bool     `json:"removeBackups"`
	Confirm       any      `json:"confirm"`
}

func (s *Server) previewManagement(ctx context.Context, u user, rep *assist.Replay) (*preview, []string, *previewRefusal) {
	var req managementRequest
	if len(rep.Body) > 0 && json.Unmarshal(rep.Body, &req) != nil {
		return nil, nil, unprocessable("the settings do not read")
	}
	var busy []string
	p, no := previewPart(ctx, "management cluster", func(w http.ResponseWriter, r *http.Request) (any, bool) {
		if !s.mayBackUpManagement(w, r, u) {
			return nil, false
		}
		if rep.Route == routeRestoreSnapshot {
			busy = s.busyClusters(r.Context())
		}
		return s.managementState(w, r, u, rep.Route, req.Bundle)
	})
	if no != nil {
		return nil, nil, no
	}
	secrets, no := s.managementChange(p, rep, &req, busy)
	if no != nil {
		return nil, nil, no
	}
	p, no = p.done()
	return p, secrets, no
}

// managementState is what a change of the management cluster starts from, refused as its handler does.
func (s *Server) managementState(w http.ResponseWriter, r *http.Request, u user, route string, bundle []byte) (any, bool) {
	a := s.Appliance
	switch route {
	case "POST /api/setup/take-over", "PUT /api/setup/state-passphrase":
		return a.PassphraseRequired(), true
	case "POST /api/setup/cancel":
		job := a.Current()
		if job == nil {
			writeError(w, http.StatusConflict, appliance.ErrNothingRunning.Error())
			return nil, false
		}
		return []any{job.Kind, job.Started}, true
	case "POST /api/appliance/spec-key/rotation":
		backups := a.EtcdBackups().Settings
		if backups == nil {
			writeError(w, http.StatusConflict, appliance.ErrNoEtcdBackups.Error())
			return nil, false
		}
		return backups, true
	case "POST /api/appliance/import":
		if a.HasState() {
			writeError(w, http.StatusConflict, appliance.ErrHasState.Error())
			return nil, false
		}
		return bundle, true
	case "POST /api/setup/remove":
		if err := a.Idle(); err != nil {
			writeError(w, http.StatusConflict, err.Error())
			return nil, false
		}
		var list clusterv1.ClusterList
		// A management cluster that does not answer is the handler's to judge.
		if u.kube != nil && u.kube.List(r.Context(), &list) == nil && len(list.Items) > 0 {
			writeError(w, http.StatusConflict, fmt.Sprintf("delete the %d clusters first", len(list.Items)))
			return nil, false
		}
	case routeRestoreSnapshot:
	case "POST /api/appliance/etcd-backups/snapshots/{name}/recreate", "POST /api/appliance/etcd-backups/recover":
		if a.SavedSettings() == nil {
			writeError(w, http.StatusConflict, "there is no management cluster to recreate")
			return nil, false
		}
	default:
		writeError(w, http.StatusNotFound, "this change has no preview")
		return nil, false
	}
	return a.SavedSettings(), true
}

// entered is the state passphrase, where a run needs a person to enter it.
func (s *Server) entered() []string {
	if s.Appliance.PassphraseNeeded() {
		return []string{cardPassphrase}
	}
	return nil
}

func (s *Server) loseNewer(p *preview) {
	if j := s.Appliance.Current(); j != nil && j.Stale != nil {
		p.lose(kindPart, "changes a newer apply made")
	}
}

func (s *Server) managementChange(p *preview, rep *assist.Replay, req *managementRequest, busy []string) ([]string, *previewRefusal) {
	var secrets []string
	switch rep.Route {
	case "POST /api/setup/take-over":
		secrets = s.entered()
		p.change("managed by", "", "this appliance")
		s.loseNewer(p)
	case "POST /api/setup/cancel":
		p.change("run", "running", "cancelled")
	case "PUT /api/setup/state-passphrase":
		p.change("state passphrase", onOff(s.Appliance.PassphraseRequired()), onOff(req.Required))
		if req.Required {
			secrets = append([]string{cardNewPassphrase}, s.entered()...)
		} else {
			secrets = []string{cardPassphrase}
		}
	case "POST /api/appliance/spec-key/rotation":
		p.change("recovery key for stored specs", "", "new")
	case "POST /api/appliance/import":
		if len(req.Bundle) == 0 {
			return nil, unprocessable("bundle is missing")
		}
		secrets = []string{cardExportPassphrase}
		p.change("state", "", "imported")
	case "POST /api/setup/remove":
		secrets = s.entered()
		p.lose(kindPart, "management cluster VMs")
		p.lose(kindPart, "templates, pools, users and roles")
		if req.RemoveBackups {
			p.lose(kindPart, "management cluster backups")
		} else {
			p.keep(kindPart, "management cluster backups")
		}
	case routeRestoreSnapshot:
		secrets = s.entered()
		p.lose(kindPart, "changes since "+rep.Values["name"])
		if len(busy) > 0 {
			p.note(warnUnhealthy, "Busy: "+strings.Join(busy, ", "))
		}
	default:
		secrets = s.entered()
		p.lose(kindPart, "management cluster VMs")
		p.lose(kindPart, "changes since "+cmp.Or(rep.Values["name"], "the newest snapshot"))
		if len(req.Nodes) > 0 {
			p.change("nodes", "", strings.Join(req.Nodes, ", "))
		}
	}
	return secrets, nil
}
