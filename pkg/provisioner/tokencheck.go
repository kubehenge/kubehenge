package provisioner

import (
	"cmp"
	"context"
	"crypto/x509"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"slices"
	"strings"
	"time"

	"github.com/luthermonson/go-proxmox"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	clusterv1 "sigs.k8s.io/cluster-api/api/core/v1beta2"
	"sigs.k8s.io/controller-runtime/pkg/client"
)

const ProxmoxAccessRefusedCondition = "ProxmoxAccessRefused"

const (
	TokenRefused     = "Refused"
	TokenCertificate = "Certificate"
	TokenUnreachable = "Unreachable"
	TokenPrivileges  = "Privileges"
)

const TokenCheckInterval = 10 * time.Minute

type Need struct {
	Path      string `json:"path"`
	Privilege string `json:"privilege"`
}

func (n Need) String() string { return n.Privilege + " on " + n.Path }

type TokenState struct {
	Name     string `json:"name"`
	OK       bool   `json:"ok"`
	Problem  string `json:"problem,omitempty"`
	Error    string `json:"error,omitempty"`
	Missing  []Need `json:"missing,omitempty"`
	Grant    string `json:"grant,omitempty"`
	Cluster  string `json:"cluster,omitempty"`
	User     string `json:"user,omitempty"`
	Repaired string `json:"repaired,omitempty"`
}

func (s *TokenState) Message() string {
	who := s.subject()
	switch s.Problem {
	case "":
		return ""
	case TokenRefused:
		msg := fmt.Sprintf("%s token is refused by Proxmox VE (%s). It may have expired, been disabled or lost its user.", who, s.Error)
		switch {
		case s.Repaired != "":
			msg += " Kubehenge made it again at " + s.Repaired + ", and does so once an hour at most."
		case s.Cluster != "":
			msg += " Enable the user, or delete it so Kubehenge makes it again."
		}
		return msg
	case TokenCertificate:
		if strings.Contains(s.Error, certificateNames) {
			return fmt.Sprintf("%s token cannot verify the Proxmox VE API's certificate: %s", who, s.Error)
		}
		return who + " does not trust the Proxmox VE certificate. On the Proxmox VE node, run sh install.sh --upgrade --proxmox-ca <file>."
	case TokenPrivileges:
		needs := make([]string, len(s.Missing))
		for i, n := range s.Missing {
			needs[i] = n.String()
		}
		grant := pronoun(needs) + " to " + cmp.Or(s.User, "the token's user")
		if s.Grant != "" {
			grant = s.Grant
		}
		advice := fmt.Sprintf("%s token lacks %s. Grant %s under Datacenter, Permissions.", who, strings.Join(needs, ", "), grant)
		if s.Grant != "" {
			advice += " Or apply the management cluster again."
		}
		return advice
	default:
		return fmt.Sprintf("%s token could not be tested: %s.", who, s.Error)
	}
}

func (s *TokenState) subject() string {
	if s.Cluster == "" {
		return s.Name
	}
	return "Cluster " + bareName(s.Cluster)
}

type Permissions map[string]map[string]int

type TokenProbe struct {
	Name     string
	Cluster  string
	User     string
	Needs    []Need
	Grant    func(missing []Need) string
	Repaired func(ctx context.Context) (time.Time, bool)
	Ask      func(ctx context.Context, paths []string) (Permissions, error)
}

const permissionsPath = "/access/permissions?path="

func AskPermissions(r proxmoxReader) func(context.Context, []string) (Permissions, error) {
	return func(ctx context.Context, paths []string) (Permissions, error) {
		out := Permissions{}
		for _, p := range paths {
			var got Permissions
			if err := r.Get(ctx, permissionsPath+url.QueryEscape(p), &got); err != nil {
				return nil, fmt.Errorf("reading permissions on %s: %w", p, err)
			}
			out[p] = got[p]
		}
		return out, nil
	}
}

type PermissionsRequest struct {
	PermissionsOf []string `json:"permissionsOf"`
}

func AskThroughJob(jobs TokenRunner) func(context.Context, []string) (Permissions, error) {
	return func(ctx context.Context, paths []string) (Permissions, error) {
		out, err := jobs.Run(ctx, PermissionsRequest{PermissionsOf: paths}, tokenJobProbeTimeout)
		if err != nil {
			return nil, fmt.Errorf("asking a token Job: %w", err)
		}
		var got Permissions
		if err := json.Unmarshal([]byte(out), &got); err != nil {
			return nil, fmt.Errorf("the token Job's answer: %w", err)
		}
		return got, nil
	}
}

const tokenJobProbeTimeout = time.Minute

func servePermissions(ctx context.Context, c *proxmox.Client, raw []byte) (string, bool, error) {
	var req PermissionsRequest
	if err := json.Unmarshal(raw, &req); err != nil || len(req.PermissionsOf) == 0 {
		return "", false, nil //nolint:nilerr // not a permissions request, which the caller reads as its own kind
	}
	got, err := AskPermissions(c)(ctx, req.PermissionsOf)
	if err != nil {
		return "", true, err
	}
	out, err := json.Marshal(got)
	if err != nil {
		return "", true, fmt.Errorf("encoding the permissions: %w", err)
	}
	return string(out), true, nil
}

func (p *TokenProbe) Check(ctx context.Context) TokenState {
	state := TokenState{Name: p.Name, Cluster: p.Cluster, User: p.User}
	paths := make([]string, 0, len(p.Needs))
	for _, n := range p.Needs {
		if !slices.Contains(paths, n.Path) {
			paths = append(paths, n.Path)
		}
	}
	got, err := p.Ask(ctx, paths)
	if err != nil {
		state.Problem, state.Error = classifyTokenError(err), err.Error()
		if state.Problem == TokenRefused && p.Repaired != nil {
			if at, ok := p.Repaired(ctx); ok {
				state.Repaired = at.UTC().Format(time.RFC3339)
			}
		}
		return state
	}
	for _, n := range p.Needs {
		if _, ok := got[n.Path][n.Privilege]; !ok {
			state.Missing = append(state.Missing, n)
		}
	}
	if len(state.Missing) > 0 {
		state.Problem = TokenPrivileges
		if p.Grant != nil {
			state.Grant = p.Grant(state.Missing)
		}
		return state
	}
	state.OK = true
	return state
}

const certificateNames = "certificate is valid for"

func classifyTokenError(err error) string {
	var unknown x509.UnknownAuthorityError
	var invalid x509.CertificateInvalidError
	var host x509.HostnameError
	text := err.Error()
	switch {
	case errors.As(err, &unknown) || errors.As(err, &invalid) || errors.As(err, &host) || strings.Contains(text, "x509:") || strings.Contains(text, certificateNames):
		return TokenCertificate
	case errors.Is(err, proxmox.ErrNotAuthorized) || strings.Contains(text, proxmox.ErrNotAuthorized.Error()) ||
		strings.Contains(text, "authentication failure"):
		return TokenRefused
	}
	return TokenUnreachable
}

func CheckTokens(ctx context.Context, probes []TokenProbe) []TokenState {
	states := make([]TokenState, 0, len(probes))
	for i := range probes {
		states = append(states, probes[i].Check(ctx))
	}
	return states
}

func SecretToken(s *corev1.Secret) (string, error) {
	if t := string(s.Data["token"]); t != "" {
		return t, nil
	}
	id, secret := string(s.Data["PROXMOX_TOKEN"]), string(s.Data["PROXMOX_SECRET"])
	if id == "" || secret == "" {
		return "", fmt.Errorf("secret %s/%s holds neither token nor PROXMOX_TOKEN with PROXMOX_SECRET", s.Namespace, s.Name)
	}
	return id + "=" + secret, nil
}

func markClusterAccess(ctx context.Context, c client.Client, live client.Reader, cluster *clusterv1.Cluster, s *TokenState) error {
	var cond *metav1.Condition
	switch {
	case !s.OK:
		cond = &metav1.Condition{Status: metav1.ConditionTrue, Reason: s.Problem, Message: s.Message()}
	case meta.FindStatusCondition(cluster.Status.Conditions, ProxmoxAccessRefusedCondition) == nil:
		return nil
	}
	if _, err := markCluster(ctx, c, live, client.ObjectKeyFromObject(cluster), ProxmoxAccessRefusedCondition, cond); err != nil {
		return fmt.Errorf("marking %s/%s: %w", cluster.Namespace, cluster.Name, err)
	}
	return nil
}
