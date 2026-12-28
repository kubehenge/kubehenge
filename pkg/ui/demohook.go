package ui

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"slices"
	"strings"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	clusterv1 "sigs.k8s.io/cluster-api/api/core/v1beta2"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/kubehenge/kubehenge/pkg/assist"
	"github.com/kubehenge/kubehenge/pkg/provisioner"
)

const demoHookGrant = "Test runner"

// demoAssistant is what a test asks the demo to start with.
type demoAssistant struct {
	Choice   string                  `json:"choice"`
	Switches map[string]assist.State `json:"switches"`
	Logs     []demoLog               `json:"logs"`
}

type demoLog struct {
	Cluster   string   `json:"cluster"`
	Namespace string   `json:"namespace"`
	Pod       string   `json:"pod"`
	Lines     []string `json:"lines"`
}

// AddDemoAssistant makes the grant a test asks for, plants its log lines and returns the grant's key.
// It withdraws the sample's waiting requests, so that none holds a cluster. Only the demo does this.
func (s *Server) AddDemoAssistant(ctx context.Context, raw []byte) (string, error) {
	if s.demo == nil {
		return "", errors.New("only the demo takes a test assistant")
	}
	var want demoAssistant
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&want); err != nil {
		return "", fmt.Errorf("reading the test assistant: %w", err)
	}
	i := slices.IndexFunc(assist.Choices, func(c assist.Choice) bool { return c.Name == want.Choice })
	if i < 0 {
		return "", fmt.Errorf("no choice is named %q", want.Choice)
	}
	switches := demoSwitches(assist.Choices[i])
	maps.Copy(switches, want.Switches)
	for _, l := range want.Logs {
		if err := s.plantDemoLog(ctx, &l); err != nil {
			return "", fmt.Errorf("the log of %s/%s in %s: %w", l.Namespace, l.Pod, l.Cluster, err)
		}
	}
	if err := s.withdrawDemoRequests(ctx); err != nil {
		return "", err
	}
	_, key, err := s.grants.Add(ctx, &assist.NewGrant{
		Person: demoUser, Name: demoHookGrant, Made: assist.ByKey,
		PVEToken: demoUser + "!" + assistantTokenPrefix + "demo=demo",
		Switches: switches, Ends: s.now().Add(demoKeyLife),
	})
	if err != nil {
		return "", fmt.Errorf("the test assistant: %w", err)
	}
	return key, nil
}

func (s *Server) plantDemoLog(ctx context.Context, l *demoLog) error {
	c := &clusterv1.Cluster{}
	if err := s.Kube.Get(ctx, client.ObjectKey{Namespace: demoNamespace, Name: l.Cluster}, c); err != nil {
		return fmt.Errorf("the cluster: %w", err)
	}
	wl, why, err := s.healthWorkload(ctx, s.Kube, c, provisioner.IdentityLogs)
	switch {
	case err != nil:
		return err
	case why != "":
		return errors.New(why)
	}
	if _, err = wl.Kube.CoreV1().Pods(l.Namespace).Get(ctx, l.Pod, metav1.GetOptions{}); err != nil {
		return fmt.Errorf("the pod: %w", err)
	}
	if wl.planted == nil {
		wl.planted = map[string][]string{}
	}
	wl.planted[l.Namespace+"/"+l.Pod] = l.Lines
	return nil
}

func (s *Server) withdrawDemoRequests(ctx context.Context) error {
	requests, err := s.grants.Requests(ctx)
	if err != nil {
		return fmt.Errorf("the sample's requests: %w", err)
	}
	for i := range requests {
		if requests[i].State != assist.Waiting {
			continue
		}
		if _, err = s.grants.Close(ctx, requests[i].ID, assist.Withdrawn, "", ""); err != nil {
			return fmt.Errorf("the sample's requests: %w", err)
		}
	}
	return nil
}

// dispatchDemo makes an approved change in the sample data where a handler holds it there. Any other
// change only ends as done, so that the demo never reaches a real cluster or host.
func (s *Server) dispatchDemo(ctx context.Context, u user, rep *assist.Replay, generation int64) (assist.RequestState, string) {
	if !strings.HasPrefix(rep.Path, "/api/clusters") && !strings.HasPrefix(rep.Path, "/api/release-pins") ||
		strings.Contains(rep.Route, "/credentials/{purpose}") {
		return assist.Done, ""
	}
	a, err := s.serve(ctx, u, rep, generation)
	switch {
	case err != nil:
		return assist.Failed, err.Error()
	case a.status >= http.StatusBadRequest && a.status < http.StatusInternalServerError:
		return assist.Failed, a.refusal()
	}
	return assist.Done, ""
}
