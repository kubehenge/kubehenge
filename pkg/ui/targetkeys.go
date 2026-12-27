package ui

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"time"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	clusterv1 "sigs.k8s.io/cluster-api/api/core/v1beta2"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/kubehenge/kubehenge/pkg/appliance"
	"github.com/kubehenge/kubehenge/pkg/provisioner"
)

// targetKeyTarget is the key of the request's backup target, which only an administrator sees and
// changes. Nil when it has answered the request.
func (s *Server) targetKeyTarget(w http.ResponseWriter, r *http.Request, u user) *credentialTarget {
	if !s.require(w, r, u, "/", setupPrivileges...) {
		return nil
	}
	name := r.PathValue("target")
	var saved *appliance.Settings
	if s.Appliance != nil {
		saved = s.Appliance.SavedSettings()
	}
	if saved == nil || !slices.ContainsFunc(saved.BackupTargets, func(t appliance.BackupTarget) bool { return t.Name == name }) {
		writeError(w, http.StatusNotFound, "no such backup target")
		return nil
	}
	purpose, _ := provisioner.CredentialPurposeNamed("backup")
	return &credentialTarget{
		purpose:   purpose,
		key:       client.ObjectKey{Namespace: s.Namespace, Name: provisioner.TargetKeySecretName(name)},
		target:    name,
		canChange: true,
	}
}

func (s *Server) targetKey(w http.ResponseWriter, r *http.Request, u user) {
	if t := s.targetKeyTarget(w, r, u); t != nil {
		s.showCredential(w, r, u, t)
	}
}

func (s *Server) storeTargetKey(w http.ResponseWriter, r *http.Request, u user) {
	if t := s.targetKeyTarget(w, r, u); t != nil {
		s.storeCredential(w, r, u, t)
	}
}

func (s *Server) removeTargetKey(w http.ResponseWriter, r *http.Request, u user) {
	if t := s.targetKeyTarget(w, r, u); t != nil {
		s.removeCredential(w, r, u, t)
	}
}

// targetUse names the clusters that back up to the target, and those whose snapshots fail.
func (s *Server) targetUse(ctx context.Context, target string) (users, failing []string, err error) {
	clusters, err := s.clustersUsing(ctx, target)
	if err != nil {
		return nil, nil, err
	}
	for _, c := range clusters {
		users = append(users, c.Name)
		if have := meta.FindStatusCondition(c.Status.Conditions, provisioner.EtcdSnapshotCondition); have != nil &&
			have.Status == metav1.ConditionFalse && have.Reason == "Failed" {
			failing = append(failing, c.Name)
		}
	}
	return users, failing, nil
}

func (s *Server) clustersUsing(ctx context.Context, target string) ([]*clusterv1.Cluster, error) {
	kube := s.currentKube()
	if kube == nil {
		return nil, nil
	}
	var list clusterv1.ClusterList
	if err := kube.List(ctx, &list); err != nil {
		return nil, fmt.Errorf("listing the clusters: %w", err)
	}
	var using []*clusterv1.Cluster
	for i := range list.Items {
		c := &list.Items[i]
		if !provisioner.Owns(c, s.ClassNamespace) {
			continue
		}
		if targets, err := provisioner.BackupTargetsInUse(c); err == nil && slices.Contains(targets, target) {
			using = append(using, c)
		}
	}
	return using, nil
}

// targetKeyChanged has every user of a target's key take the change.
func (s *Server) targetKeyChanged(r *http.Request, u user, target string) {
	clusters, err := s.clustersUsing(r.Context(), target)
	if err != nil {
		s.Log.WarnContext(r.Context(), "the clusters get the target's key at the controller's next resync", "error", err)
	}
	s.stampCredentialsStored(r, u, clusters...)
	s.refreshTargetKey(r.Context())
}

func (s *Server) refreshTargetKey(ctx context.Context) {
	if err := s.Appliance.RefreshTargetKey(ctx); err != nil {
		s.Log.WarnContext(ctx, "the management backups keep the last key of their target", "error", err)
	}
}

// TargetKey reads a backup target's key, and when it was stored, for the appliance.
func (s *Server) TargetKey(ctx context.Context, target string) (id, secret string, at time.Time, err error) {
	kube := s.currentKube()
	if kube == nil {
		return "", "", at, appliance.ErrNoTargetKey
	}
	stored := &corev1.Secret{}
	err = kube.Get(ctx, client.ObjectKey{Namespace: s.Namespace, Name: provisioner.TargetKeySecretName(target)}, stored)
	if apierrors.IsNotFound(err) {
		return "", "", at, appliance.ErrNoTargetKey
	}
	if err != nil {
		return "", "", at, fmt.Errorf("reading the key of backup target %s: %w", target, err)
	}
	// An etcd restore brings back the Secret as it was, so its time tells it is the older one.
	at = stored.CreationTimestamp.Time
	for _, f := range stored.ManagedFields {
		if f.Time != nil && f.Time.After(at) {
			at = f.Time.Time
		}
	}
	if set, perr := time.Parse(time.RFC3339, stored.Annotations[provisioner.CredentialSetAt]); perr == nil && set.After(at) {
		at = set
	}
	return string(stored.Data["accessKeyID"]), string(stored.Data["secretAccessKey"]), at, nil
}

// deleteDroppedKeys removes the keys of the targets a saved change of the settings took away.
func (s *Server) deleteDroppedKeys(ctx context.Context, dropped []string) {
	kube := s.currentKube()
	if kube == nil {
		return
	}
	for _, name := range dropped {
		secret := &corev1.Secret{Namespace: s.Namespace, Name: provisioner.TargetKeySecretName(name)}
		if err := kube.Delete(ctx, secret); err != nil && !apierrors.IsNotFound(err) {
			s.Log.WarnContext(ctx, "the key of a removed backup target stays", "target", name, "error", err)
		}
	}
}

// useOwnKey switches a cluster off its target's key, once it has one of its own.
func useOwnKey(ctx context.Context, kube client.Client, c *clusterv1.Cluster) error {
	b := backupsOf(c)
	if !b.SharedCredential {
		return nil
	}
	var value map[string]any
	if err := json.Unmarshal(variableValue(c, "backups"), &value); err != nil {
		return fmt.Errorf("reading the backups: %w", err)
	}
	delete(value, "sharedCredential")
	raw, err := json.Marshal(value)
	if err != nil {
		return fmt.Errorf("encoding the backups: %w", err)
	}
	patch := client.MergeFromWithOptions(c.DeepCopy(), client.MergeFromWithOptimisticLock{})
	setVariable(c, "backups", raw)
	return kube.Patch(ctx, c, patch) //nolint:wrapcheck // kubeError answers as the API server did
}
