package ui

import (
	"context"
	"fmt"
	"slices"
	"strings"

	clusterv1 "sigs.k8s.io/cluster-api/api/core/v1beta2"

	"github.com/kubehenge/kubehenge/pkg/appliance"
	"github.com/kubehenge/kubehenge/pkg/provisioner"
)

// targetUsers names, by backup target, what backs up to it: clusters and the management cluster.
func (s *Server) targetUsers(ctx context.Context) (map[string][]string, error) {
	users := map[string][]string{}
	if st := s.Appliance.EtcdBackups().Settings; st != nil {
		users[st.Target] = []string{"the management cluster"}
	}
	kube := s.currentKube()
	if kube == nil {
		return users, nil
	}
	var clusters clusterv1.ClusterList
	if err := kube.List(ctx, &clusters); err != nil {
		return nil, fmt.Errorf("listing the clusters: %w", err)
	}
	for i := range clusters.Items {
		c := &clusters.Items[i]
		if !provisioner.Owns(c, s.ClassNamespace) {
			continue
		}
		targets, err := provisioner.BackupTargetsInUse(c)
		if err != nil {
			return nil, fmt.Errorf("reading cluster %s/%s's backups: %w", c.Namespace, c.Name, err)
		}
		for _, t := range targets {
			users[t] = append(users[t], c.Namespace+"/"+c.Name)
		}
	}
	return users, nil
}

// droppedTargets are the targets a save would take away.
func (s *Server) droppedTargets(next *appliance.Settings) []string {
	saved := s.Appliance.SavedSettings()
	if saved == nil {
		return nil
	}
	var dropped []string
	for _, t := range saved.BackupTargets {
		if !slices.ContainsFunc(next.BackupTargets, func(n appliance.BackupTarget) bool { return n.Name == t.Name }) {
			dropped = append(dropped, t.Name)
		}
	}
	return dropped
}

// droppedInUse says which of them something backs up to, or is "".
func (s *Server) droppedInUse(ctx context.Context, dropped []string) (string, error) {
	if len(dropped) == 0 {
		return "", nil
	}
	users, err := s.targetUsers(ctx)
	if err != nil {
		return "", err
	}
	var refused []string
	for _, name := range dropped {
		if by := users[name]; len(by) > 0 {
			refused = append(refused, fmt.Sprintf("Backup target %s is used by %s.", name, strings.Join(by, ", ")))
		}
	}
	return strings.Join(refused, " "), nil
}
