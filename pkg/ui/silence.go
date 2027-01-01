package ui

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"time"

	clusterv1 "sigs.k8s.io/cluster-api/api/core/v1beta2"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/kubehenge/kubehenge/pkg/provisioner"
)

type silenceView struct {
	Until  time.Time `json:"until,omitzero"`
	Change bool      `json:"change,omitempty"`
	Auto   bool      `json:"auto,omitempty"`
}

func silenceViewOf(s provisioner.Silence) *silenceView {
	return &silenceView{Until: s.Until, Change: s.Change, Auto: s.Auto}
}

type silences struct {
	cluster  *silenceView
	machines map[string]*silenceView
}

func (s silences) none() bool { return s.cluster == nil && len(s.machines) == 0 }

func silencesOf(c *clusterv1.Cluster, machines []clusterv1.Machine, now time.Time) silences {
	var s silences
	if on, ok := provisioner.ClusterSilence(c, machines, now); ok {
		s.cluster = silenceViewOf(on)
	}
	for i := range machines {
		if on, ok := provisioner.MachineSilence(c, &machines[i], machines, now); ok {
			if s.machines == nil {
				s.machines = map[string]*silenceView{}
			}
			s.machines[machines[i].Name] = silenceViewOf(on)
		}
	}
	return s
}

func readSilences(ctx context.Context, kube client.Client, c *clusterv1.Cluster, now time.Time) silences {
	return silencesOf(c, readMachines(ctx, kube, c), now)
}

func (s silences) of(machine string) *silenceView {
	if on := s.machines[machine]; machine != "" && on != nil {
		return on
	}
	return s.cluster
}

func (s silences) apply(c *clusterv1.Cluster, v *healthView) {
	if s.none() {
		return
	}
	for i := range v.Nodes.Items {
		v.Nodes.Items[i].Silenced = s.of(v.Nodes.Items[i].Machine)
	}
	counted := []attentionView{}
	for i := range v.Attention {
		v.Attention[i].Silenced = s.of(v.Attention[i].Machine)
		if v.Attention[i].Silenced == nil {
			counted = append(counted, v.Attention[i])
		}
	}
	slices.SortStableFunc(v.Attention, func(x, y attentionView) int {
		return rankSilenced(x.Silenced != nil) - rankSilenced(y.Silenced != nil)
	})
	v.Verdict = verdict(c, v.unreachable && s.cluster == nil, counted)
}

func rankSilenced(silenced bool) int { //nolint:revive // a rank, not control coupling
	if silenced {
		return 1
	}
	return 0
}

type silenceRequest struct {
	Until  time.Time `json:"until,omitzero"`
	Change bool      `json:"change,omitempty"`
}

func (q silenceRequest) value(changing bool, now time.Time) (string, error) {
	switch {
	case q.Change && !q.Until.IsZero():
		return "", errors.New("give an end time or the change, not both")
	case q.Change && !changing:
		return "", errors.New("no change is running")
	case q.Change:
		return provisioner.SilenceChange, nil
	case q.Until.IsZero():
		return "", errors.New("give an end time or the change")
	}
	value := q.Until.UTC().Format(time.RFC3339)
	if err := provisioner.CheckSilence(value, now); err != nil {
		return "", fmt.Errorf("until: %w", err)
	}
	return value, nil
}

func (s *Server) silenceCluster(w http.ResponseWriter, r *http.Request, u user) {
	c, _, ok := s.cluster(w, r, u, privChange)
	if !ok {
		return
	}
	s.setSilence(w, r, u, c, c, true)
}

func (s *Server) unsilenceCluster(w http.ResponseWriter, r *http.Request, u user) {
	c, _, ok := s.cluster(w, r, u, privChange)
	if !ok {
		return
	}
	s.setSilence(w, r, u, c, c, false)
}

func (s *Server) silenceMachine(w http.ResponseWriter, r *http.Request, u user) {
	c, m, ok := s.clusterMachine(w, r, u, privChange)
	if !ok {
		return
	}
	s.setSilence(w, r, u, c, m, true)
}

func (s *Server) unsilenceMachine(w http.ResponseWriter, r *http.Request, u user) {
	c, m, ok := s.clusterMachine(w, r, u, privChange)
	if !ok {
		return
	}
	s.setSilence(w, r, u, c, m, false)
}

func refuseSilenceDeleting(w http.ResponseWriter, c *clusterv1.Cluster) bool {
	return !c.DeletionTimestamp.IsZero() && refuse(w, beingDeleted)
}

func (s *Server) silenceValue(w http.ResponseWriter, r *http.Request, u user, c *clusterv1.Cluster, q silenceRequest) (string, bool) {
	list := readMachines(r.Context(), u.kube, c)
	text, err := q.value(provisioner.ChangeRunning(list, s.now()), s.now())
	if err != nil {
		writeError(w, http.StatusUnprocessableEntity, err.Error())
		return "", false
	}
	return text, true
}

func (s *Server) setSilence(w http.ResponseWriter, r *http.Request, u user, c *clusterv1.Cluster, obj client.Object, on bool) { //nolint:revive // one path for set and clear
	if refuseSilenceDeleting(w, c) {
		return
	}
	var value any
	if on {
		var q silenceRequest
		if !readJSON(w, r, &q) {
			return
		}
		text, ok := s.silenceValue(w, r, u, c, q)
		if !ok {
			return
		}
		value = text
	}
	if err := annotate(r.Context(), u.kube, obj, map[string]any{provisioner.SilenceAnnotation: value}); err != nil {
		s.kubeError(w, r, err)
		return
	}
	s.Log.Info("silence changed", "user", u.ticket.Username, "cluster", c.Namespace+"/"+c.Name, "object", obj.GetName(), "silenced", on)
	w.WriteHeader(http.StatusNoContent)
}

func readMachines(ctx context.Context, kube client.Client, c *clusterv1.Cluster) []clusterv1.Machine {
	var list clusterv1.MachineList
	if err := kube.List(ctx, &list, client.InNamespace(c.Namespace), client.MatchingLabels{clusterv1.ClusterNameLabel: c.Name}); err != nil {
		return nil
	}
	return list.Items
}
