package ui

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/util/validation"
	clusterv1 "sigs.k8s.io/cluster-api/api/core/v1beta2"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/kubehenge/kubehenge/pkg/notify"
	"github.com/kubehenge/kubehenge/pkg/provisioner"
)

// maxCredentialValue bounds one value of a credential: a token, a key or a password, or a
// provider's key file.
const maxCredentialValue = 16 << 10

// backupPurpose is the credential of a store backups go to.
const backupPurpose = "backup"

// credentialView tells what is known of a stored credential, never its values: the API takes them
// and gives none back.
type credentialView struct {
	Purpose string `json:"purpose"`
	Set     bool   `json:"set"`
	// ResourceVersion names the stored version. A store sends it back, to replace that version only.
	ResourceVersion string `json:"resourceVersion,omitempty"`
	// SetBy and SetAt are the Proxmox VE user who last stored it, and when.
	SetBy string     `json:"setBy,omitempty"`
	SetAt *time.Time `json:"setAt,omitempty"`
	// CanChange tells whether the user may store, replace or remove it.
	CanChange bool `json:"canChange"`
	// Refused says the store did not take the target's key just stored.
	Refused bool `json:"refused,omitempty"`
}

// credentialTarget is where one credential lives: a cluster's, or with no cluster, the one that
// serves every cluster.
type credentialTarget struct {
	purpose provisioner.CredentialPurpose
	key     client.ObjectKey
	cluster *clusterv1.Cluster
	// target names the backup target whose key this is.
	target string
	// canChange tells whether the user may store, replace or remove it.
	canChange bool
}

func (t *credentialTarget) logged(u user) []any {
	attrs := []any{userKey, u.ticket.Username, "credential", t.describe()}
	if t.cluster != nil {
		attrs = append(attrs, "cluster", t.cluster.Namespace+"/"+t.cluster.Name)
	}
	return attrs
}

func (t *credentialTarget) describe() string {
	if t.target != "" {
		return "key of backup target " + t.target
	}
	if t.cluster == nil {
		return t.purpose.Name + " for every cluster"
	}
	return t.purpose.Name + " of " + t.cluster.Namespace + "/" + t.cluster.Name
}

// clusterCredentialTarget finds the request's cluster and credential purpose, checking privs on the
// cluster's pool. Nil when it has answered the request. Seeing a credential needs what seeing the
// cluster does. Changing it needs Sys.Modify on the cluster's pool, as its admin kubeconfig does,
// since a credential reaches as far into what the cluster runs.
func (s *Server) clusterCredentialTarget(w http.ResponseWriter, r *http.Request, u user, privs ...string) *credentialTarget {
	c, access, ok := s.cluster(w, r, u, privs...)
	if !ok {
		return nil
	}
	purpose, known := provisioner.CredentialPurposeNamed(r.PathValue("purpose"))
	if !known || purpose.ApplianceOnly {
		writeError(w, http.StatusNotFound, "no such credential")
		return nil
	}
	// The cluster's name is the credential's label, which holds at most 63 characters.
	if len(validation.IsValidLabelValue(c.Name)) > 0 {
		writeError(w, http.StatusUnprocessableEntity, "credentials need a cluster name of at most 63 characters")
		return nil
	}
	return &credentialTarget{
		purpose:   purpose,
		key:       client.ObjectKey{Namespace: c.Namespace, Name: provisioner.CredentialName(c.Name, purpose.Name)},
		cluster:   c,
		canChange: access.held.Has(privKubeconfig),
	}
}

// changedClusterCredential is the cluster credential a request stores, replaces or removes.
func (s *Server) changedClusterCredential(w http.ResponseWriter, r *http.Request, u user) *credentialTarget {
	t := s.clusterCredentialTarget(w, r, u, privSee, privKubeconfig)
	if t != nil && !t.cluster.DeletionTimestamp.IsZero() {
		writeError(w, http.StatusConflict, provisioner.ClusterBeingDeleted)
		return nil
	}
	return t
}

// applianceCredentialTarget is the request's credential for every cluster, which only an
// administrator sees and changes, as the appliance's other settings. Nil when it has answered the
// request.
func (s *Server) applianceCredentialTarget(w http.ResponseWriter, r *http.Request, u user) *credentialTarget {
	if !s.require(w, r, u, "/", setupPrivileges...) {
		return nil
	}
	purpose, known := provisioner.CredentialPurposeNamed(r.PathValue("purpose"))
	if !known || !purpose.Appliance {
		writeError(w, http.StatusNotFound, "no such credential")
		return nil
	}
	return &credentialTarget{
		purpose:   purpose,
		key:       client.ObjectKey{Namespace: u.namespaces[0], Name: provisioner.CredentialName("", purpose.Name)},
		canChange: true,
	}
}

// Naming privSee has s.cluster refuse a cluster outside the namespaces the interface manages,
// whose Secrets it may not read.
func (s *Server) clusterCredential(w http.ResponseWriter, r *http.Request, u user) {
	if t := s.clusterCredentialTarget(w, r, u, privSee); t != nil {
		s.showCredential(w, r, u, t)
	}
}

func (s *Server) storeClusterCredential(w http.ResponseWriter, r *http.Request, u user) {
	if t := s.changedClusterCredential(w, r, u); t != nil {
		s.storeCredential(w, r, u, t)
	}
}

func (s *Server) removeClusterCredential(w http.ResponseWriter, r *http.Request, u user) {
	if t := s.changedClusterCredential(w, r, u); t != nil {
		s.removeCredential(w, r, u, t)
	}
}

func (s *Server) applianceCredential(w http.ResponseWriter, r *http.Request, u user) {
	if t := s.applianceCredentialTarget(w, r, u); t != nil {
		s.showCredential(w, r, u, t)
	}
}

func (s *Server) storeApplianceCredential(w http.ResponseWriter, r *http.Request, u user) {
	if t := s.applianceCredentialTarget(w, r, u); t != nil {
		s.storeCredential(w, r, u, t)
	}
}

func (s *Server) removeApplianceCredential(w http.ResponseWriter, r *http.Request, u user) {
	if t := s.applianceCredentialTarget(w, r, u); t != nil {
		s.removeCredential(w, r, u, t)
	}
}

var errNotCredential = errors.New("another Secret has the credential's name. An administrator has to delete it")

// stored reads a credential's Secret. It tells whether there is one. A Secret of its name that is no
// credential is an error, as the interface may not touch it.
func stored(ctx context.Context, kube client.Client, t *credentialTarget) (*corev1.Secret, bool, error) {
	secret := &corev1.Secret{}
	if err := kube.Get(ctx, t.key, secret); err != nil {
		if apierrors.IsNotFound(err) {
			return nil, false, nil
		}
		return nil, false, fmt.Errorf("reading the credential %s: %w", t.key, err)
	}
	if secret.Type != provisioner.CredentialType || secret.Labels[provisioner.CredentialLabel] != t.purpose.Name {
		return nil, false, errNotCredential
	}
	return secret, true, nil
}

// viewOf describes a credential's Secret, nil while none is stored.
func viewOf(t *credentialTarget, secret *corev1.Secret) credentialView {
	v := credentialView{Purpose: t.purpose.Name, CanChange: t.canChange}
	if secret == nil {
		return v
	}
	v.Set = true
	v.ResourceVersion = secret.ResourceVersion
	v.SetBy = secret.Annotations[provisioner.CredentialSetBy]
	if at, err := time.Parse(time.RFC3339, secret.Annotations[provisioner.CredentialSetAt]); err == nil {
		v.SetAt = &at
	}
	return v
}

func (s *Server) showCredential(w http.ResponseWriter, r *http.Request, u user, t *credentialTarget) {
	secret, _, err := stored(r.Context(), u.kube, t)
	if err != nil {
		s.credentialError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, viewOf(t, secret))
}

// credentialValues checks that a request gives every required value of the purpose, and nothing
// it does not hold. An optional value left empty is not stored.
func credentialValues(purpose provisioner.CredentialPurpose, values map[string]string) (map[string][]byte, string) {
	keys := slices.Concat(purpose.Keys, purpose.Optional)
	for k := range values {
		if !slices.Contains(keys, k) {
			return nil, fmt.Sprintf("a %s credential holds %s, not %s", purpose.Name, strings.Join(keys, ", "), k)
		}
	}
	data := make(map[string][]byte, len(keys))
	for _, k := range keys {
		// A pasted value often carries a trailing newline or space that the provider would refuse.
		v := strings.TrimSpace(values[k])
		switch {
		case v == "" && slices.Contains(purpose.Optional, k):
			continue
		case v == "":
			return nil, "enter " + k
		case len(v) > maxCredentialValue:
			return nil, fmt.Sprintf("%s: at most %d bytes", k, maxCredentialValue)
		case !utf8.ValidString(v):
			return nil, k + ": not valid text"
		}
		data[k] = []byte(v)
	}
	if slices.Contains(notify.Purposes, purpose.Name) {
		if _, err := notify.Parse(purpose.Name, data, nil); err != nil {
			return nil, err.Error()
		}
	}
	return data, ""
}

// newCredential is a credential's Secret before its first values. storeCredential makes a
// cluster's credential owned by the cluster, so that deleting the cluster deletes it with it.
func newCredential(t *credentialTarget) *corev1.Secret {
	return &corev1.Secret{Namespace: t.key.Namespace, Name: t.key.Name, Type: provisioner.CredentialType}
}

// credentialStale answers a store made against a credential someone has stored or removed since.
const credentialStale = "the credential changed meanwhile. Reload and try again" //nolint:gosec // a message, not a credential

// storeCredential stores a credential, or replaces the one stored, as a whole.
func (s *Server) storeCredential(w http.ResponseWriter, r *http.Request, u user, t *credentialTarget) {
	var req struct {
		Values map[string]string `json:"values"`
		// ResourceVersion is the version the form was opened against, empty for a new credential.
		ResourceVersion string `json:"resourceVersion"`
	}
	if !readJSON(w, r, &req) {
		return
	}
	data, problem := credentialValues(t.purpose, req.Values)
	if problem != "" {
		writeError(w, http.StatusUnprocessableEntity, problem)
		return
	}
	ctx := r.Context()
	secret, set, err := stored(ctx, u.kube, t)
	if err != nil {
		s.credentialError(w, r, err)
		return
	}
	if req.ResourceVersion != "" && (!set || secret.ResourceVersion != req.ResourceVersion) {
		writeError(w, http.StatusPreconditionFailed, credentialStale)
		return
	}
	if !set {
		secret = nil
	}
	if secret, err = putCredential(ctx, u, t, secret, data); err != nil {
		s.credentialError(w, r, err)
		return
	}
	if t.cluster != nil {
		if err := noteCredentialStored(ctx, u.kube, t.cluster, t.key.Name); err != nil {
			s.Log.WarnContext(ctx, "a credential stored again is still noted as removed", "credential", t.describe(), "error", err)
		}
		if t.purpose.Name == backupPurpose {
			if err := useOwnKey(ctx, u.kube, t.cluster); err != nil {
				s.kubeError(w, r, err)
				return
			}
		}
	}
	s.Log.InfoContext(r.Context(), "stored credential", t.logged(u)...)
	s.credentialChanged(r, u, t)
	view := viewOf(t, secret)
	if t.target != "" {
		view.Refused = s.Appliance.TargetRefusesKey(ctx, t.target, string(data["accessKeyID"]), string(data["secretAccessKey"]))
	}
	writeJSON(w, http.StatusOK, view)
}

// putCredential writes a credential's Secret, secret being nil while none is stored.
func putCredential(ctx context.Context, u user, t *credentialTarget, secret *corev1.Secret, data map[string][]byte) (*corev1.Secret, error) {
	set := secret != nil
	if !set {
		secret = newCredential(t)
	}
	if secret.Labels == nil {
		secret.Labels = map[string]string{}
	}
	secret.Labels[provisioner.CredentialLabel] = t.purpose.Name
	if t.target != "" {
		secret.Labels[provisioner.BackupTargetLabel] = t.target
	}
	if t.cluster != nil {
		secret.Labels[provisioner.CredentialClusterLabel] = t.cluster.Name
		// The credential is the live cluster's from here on, whichever create stored it first. A
		// create's mark would have the controller judge it by that create's Cluster.
		delete(secret.Labels, provisioner.CreateRequestKey)
		if !slices.ContainsFunc(secret.OwnerReferences, func(o metav1.OwnerReference) bool { return o.UID == t.cluster.UID }) {
			secret.OwnerReferences = append(secret.OwnerReferences, provisioner.CredentialOwner(t.cluster))
		}
	}
	if secret.Annotations == nil {
		secret.Annotations = map[string]string{}
	}
	secret.Annotations[provisioner.CredentialSetBy] = u.ticket.Username
	secret.Annotations[provisioner.CredentialSetAt] = time.Now().UTC().Format(time.RFC3339)
	secret.Data = data
	var err error
	if set {
		err = u.kube.Update(ctx, secret)
	} else {
		err = u.kube.Create(ctx, secret)
	}
	return secret, err //nolint:wrapcheck // kubeError answers as the API server did
}

func (s *Server) removeCredential(w http.ResponseWriter, r *http.Request, u user, t *credentialTarget) {
	ctx := r.Context()
	secret, set, err := stored(ctx, u.kube, t)
	if err == nil && t.cluster != nil {
		// Noted before the Secret goes, so that no stored spec is written in between.
		err = noteCredentialRemoved(ctx, u.kube, t.cluster, t.key.Name)
	}
	if err == nil && set {
		err = u.kube.Delete(ctx, secret, client.Preconditions{UID: &secret.UID, ResourceVersion: &secret.ResourceVersion})
	}
	if err != nil && !apierrors.IsNotFound(err) {
		s.credentialError(w, r, err)
		return
	}
	if set {
		s.Log.InfoContext(r.Context(), "removed credential", t.logged(u)...)
		s.credentialChanged(r, u, t)
	}
	w.WriteHeader(http.StatusNoContent)
}

// removedCredentials are the credentials the Cluster notes as removed through the interface.
func removedCredentials(c *clusterv1.Cluster) []string {
	return strings.Fields(c.Annotations[provisioner.RemovedCredentialsAnnotation])
}

func noteCredentialRemoved(ctx context.Context, kube client.Client, c *clusterv1.Cluster, name string) error {
	names := removedCredentials(c)
	if slices.Contains(names, name) {
		return nil
	}
	return noteRemovedCredentials(ctx, kube, c, append(names, name))
}

func noteCredentialStored(ctx context.Context, kube client.Client, c *clusterv1.Cluster, stored ...string) error {
	names := removedCredentials(c)
	noted := len(names)
	names = slices.DeleteFunc(names, func(n string) bool { return slices.Contains(stored, n) })
	if len(names) == noted {
		return nil
	}
	return noteRemovedCredentials(ctx, kube, c, names)
}

func noteRemovedCredentials(ctx context.Context, kube client.Client, c *clusterv1.Cluster, names []string) error {
	return annotate(ctx, kube, c, map[string]any{provisioner.RemovedCredentialsAnnotation: strings.Join(names, " ")})
}

// credentialChanged marks the clusters that use a credential just stored or removed: its own
// cluster, or for the DNS-01 credential of every cluster, those that chose it.
func (s *Server) credentialChanged(r *http.Request, u user, t *credentialTarget) {
	switch {
	case t.target != "":
		s.targetKeyChanged(r, u, t.target)
	case t.cluster != nil:
		s.stampCredentialsStored(r, u, t.cluster)
	case t.purpose.Name == "dns01":
		s.stampCredentialsStored(r, u, s.sharingDNS01(r, u)...)
	}
}

func (s *Server) credentialError(w http.ResponseWriter, r *http.Request, err error) {
	switch {
	case errors.Is(err, errNotCredential):
		writeError(w, http.StatusConflict, err.Error())
	case apierrors.IsAlreadyExists(err), apierrors.IsConflict(err):
		writeError(w, http.StatusConflict, "the credential changed meanwhile. Try again")
	default:
		s.kubeError(w, r, err)
	}
}
