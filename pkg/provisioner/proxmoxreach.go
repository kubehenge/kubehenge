package provisioner

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"sync"
	"time"

	"github.com/luthermonson/go-proxmox"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
)

const ProxmoxReachName = "kubehenge-proxmox-reach"

const ProxmoxReachKey = "reach"

type Reachability struct {
	OK          bool         `json:"ok"`
	Error       string       `json:"error,omitempty"`
	Blind       string       `json:"blind,omitempty"`
	Tokens      []TokenState `json:"tokens,omitempty"`
	Unreachable []NodeFault  `json:"unreachable,omitempty"`
	NoQuorum    bool         `json:"noQuorum,omitempty"`
	Checked     time.Time    `json:"checked"`
}

const hostBlindPrivilege = "Sys.Audit on /"

func ParseReachability(cm *corev1.ConfigMap) (Reachability, error) {
	var r Reachability
	if err := json.Unmarshal([]byte(cm.Data[ProxmoxReachKey]), &r); err != nil {
		return Reachability{}, fmt.Errorf("%s: %w", ProxmoxReachName, err)
	}
	return r, nil
}

type ProxmoxReach struct {
	Reader        client.Reader
	Client        client.Client
	Namespace     string
	Proxmox       *proxmox.Client
	Interval      time.Duration
	Now           func() time.Time
	Tokens        *TokenProbes
	TokenInterval time.Duration
	Unreachable   func() []NodeFault

	mu         sync.Mutex
	lastStates []TokenState
	lastTested time.Time
	testing    bool
}

func (*ProxmoxReach) NeedLeaderElection() bool { return true }

func (r *ProxmoxReach) Start(ctx context.Context) error {
	log := ctrl.LoggerFrom(ctx).WithName("proxmox-reach")
	t := time.NewTicker(r.Interval)
	defer t.Stop()
	for {
		if err := r.publish(ctx); err != nil && ctx.Err() == nil {
			log.Error(err, "recording whether Proxmox VE answers")
		}
		select {
		case <-ctx.Done():
			return nil
		case <-t.C:
		}
	}
}

func (r *ProxmoxReach) publish(ctx context.Context) error {
	now := time.Now
	if r.Now != nil {
		now = r.Now
	}
	outcome := Reachability{OK: true, Checked: now().UTC()}
	var version struct {
		Version string `json:"version"`
	}
	ask, cancel := context.WithTimeout(ctx, r.Interval)
	defer cancel()
	if err := r.Proxmox.Get(ask, "/version", &version); err != nil {
		outcome.OK, outcome.Error = false, err.Error()
	} else if _, err := haMaintenance(ask, r.Proxmox); errors.Is(err, proxmox.ErrNotAuthorized) {
		outcome.Blind = hostBlindPrivilege
	}
	outcome.NoQuorum = noQuorum(ask, r.Proxmox)
	outcome.Tokens = r.tokenStates(ctx, outcome.Checked)
	if r.Unreachable != nil {
		outcome.Unreachable = r.Unreachable()
	}
	raw, err := json.Marshal(outcome)
	if err != nil {
		return fmt.Errorf("encoding the outcome: %w", err)
	}
	cm := &corev1.ConfigMap{}
	err = r.Reader.Get(ctx, client.ObjectKey{Namespace: r.Namespace, Name: ProxmoxReachName}, cm)
	switch {
	case apierrors.IsNotFound(err):
		cm = &corev1.ConfigMap{Data: map[string]string{ProxmoxReachKey: string(raw)}}
		cm.Namespace, cm.Name = r.Namespace, ProxmoxReachName
		err = r.Client.Create(ctx, cm)
	case err != nil:
	default:
		cm.Data = map[string]string{ProxmoxReachKey: string(raw)}
		err = r.Client.Update(ctx, cm)
	}
	if err != nil {
		return fmt.Errorf("recording the outcome in %s: %w", ProxmoxReachName, err)
	}
	return nil
}

type clusterStatusEntry struct {
	Type    string `json:"type"`
	Quorate int    `json:"quorate"`
}

func noQuorum(ctx context.Context, r proxmoxReader) bool {
	// A single host has no cluster entry in /cluster/status and counts as quorate.
	var status []clusterStatusEntry
	if err := r.Get(ctx, "/cluster/status", &status); err != nil {
		return false
	}
	return slices.ContainsFunc(status, func(s clusterStatusEntry) bool {
		return s.Type == "cluster" && s.Quorate == 0
	})
}

func (r *ProxmoxReach) tokenStates(ctx context.Context, now time.Time) []TokenState {
	if r.Tokens == nil {
		return nil
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if !r.testing && now.Sub(r.lastTested) >= cmp.Or(r.TokenInterval, TokenCheckInterval) {
		r.testing = true
		go r.testTokens(ctx, now)
	}
	return slices.Clone(r.lastStates)
}

func (r *ProxmoxReach) testTokens(ctx context.Context, started time.Time) {
	states := CheckTokens(ctx, r.Tokens.Probes(ctx))
	if err := r.Tokens.MarkClusters(ctx, states); err != nil && ctx.Err() == nil {
		ctrl.LoggerFrom(ctx).WithName("proxmox-reach").Error(err, "recording a cluster's refused token")
	}
	r.mu.Lock()
	r.lastStates, r.lastTested, r.testing = states, started, false
	r.mu.Unlock()
}
