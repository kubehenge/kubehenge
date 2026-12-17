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

const maxCredentialValue = 16 << 10

type credentialView struct {
	Purpose         string     `json:"purpose"`
	Set             bool       `json:"set"`
	ResourceVersion string     `json:"resourceVersion,omitempty"`
	SetBy           string     `json:"setBy,omitempty"`
	SetAt           *time.Time `json:"setAt,omitempty"`
	CanChange       bool       `json:"canChange"`
}

type credentialTarget struct {
	purpose   provisioner.CredentialPurpose
	key       client.ObjectKey
	cluster   *clusterv1.Cluster
	canChange bool
}

func (t *credentialTarget) describe() string {
	if t.cluster == nil {
		return t.purpose.Name + " for every cluster"
	}
	return t.purpose.Name + " of " + t.cluster.Namespace + "/" + t.cluster.Name
}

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

func (s *Server) changedClusterCredential(w http.ResponseWriter, r *http.Request, u user) *credentialTarget {
	t := s.clusterCredentialTarget(w, r, u, privSee, privKubeconfig)
	if t != nil && !t.cluster.DeletionTimestamp.IsZero() {
		writeError(w, http.StatusConflict, provisioner.ClusterBeingDeleted)
		return nil
	}
	return t
}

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

func credentialValues(purpose provisioner.CredentialPurpose, values map[string]string) (map[string][]byte, string) {
	keys := slices.Concat(purpose.Keys, purpose.Optional)
	for k := range values {
		if !slices.Contains(keys, k) {
			return nil, fmt.Sprintf("a %s credential holds %s, not %s", purpose.Name, strings.Join(keys, ", "), k)
		}
	}
	data := make(map[string][]byte, len(keys))
	for _, k := range keys {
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

func newCredential(t *credentialTarget) *corev1.Secret {
	return &corev1.Secret{Namespace: t.key.Namespace, Name: t.key.Name, Type: provisioner.CredentialType}
}

const credentialStale = "the credential changed meanwhile. Reload and try again" //nolint:gosec // a message, not a credential

func (s *Server) storeCredential(w http.ResponseWriter, r *http.Request, u user, t *credentialTarget) {
	var req struct {
		Values          map[string]string `json:"values"`
		ResourceVersion string            `json:"resourceVersion"`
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
		secret = newCredential(t)
	}
	if secret.Labels == nil {
		secret.Labels = map[string]string{}
	}
	secret.Labels[provisioner.CredentialLabel] = t.purpose.Name
	if t.cluster != nil {
		secret.Labels[provisioner.CredentialClusterLabel] = t.cluster.Name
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
	if set {
		err = u.kube.Update(ctx, secret)
	} else {
		err = u.kube.Create(ctx, secret)
	}
	if err != nil {
		s.credentialError(w, r, err)
		return
	}
	s.Log.InfoContext(r.Context(), "stored credential", "user", u.ticket.Username, "credential", t.describe())
	s.credentialChanged(r, u, t)
	writeJSON(w, http.StatusOK, viewOf(t, secret))
}

func (s *Server) removeCredential(w http.ResponseWriter, r *http.Request, u user, t *credentialTarget) {
	ctx := r.Context()
	secret, set, err := stored(ctx, u.kube, t)
	if err == nil && set {
		err = u.kube.Delete(ctx, secret, client.Preconditions{UID: &secret.UID, ResourceVersion: &secret.ResourceVersion})
	}
	if err != nil && !apierrors.IsNotFound(err) {
		s.credentialError(w, r, err)
		return
	}
	if set {
		s.Log.InfoContext(r.Context(), "removed credential", "user", u.ticket.Username, "credential", t.describe())
		s.credentialChanged(r, u, t)
	}
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) credentialChanged(r *http.Request, u user, t *credentialTarget) {
	switch {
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
