package ui

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"sigs.k8s.io/controller-runtime/pkg/client"
)

const headlampActionsKey = "headlampActions"

const staticPluginsPrefix = "static-plugins/"

var headlampHelmRoutes = map[string]bool{
	"GET releases/list": true, "GET releases": true, "GET release/history": true, "GET action/status": true,
	"PUT releases/rollback": true, "DELETE releases/uninstall": true,
	"POST release/install": true, "PUT releases/upgrade": true,
	"GET repositories": true, "GET charts": true,
}

var headlampRepositoryRoutes = map[string]bool{
	"POST repositories": true, "PUT repositories/update": true, "DELETE repositories/remove": true,
}

var headlampChartRoutes = map[string]bool{"POST release/install": true, "PUT releases/upgrade": true}

var helmChartName = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_-]*/[A-Za-z0-9][A-Za-z0-9._-]*$`)

const maxHeadlampHelmBody = 1 << 20

func (h *Headlamp) actionsOffered() bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.actions
}

func (s *Server) readHeadlampActions(ctx context.Context, kube client.Client) error {
	on, err := headlampActionsOf(ctx, kube, s.ClassNamespace)
	s.Headlamp.mu.Lock()
	s.Headlamp.actions = on
	s.Headlamp.mu.Unlock()
	return err
}

func headlampActionsOf(ctx context.Context, kube client.Client, namespace string) (bool, error) {
	if kube == nil {
		return false, nil
	}
	cm := &corev1.ConfigMap{}
	err := kube.Get(ctx, client.ObjectKey{Namespace: namespace, Name: interfaceConfigMap}, cm)
	switch {
	case apierrors.IsNotFound(err) || apierrors.IsForbidden(err):
		return false, nil
	case err != nil:
		return false, fmt.Errorf("reading whether the shared Headlamp offers its actions: %w", err)
	}
	return cm.Data[headlampActionsKey] == "true", nil
}

func (s *Server) headlampHelm(w http.ResponseWriter, r *http.Request, u user, cluster, route string) bool {
	route = r.Method + " " + route
	repositories := headlampRepositoryRoutes[route]
	if !s.Headlamp.actionsOffered() || !repositories && !headlampHelmRoutes[route] {
		http.Error(w, "not offered here", http.StatusForbidden)
		return false
	}
	if !s.headlampSees(w, r, u, cluster) {
		return false
	}
	switch {
	case repositories:
		if !s.require(w, r, u, "/", setupPrivileges...) {
			return false
		}
		return r.Method == http.MethodDelete || headlampBody(w, r, checkHelmRepository)
	case headlampChartRoutes[route]:
		return headlampBody(w, r, checkHelmChart)
	default:
		return true
	}
}

func headlampBody(w http.ResponseWriter, r *http.Request, check func([]byte) error) bool {
	raw, err := io.ReadAll(io.LimitReader(r.Body, maxHeadlampHelmBody+1))
	_ = r.Body.Close()
	switch {
	case err != nil:
		http.Error(w, "reading the request failed", http.StatusBadRequest)
		return false
	case len(raw) > maxHeadlampHelmBody:
		http.Error(w, "request too large", http.StatusRequestEntityTooLarge)
		return false
	}
	if err = check(raw); err != nil {
		http.Error(w, err.Error(), http.StatusForbidden)
		return false
	}
	r.Body = io.NopCloser(bytes.NewReader(raw))
	r.ContentLength = int64(len(raw))
	r.Header.Set("Content-Length", strconv.Itoa(len(raw)))
	return true
}

func checkHelmChart(raw []byte) error {
	var req struct {
		Chart            string `json:"chart"`
		DependencyUpdate bool   `json:"dependencyUpdate"`
	}
	if err := json.Unmarshal(raw, &req); err != nil {
		return errors.New("malformed request")
	}
	if !helmChartName.MatchString(req.Chart) {
		return errors.New("install a chart as repository/chart")
	}
	if req.DependencyUpdate {
		return errors.New("dependencies are not fetched here")
	}
	return nil
}

func checkHelmRepository(raw []byte) error {
	var req struct {
		URL                string `json:"url"`
		Insecure           *bool  `json:"insecureSkipTLSverify"`
		PassCredentialsAll *bool  `json:"passCredentialsAll"`
	}
	if err := json.Unmarshal(raw, &req); err != nil {
		return errors.New("malformed request")
	}
	if u, err := url.Parse(req.URL); err != nil || u.Scheme != schemeHTTPS || u.Host == "" || u.User != nil {
		return errors.New("use an HTTPS repository address without credentials")
	}
	if req.Insecure != nil && *req.Insecure {
		return errors.New("repository certificates are always checked")
	}
	if req.PassCredentialsAll != nil && *req.PassCredentialsAll {
		return errors.New("repository credentials go to the repository's own host only")
	}
	return nil
}

func (s *Server) filterHeadlampPlugins(resp *http.Response) error {
	if resp.StatusCode != http.StatusOK || s.Headlamp.actionsOffered() {
		return nil
	}
	raw, err := io.ReadAll(io.LimitReader(resp.Body, maxHeadlampConfig))
	_ = resp.Body.Close()
	if err != nil {
		return fmt.Errorf("reading headlamp's plugins: %w", err)
	}
	var plugins []map[string]any
	if err = json.Unmarshal(raw, &plugins); err != nil {
		return fmt.Errorf("headlamp's plugins: %w", err)
	}
	kept := []map[string]any{}
	for _, p := range plugins {
		if path, ok := p["path"].(string); !ok || !strings.HasPrefix(path, staticPluginsPrefix) {
			kept = append(kept, p)
		}
	}
	out, err := json.Marshal(kept)
	if err != nil {
		return fmt.Errorf("headlamp's plugins: %w", err)
	}
	resp.Body = io.NopCloser(bytes.NewReader(out))
	resp.ContentLength = int64(len(out))
	resp.Header.Set("Content-Length", strconv.Itoa(len(out)))
	resp.Header.Set("Cache-Control", "no-store")
	return nil
}
