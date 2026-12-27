package ui

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"

	"golang.org/x/crypto/ssh"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"sigs.k8s.io/controller-runtime/pkg/client"

	clusterv1 "sigs.k8s.io/cluster-api/api/core/v1beta2"

	"github.com/kubehenge/kubehenge/pkg/provisioner"
)

const gitopsVariable = "gitops"

const keyUnreadable = "Key unreadable"

// egressVariable is the proxy the cluster's add-ons go through.
const egressVariable = "egressProxy"

// gitOpsView is what the cluster's owner needs to see of its GitOps: the deploy key's public half
// the controller made, to add to the repository, and the fingerprints of the repository host's keys
// the cluster trusts, to compare with the forge's published ones.
type gitOpsView struct {
	DeployKey            string   `json:"deployKey,omitempty"`
	DeployKeyFingerprint string   `json:"deployKeyFingerprint,omitempty"`
	DeployKeyURL         string   `json:"deployKeyUrl,omitempty"`
	HostKeys             []string `json:"hostKeys,omitempty"`
	// NewHostKeys are what the host presents now in place of HostKeys.
	NewHostKeys []string `json:"newHostKeys,omitempty"`
	// KeyState is a state word in place of the key, for one that cannot be read.
	KeyState string `json:"keyState,omitempty"`
}

const deployKeyUnknown = "unknown"

// deployKeyView is a cluster's deploy key and whether the repository's host takes it yet: accepted,
// waiting while the forge does not hold the public half, or unknown, with why in problem, when the
// host could not be asked.
type deployKeyView struct {
	DeployKey            string `json:"deployKey"`
	DeployKeyFingerprint string `json:"deployKeyFingerprint"`
	State                string `json:"state"`
	Problem              string `json:"problem,omitempty"`
}

// deployKeyOf is the cluster's GitOps where it reads its repository with a deploy key.
func deployKeyOf(w http.ResponseWriter, c *clusterv1.Cluster) *provisioner.GitOps {
	for _, v := range c.Spec.Topology.Variables {
		if v.Name != gitopsVariable {
			continue
		}
		g := &provisioner.GitOps{}
		if err := json.Unmarshal(v.Value.Raw, g); err == nil && g.UsesDeployKey() {
			return g
		}
	}
	writeError(w, http.StatusConflict, "GitOps is off or does not read its repository with a deploy key")
	return nil
}

// deployKey shows the cluster's deploy key and asks the repository's host whether it takes it.
func (s *Server) deployKey(w http.ResponseWriter, r *http.Request, u user) {
	c, _, ok := s.cluster(w, r, u, privSee)
	if !ok {
		return
	}
	if g := deployKeyOf(w, c); g != nil {
		s.showDeployKey(w, r, u, c, g)
	}
}

const noDeployKeyYet = "the cluster has no deploy key yet. It is made once GitOps is applied"

func (s *Server) rotatable(w http.ResponseWriter, r *http.Request, u user) (*clusterv1.Cluster, *provisioner.GitOps, bool) {
	c, _, ok := s.cluster(w, r, u, privSee, privKubeconfig)
	if !ok {
		return nil, nil, false
	}
	if !c.DeletionTimestamp.IsZero() {
		writeError(w, http.StatusConflict, provisioner.ClusterBeingDeleted)
		return nil, nil, false
	}
	g := deployKeyOf(w, c)
	if g == nil {
		return nil, nil, false
	}
	return c, g, true
}

// rotateDeployKey replaces the cluster's deploy key. Like the admin kubeconfig, a key reaches as
// far into the cluster as its repository does, so it needs Sys.Modify on the pool.
func (s *Server) rotateDeployKey(w http.ResponseWriter, r *http.Request, u user) {
	c, g, ok := s.rotatable(w, r, u)
	if !ok {
		return
	}
	if err := provisioner.RotateDeployKey(r.Context(), u.kube, c.Namespace, c.Name); err != nil {
		if errors.Is(err, provisioner.ErrNoDeployKey) {
			writeError(w, http.StatusConflict, noDeployKeyYet)
			return
		}
		s.kubeError(w, r, err)
		return
	}
	s.Log.InfoContext(r.Context(), "rotated deploy key", "user", u.ticket.Username, "cluster", c.Namespace+"/"+c.Name)
	s.stampCredentialsStored(r, u, c)
	s.showDeployKey(w, r, u, c, g)
}

// trustHostKey takes the repository host's new keys, with the right choosing the repository needs.
func (s *Server) trustHostKey(w http.ResponseWriter, r *http.Request, u user) {
	c, _, ok := s.cluster(w, r, u, privSee, privKubeconfig)
	if !ok {
		return
	}
	var in struct {
		Fingerprints []string `json:"fingerprints"`
	}
	if !readJSON(w, r, &in) {
		return
	}
	if err := provisioner.TrustHostKey(r.Context(), u.kube, c.Namespace, c.Name, in.Fingerprints); err != nil {
		if errors.Is(err, provisioner.ErrHostKeyOffer) {
			writeError(w, http.StatusConflict, err.Error())
			return
		}
		s.kubeError(w, r, err)
		return
	}
	s.Log.InfoContext(r.Context(), "trusted new repository host key", "user", u.ticket.Username, "cluster", c.Namespace+"/"+c.Name)
	s.stampCredentialsStored(r, u, c)
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) showDeployKey(w http.ResponseWriter, r *http.Request, u user, c *clusterv1.Cluster, g *provisioner.GitOps) {
	secret := &corev1.Secret{}
	if err := u.kube.Get(r.Context(), client.ObjectKey{Namespace: c.Namespace, Name: provisioner.GitOpsSecretName(c.Name)}, secret); err != nil {
		if apierrors.IsNotFound(err) {
			writeError(w, http.StatusConflict, noDeployKeyYet)
			return
		}
		s.kubeError(w, r, err)
		return
	}
	// A pending key is the one to add to the forge, and the one asked about, while the old one stays in use.
	identity, public := secret.Data["identity"], secret.Data["identity.pub"]
	if pending := secret.Data["pending-identity"]; len(pending) > 0 {
		identity, public = pending, secret.Data["pending-identity.pub"]
	}
	signer, err := ssh.ParsePrivateKey(identity)
	if err != nil {
		writeError(w, http.StatusConflict, "the cluster's deploy key is not readable. Rotate it")
		return
	}
	v := deployKeyView{DeployKey: strings.TrimSpace(string(public)), DeployKeyFingerprint: ssh.FingerprintSHA256(signer.PublicKey()), State: "waiting"}
	accepted, err := s.deployKeyProbes.Accepted(r.Context(), c.Namespace+"/"+c.Name, g.WithHostKeys(secret.Data), identity, s.ProbeDeployKey)
	switch {
	case err != nil:
		v.State, v.Problem = deployKeyUnknown, err.Error()
	case accepted:
		v.State = "accepted"
	}
	writeJSON(w, http.StatusOK, v)
}

func gitOpsOn(raw json.RawMessage) bool {
	var g struct {
		Enabled bool `json:"enabled"`
	}
	return raw != nil && json.Unmarshal(raw, &g) == nil && g.Enabled
}

// allowGitOps checks the right to point a cluster's GitOps at a repository: the engine applies
// whatever the repository holds with its own cluster-wide rights, so whoever chooses the repository
// holds what the admin kubeconfig gives, and needs what taking it does, Sys.Modify on the pool.
// Switching GitOps off needs no more than any other change.
func (s *Server) allowGitOps(w http.ResponseWriter, r *http.Request, u user, path string, value, old json.RawMessage) bool {
	if !gitOpsOn(value) || (old != nil && sameJSON(old, value)) {
		return true
	}
	return s.require(w, r, u, path, privKubeconfig)
}

// addGitOps adds the fingerprints of the host keys the cluster gives, and the deploy key the
// controller made for it once it has, to its view. A key made for another repository is not shown.
func addGitOps(ctx context.Context, u user, v *clusterView) error {
	raw := v.Variables[gitopsVariable]
	if raw == nil {
		return nil
	}
	var given provisioner.GitOps
	if err := json.Unmarshal(raw, &given); err != nil {
		return fmt.Errorf("reading the cluster's GitOps: %w", err)
	}
	g := &gitOpsView{}
	secret := &corev1.Secret{}
	err := u.kube.Get(ctx, client.ObjectKey{Namespace: v.Namespace, Name: provisioner.GitOpsSecretName(v.Name)}, secret)
	if err != nil && !apierrors.IsNotFound(err) {
		return fmt.Errorf("reading the cluster's GitOps keys: %w", err)
	}
	g.HostKeys, g.NewHostKeys = given.HostKeys(secret.Data)
	if public := strings.TrimSpace(string(secret.Data["identity.pub"])); public != "" && string(secret.Data["url"]) == given.Repository.URL {
		if key, _, _, _, err := ssh.ParseAuthorizedKey([]byte(public)); err != nil {
			g.KeyState = keyUnreadable
		} else {
			g.DeployKey, g.DeployKeyFingerprint, g.DeployKeyURL = public, ssh.FingerprintSHA256(key), given.Repository.URL
		}
	}
	if g.DeployKey != "" || g.KeyState != "" || len(g.HostKeys) > 0 {
		v.GitOps = g
	}
	return nil
}
