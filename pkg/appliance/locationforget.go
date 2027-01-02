package appliance

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"strings"
	"time"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/types"
	clusterv1 "sigs.k8s.io/cluster-api/api/core/v1beta2"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/kubehenge/kubehenge/pkg/provisioner"
)

const (
	locationForgettingLine = "Forgetting it"
	locationGiveUpPoll     = 5 * time.Second
	locationGiveUpWait     = provisioner.AbandonGrace + 10*time.Minute
)

// LocationAnswers reports whether anything serves at a Proxmox VE's address.
func LocationAnswers(ctx context.Context, address string) bool {
	_, _, err := servedChain(ctx, address)
	return err == nil
}

// AbandonLocation gives up a Proxmox VE that is gone for good: its clusters, its objects here and its record.
func (a *Appliance) AbandonLocation(ctx context.Context, j *Job, s *LocationStore, id, username string) error {
	record, err := a.Location(id)
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	j.Add(locationForgettingLine)
	if err = s.giveUpClusters(ctx, j, id, username); err != nil {
		return err
	}
	var left []string
	if record != nil && a.HasLocationState(id) {
		left = record.Objects()
	}
	j.Add(locationWritingLine)
	if err = s.Delete(ctx, id); err != nil {
		return err
	}
	if err = a.ForgetLocation(id); err != nil {
		return err
	}
	for _, what := range left {
		j.LeaveBehind(what)
	}
	return nil
}

// giveUpClusters deletes the location's clusters and abandons what cannot be deleted without it.
func (s *LocationStore) giveUpClusters(ctx context.Context, j *Job, id, username string) error {
	poll, wait := s.Poll, s.Wait
	if poll == 0 {
		poll, wait = locationGiveUpPoll, locationGiveUpWait
	}
	ctx, cancel := context.WithTimeout(ctx, wait)
	defer cancel()
	told := map[string]bool{}
	for {
		using, err := s.Clusters(ctx, id)
		if err != nil || len(using) == 0 {
			return err
		}
		for _, name := range using {
			if !told[name] {
				j.Add("Giving up the cluster " + name + ", which takes a few minutes")
				told[name] = true
			}
			if err = s.abandonCluster(ctx, name, username); err != nil {
				return fmt.Errorf("giving up the cluster %s: %w", name, err)
			}
		}
		select {
		case <-ctx.Done():
			return fmt.Errorf("these clusters are still being deleted, run it again: %s", strings.Join(using, ", "))
		case <-time.After(poll):
		}
	}
}

// abandonCluster deletes a cluster first, as only one being deleted can be abandoned.
func (s *LocationStore) abandonCluster(ctx context.Context, name, username string) error {
	namespace, short, _ := strings.Cut(name, "/")
	c := &clusterv1.Cluster{}
	if err := s.Client.Get(ctx, client.ObjectKey{Namespace: namespace, Name: short}, c); err != nil {
		return client.IgnoreNotFound(err) //nolint:wrapcheck // the caller names the cluster
	}
	note := func(key, value string) error {
		patch := fmt.Appendf(nil, `{"metadata":{"annotations":{%q:%q}}}`, key, value)
		return client.IgnoreNotFound(s.Client.Patch(ctx, c, client.RawPatch(types.MergePatchType, patch)))
	}
	if c.DeletionTimestamp.IsZero() {
		if err := note(provisioner.AllowDeletionAnnotation, username); err != nil {
			return err
		}
		if err := s.Client.Delete(ctx, c); err != nil && !apierrors.IsNotFound(err) {
			return err //nolint:wrapcheck // the caller names the cluster
		}
		if err := s.Client.Get(ctx, client.ObjectKeyFromObject(c), c); err != nil {
			return client.IgnoreNotFound(err) //nolint:wrapcheck // the caller names the cluster
		}
	}
	if provisioner.Abandoned(c) {
		return nil
	}
	return note(provisioner.AbandonAnnotation, c.Name)
}
