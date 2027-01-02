package ui

import (
	"context"
	"encoding/json"
	"errors"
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
	purpose, _ := provisioner.CredentialPurposeNamed(backupPurpose)
	return &credentialTarget{
		purpose:   purpose,
		key:       client.ObjectKey{Namespace: s.Namespace, Name: provisioner.TargetKeySecretName(name)},
		target:    name,
		canChange: true,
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

type targetKeyState struct {
	Set     bool     `json:"set"`
	Old     []string `json:"old,omitempty"`
	Failing []string `json:"failing,omitempty"`
}

func (s *Server) targetKeyStates(ctx context.Context) map[string]targetKeyState {
	kube, saved := s.currentKube(), s.Appliance.SavedSettings()
	if kube == nil || saved == nil {
		return nil
	}
	states := map[string]targetKeyState{}
	for _, t := range saved.BackupTargets {
		secret := &corev1.Secret{}
		err := kube.Get(ctx, client.ObjectKey{Namespace: s.Namespace, Name: provisioner.TargetKeySecretName(t.Name)}, secret)
		if apierrors.IsNotFound(err) {
			states[t.Name] = targetKeyState{}
			continue
		}
		clusters, cerr := s.clustersUsing(ctx, t.Name)
		if err = errors.Join(err, cerr); err != nil {
			s.Log.WarnContext(ctx, "the state of a backup target's key is unread", "target", t.Name, "error", err)
			continue
		}
		state := targetKeyState{Set: true}
		for _, c := range clusters {
			name := c.Namespace + "/" + c.Name
			if provisioner.HandedTargetKey(c, t.Name) && c.Annotations[provisioner.TargetKeyHandedAnnotation] != secret.ResourceVersion {
				state.Old = append(state.Old, name)
			}
			if have := meta.FindStatusCondition(c.Status.Conditions, provisioner.EtcdSnapshotCondition); have != nil &&
				have.Status == metav1.ConditionFalse && have.Reason == stateFailed {
				state.Failing = append(state.Failing, name)
			}
		}
		states[t.Name] = state
	}
	return states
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

type setupKeys map[string]map[string]string

func (k setupKeys) check(targets []appliance.BackupTarget) string {
	purpose, _ := provisioner.CredentialPurposeNamed(backupPurpose)
	for name, values := range k {
		if !slices.ContainsFunc(targets, func(t appliance.BackupTarget) bool { return t.Name == name }) {
			return "no such backup target: " + name
		}
		if values == nil {
			continue
		}
		if _, problem := credentialValues(purpose, values); problem != "" {
			return "key for " + name + ": " + problem
		}
	}
	return ""
}

func (s *Server) storeSetupKeys(r *http.Request, u user, keys setupKeys) {
	if u.kube = s.currentKube(); u.kube == nil {
		return
	}
	ctx := r.Context()
	purpose, _ := provisioner.CredentialPurposeNamed(backupPurpose)
	for name, values := range keys {
		t := &credentialTarget{purpose: purpose, target: name, key: client.ObjectKey{Namespace: s.Namespace, Name: provisioner.TargetKeySecretName(name)}}
		secret, set, err := stored(ctx, u.kube, t)
		switch {
		case err != nil:
		case values == nil && set:
			err = u.kube.Delete(ctx, secret)
		case values != nil:
			data, _ := credentialValues(purpose, values)
			if !set {
				secret = nil
			}
			_, err = putCredential(ctx, u, t, secret, data)
		}
		if err != nil {
			s.Log.WarnContext(ctx, "the key of a backup target was not saved", "target", name, "error", err)
			continue
		}
		s.Log.InfoContext(ctx, "changed credential", "user", u.ticket.Username, "credential", t.describe())
		s.targetKeyChanged(r, u, name)
	}
}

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

func (s *Server) TargetKey(ctx context.Context, target string) (appliance.StoredTargetKey, error) {
	var none appliance.StoredTargetKey
	kube := s.currentKube()
	if kube == nil {
		return none, appliance.ErrNoTargetKey
	}
	stored := &corev1.Secret{}
	err := kube.Get(ctx, client.ObjectKey{Namespace: s.Namespace, Name: provisioner.TargetKeySecretName(target)}, stored)
	if apierrors.IsNotFound(err) {
		return none, appliance.ErrNoTargetKey
	}
	if err != nil {
		return none, fmt.Errorf("reading the key of backup target %s: %w", target, err)
	}
	at := stored.CreationTimestamp.Time
	for _, f := range stored.ManagedFields {
		if f.Time != nil && f.Time.After(at) {
			at = f.Time.Time
		}
	}
	if set, perr := time.Parse(time.RFC3339, stored.Annotations[provisioner.CredentialSetAt]); perr == nil && set.After(at) {
		at = set
	}
	return appliance.StoredTargetKey{ID: string(stored.Data["accessKeyID"]), Secret: string(stored.Data["secretAccessKey"]), At: at}, nil
}

func (s *Server) deleteDroppedKeys(ctx context.Context, dropped []string) {
	kube, saved := s.currentKube(), s.Appliance.SavedSettings()
	if kube == nil || saved == nil {
		return
	}
	for _, name := range dropped {
		if slices.ContainsFunc(saved.BackupTargets, func(t appliance.BackupTarget) bool { return t.Name == name }) {
			continue
		}
		secret := &corev1.Secret{Namespace: s.Namespace, Name: provisioner.TargetKeySecretName(name)}
		if err := kube.Delete(ctx, secret); err != nil && !apierrors.IsNotFound(err) {
			s.Log.WarnContext(ctx, "the key of a removed backup target stays", "target", name, "error", err)
		}
	}
}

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
