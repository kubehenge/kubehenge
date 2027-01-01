package ui

import (
	"crypto/rand"
	"net/http"
	"time"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	clusterv1 "sigs.k8s.io/cluster-api/api/core/v1beta2"
	"sigs.k8s.io/controller-runtime/pkg/client"

	corev1 "k8s.io/api/core/v1"

	"github.com/kubehenge/kubehenge/pkg/provisioner"
)

const createTimeout = 30 * time.Second

func (s *Server) storeKeyAhead(w http.ResponseWriter, r *http.Request, u user, req *createRequest, pool string, c *clusterv1.Cluster) (*corev1.Secret, bool) {
	if len(req.BackupKey) == 0 {
		return nil, true
	}
	if !s.require(w, r, u, pool, privKubeconfig) {
		return nil, false
	}
	purpose, _ := provisioner.CredentialPurposeNamed(backupPurpose)
	data, problem := credentialValues(purpose, req.BackupKey)
	if problem != "" {
		writeError(w, http.StatusUnprocessableEntity, "backup key: "+problem)
		return nil, false
	}
	if r.URL.Query().Get("dryRun") == metav1.DryRunAll {
		return nil, true
	}
	ctx := r.Context()
	exists := &clusterv1.Cluster{}
	switch err := u.kube.Get(ctx, client.ObjectKey{Namespace: req.Namespace, Name: req.Name}, exists); {
	case err == nil:
		writeError(w, http.StatusConflict, "cluster "+req.Namespace+"/"+req.Name+" already exists")
		return nil, false
	case !apierrors.IsNotFound(err):
		s.kubeError(w, r, err)
		return nil, false
	}
	request := rand.Text()
	secret := &corev1.Secret{
		Namespace: req.Namespace, Name: provisioner.CredentialName(req.Name, purpose.Name),
		Labels: map[string]string{
			provisioner.CredentialLabel: purpose.Name, provisioner.CredentialClusterLabel: req.Name,
			provisioner.CreateRequestKey: request,
		},
		Annotations: map[string]string{
			provisioner.CredentialSetBy: u.ticket.Username,
			provisioner.CredentialSetAt: s.now().UTC().Format(time.RFC3339),
		},
		Type: provisioner.CredentialType,
		Data: data,
	}
	if err := u.kube.Create(ctx, secret); err != nil {
		if !apierrors.IsAlreadyExists(err) {
			s.kubeError(w, r, err)
			return nil, false
		}
		if !s.replaceLeftover(w, r, u, req, secret) {
			return nil, false
		}
	}
	if c.Annotations == nil {
		c.Annotations = map[string]string{}
	}
	c.Annotations[provisioner.CreateRequestKey] = request
	return secret, true
}

func (s *Server) replaceLeftover(w http.ResponseWriter, r *http.Request, u user, req *createRequest, secret *corev1.Secret) bool {
	ctx := r.Context()
	exists := "a credential named " + secret.Name + " exists. Create the cluster without a key to use it, or remove it first"
	old := &corev1.Secret{}
	if err := u.kube.Get(ctx, client.ObjectKeyFromObject(secret), old); err != nil {
		if apierrors.IsNotFound(err) {
			writeError(w, http.StatusConflict, exists)
			return false
		}
		s.kubeError(w, r, err)
		return false
	}
	if old.Labels[provisioner.CreateRequestKey] == "" || len(old.OwnerReferences) > 0 {
		writeError(w, http.StatusConflict, exists)
		return false
	}
	if set, err := time.Parse(time.RFC3339, old.Annotations[provisioner.CredentialSetAt]); err != nil || s.now().Sub(set) < createTimeout {
		writeError(w, http.StatusConflict, "another create of cluster "+req.Namespace+"/"+req.Name+" is under way. Try again in a minute")
		return false
	}
	switch err := u.kube.Get(ctx, client.ObjectKey{Namespace: req.Namespace, Name: req.Name}, &clusterv1.Cluster{}); {
	case err == nil:
		writeError(w, http.StatusConflict, "cluster "+req.Namespace+"/"+req.Name+" already exists")
		return false
	case !apierrors.IsNotFound(err):
		s.kubeError(w, r, err)
		return false
	}
	if err := u.kube.Delete(ctx, old, client.Preconditions{UID: &old.UID, ResourceVersion: &old.ResourceVersion}); err != nil && !apierrors.IsNotFound(err) {
		if apierrors.IsConflict(err) {
			writeError(w, http.StatusConflict, exists)
			return false
		}
		s.kubeError(w, r, err)
		return false
	}
	if err := u.kube.Create(ctx, secret); err != nil {
		if apierrors.IsAlreadyExists(err) {
			writeError(w, http.StatusConflict, exists)
			return false
		}
		s.kubeError(w, r, err)
		return false
	}
	return true
}

func (s *Server) dropKeyAhead(r *http.Request, u user, key *corev1.Secret) {
	if key == nil {
		return
	}
	ctx := r.Context()
	if err := u.kube.Delete(ctx, key, client.Preconditions{UID: &key.UID}); err != nil && !apierrors.IsNotFound(err) {
		s.Log.ErrorContext(ctx, "deleting a key stored ahead of a cluster not made", "secret", client.ObjectKeyFromObject(key), "error", err)
	}
}

func (s *Server) ownKeyAhead(r *http.Request, u user, key *corev1.Secret, c *clusterv1.Cluster) {
	if key == nil {
		return
	}
	ctx := r.Context()
	key.OwnerReferences = []metav1.OwnerReference{provisioner.CredentialOwner(c)}
	if err := u.kube.Update(ctx, key); err != nil {
		s.Log.ErrorContext(ctx, "making a cluster the owner of its key", "secret", client.ObjectKeyFromObject(key), "error", err)
	}
}
