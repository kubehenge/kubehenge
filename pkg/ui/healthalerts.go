package ui

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"
	"unicode"

	clusterv1 "sigs.k8s.io/cluster-api/api/core/v1beta2"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/kubehenge/kubehenge/pkg/provisioner"
)

const sectionAlerts = "alerts"

const alertsShown = 100

type alertView struct {
	Name      string    `json:"name"`
	Title     string    `json:"title"`
	Severity  string    `json:"severity"`
	Namespace string    `json:"namespace,omitempty"`
	Summary   string    `json:"summary,omitempty"`
	Since     time.Time `json:"since"`
	Silenced  bool      `json:"silenced,omitempty"`
}

type alertStatus struct {
	SilencedBy []string `json:"silencedBy"`
}

type alertmanagerAlert struct {
	Labels      map[string]string `json:"labels"`
	Annotations map[string]string `json:"annotations"`
	StartsAt    time.Time         `json:"startsAt"`
	Status      alertStatus       `json:"status"`
}

var alertSeverities = map[string]string{"critical": severityError, "warning": severityWarning}

func monitored(c *clusterv1.Cluster) bool {
	var m provisioner.Monitoring
	raw := variableValue(c, "monitoring")
	return raw != nil && json.Unmarshal(raw, &m) == nil && m.Enabled
}

func (s *Server) workloadAlerts(ctx context.Context, kube client.Client, c *clusterv1.Cluster) ([]alertmanagerAlert, error) {
	w, why, err := s.healthWorkload(ctx, kube, c, provisioner.IdentityAlerts)
	switch {
	case err != nil:
		return nil, err
	case why != "":
		return nil, errors.New(why)
	case w.Alerts == nil:
		return nil, errors.New("no way to Alertmanager")
	}
	body, err := w.Alerts(ctx)
	if err != nil {
		return nil, err
	}
	var alerts []alertmanagerAlert
	if err := json.Unmarshal(body, &alerts); err != nil {
		return nil, fmt.Errorf("reading Alertmanager's answer: %w", err)
	}
	return alerts, nil
}

func alertsSection(wl *workloadRead, a *attention) section[alertView] {
	s := section[alertView]{Items: []alertView{}}
	if wl.alertsErr != nil {
		s.Error = problem(wl.alertsErr)
		return s
	}
	for i := range wl.alerts {
		al := &wl.alerts[i]
		severity, ok := alertSeverities[al.Labels["severity"]]
		if !ok {
			continue
		}
		summary := cmp.Or(al.Annotations["summary"], al.Annotations["description"], al.Annotations["message"])
		s.Items = append(s.Items, alertView{
			Name: al.Labels["alertname"], Title: alertTitle(al.Labels["alertname"]), Severity: severity, Namespace: al.Labels["namespace"], Summary: summary, Since: al.StartsAt,
			Silenced: len(al.Status.SilencedBy) > 0,
		})
	}
	slices.SortStableFunc(s.Items, func(x, y alertView) int {
		return cmp.Or(cmp.Compare(rankSilenced(x.Silenced), rankSilenced(y.Silenced)), cmp.Compare(severityRank(x.Severity), severityRank(y.Severity)), x.Since.Compare(y.Since),
			strings.Compare(x.Name, y.Name), strings.Compare(x.Namespace, y.Namespace))
	})
	if len(s.Items) > alertsShown {
		s.Items, s.Truncated = s.Items[:alertsShown], true
	}
	for _, v := range s.Items {
		if v.Silenced {
			continue
		}
		what := v.Title
		if v.Namespace != "" {
			what += " in " + v.Namespace
		}
		if !namesListedPod(*a, v.Summary) {
			a.add(v.Severity, sectionAlerts, what, v.Summary, v.Since)
		}
	}
	return s
}

func namesListedPod(rows []attentionView, summary string) bool {
	return slices.ContainsFunc(rows, func(r attentionView) bool {
		return r.Pod != nil && strings.Contains(summary, r.Pod.Namespace+"/"+r.Pod.Name)
	})
}

func alertTitle(name string) string {
	text := camelWords(strings.TrimPrefix(name, "Kube"))
	if text == "" {
		return name
	}
	return strings.ToUpper(text[:1]) + text[1:]
}

func camelWords(name string) string {
	var words []string
	start := 0
	for i := 1; i < len(name); i++ {
		if unicode.IsUpper(rune(name[i])) && !unicode.IsUpper(rune(name[i-1])) {
			words = append(words, name[start:i])
			start = i
		}
	}
	if name != "" {
		words = append(words, name[start:])
	}
	return strings.ToLower(strings.Join(words, " "))
}
