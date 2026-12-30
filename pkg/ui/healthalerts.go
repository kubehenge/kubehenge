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
	"unicode/utf8"

	clusterv1 "sigs.k8s.io/cluster-api/api/core/v1beta2"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/kubehenge/kubehenge/pkg/provisioner"
)

// sectionAlerts is the health page's list of the alerts firing in the cluster's Alertmanager.
const sectionAlerts = "alerts"

// alertsShown bounds the alerts listed, the worst and oldest first.
const alertsShown = 100

// alertView is one alert firing in the cluster, as Alertmanager has it.
type alertView struct {
	Name string `json:"name"`
	// Title is the name in plain words, such as "Pod crash looping" for KubePodCrashLooping.
	Title     string `json:"title"`
	Severity  string `json:"severity"`
	Namespace string `json:"namespace,omitempty"`
	pod       string
	message   string
	Summary   string    `json:"summary,omitempty"`
	Since     time.Time `json:"since"`
	// fingerprint is Alertmanager's own name for the alert.
	fingerprint string
	// Silenced says Alertmanager holds the alert back under a silence, anyone's.
	Silenced bool `json:"silenced,omitempty"`
}

// alertmanagerAlert is what Alertmanager's API v2 answers of an alert.
type alertStatus struct {
	SilencedBy []string `json:"silencedBy"`
}

type alertmanagerAlert struct {
	Labels      map[string]string `json:"labels"`
	Annotations map[string]string `json:"annotations"`
	StartsAt    time.Time         `json:"startsAt"`
	Fingerprint string            `json:"fingerprint"`
	Status      alertStatus       `json:"status"`
}

// alertSeverities are the alert severities the page lists, as its own. kube-prometheus-stack's
// Watchdog and InfoInhibitor, and its info alerts, are not.
var alertSeverities = map[string]string{"critical": severityError, "warning": severityWarning}

// monitored tells whether the cluster runs the monitoring add-on.
func monitored(c *clusterv1.Cluster) bool {
	var m provisioner.Monitoring
	raw := variableValue(c, "monitoring")
	return raw != nil && json.Unmarshal(raw, &m) == nil && m.Enabled
}

// workloadAlerts reads what fires in the cluster's Alertmanager, as the alerts identity.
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

// alertsSection lists the alerts that fire, and adds each to what needs a look.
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
			Name: al.Labels["alertname"], Title: alertTitle(al.Labels["alertname"]), Severity: severity, Namespace: al.Labels["namespace"], pod: al.Labels["pod"], Summary: summary, Since: al.StartsAt, message: alertMessage(al.Annotations, summary), fingerprint: al.Fingerprint,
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
	for i := range s.Items {
		v := &s.Items[i]
		if v.Silenced {
			continue
		}
		what := v.Title
		if v.Namespace != "" {
			what += " in " + v.Namespace
		}
		if !a.fold(v) {
			a.add(v.Severity, sectionAlerts, what, v.message, v.Since)
			(*a)[len(*a)-1].Fingerprint = v.fingerprint
		}
	}
	return s
}

// fold puts an alert that names a listed pod into that pod's row, so the pod is listed once.
func (a *attention) fold(v *alertView) bool {
	i := slices.IndexFunc(*a, func(r attentionView) bool {
		return r.Pod != nil && r.Pod.Namespace == v.Namespace && r.Pod.Name == v.pod
	})
	if i < 0 {
		return false
	}
	row := &(*a)[i]
	// One sentence, since a closed row shows only the first.
	if message := strings.TrimSuffix(row.Message, "."); message != "" {
		row.Message = message + ", alert: " + v.Title + "."
	} else {
		row.Message = "Alert: " + v.Title + "."
	}
	if severityRank(v.Severity) < severityRank(row.Severity) {
		row.Severity = v.Severity
	}
	return true
}

// alertMessage is the summary and, on a line of its own, the description, which says more of what is
// wrong. A closed row shows the first line alone.
func alertMessage(annotations map[string]string, summary string) string {
	// kube-prometheus rules end with the cluster's name, which one cluster's own Prometheus leaves empty.
	said := cmp.Or(annotations["description"], annotations["message"])
	description := strings.Join(strings.Fields(strings.ReplaceAll(said, " on cluster .", ".")), " ")
	first := annotations["summary"]
	switch {
	case description == "":
		return summary
	case first == "" || first == said:
		return description
	case !strings.ContainsAny(first[len(first)-1:], ".!?"):
		first += "."
	}
	return first + "\n" + description
}

// alertTitle writes an alert's CamelCase name as plain words, without the Kube prefix of the
// kube-prometheus rules: KubePodCrashLooping becomes "Pod crash looping".
func alertTitle(name string) string {
	rest, kube := strings.CutPrefix(name, "Kube")
	if initial, _ := utf8.DecodeRuneInString(rest); !kube || !unicode.IsUpper(initial) {
		rest = name
	}
	text := camelWords(rest)
	if text == "" {
		return name
	}
	initial, size := utf8.DecodeRuneInString(text)
	return string(unicode.ToUpper(initial)) + text[size:]
}

// camelWords reads a camelCase or CamelCase name as lower-case words, acronyms kept in capitals.
func camelWords(name string) string {
	for _, unit := range []string{"GiB", "MiB"} {
		if base, ok := strings.CutSuffix(name, unit); ok && base != "" {
			return camelWords(base) + " in " + unit
		}
	}
	var words []string
	letters := []rune(name)
	start := 0
	for i := 1; i < len(letters); i++ {
		if unicode.IsUpper(letters[i]) && (!unicode.IsUpper(letters[i-1]) || startsWord(string(letters[i+1:]))) {
			words = append(words, string(letters[start:i]))
			start = i
		}
	}
	if name != "" {
		words = append(words, string(letters[start:]))
	}
	for i, w := range words {
		if one := strings.TrimSuffix(w, "s"); len(one) < 2 || one != strings.ToUpper(one) {
			words[i] = strings.ToLower(w)
		}
	}
	return strings.Join(strings.Fields(strings.Join(words, " ")), " ")
}

// startsWord tells whether rest, after a capital, makes that capital the start of a word rather than
// part of an acronym or its plural.
func startsWord(rest string) bool {
	if rest == "" || !unicode.IsLower(rune(rest[0])) {
		return false
	}
	return rest[0] != 's' || len(rest) > 1 && unicode.IsLower(rune(rest[1]))
}
