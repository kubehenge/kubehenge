package provisioner

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/kubehenge/kubehenge/pkg/plugin"
)

// How an outside plugin takes a patch version. A minor or major one always waits.
const (
	PluginUpdatesAsk   = "ask"
	PluginUpdatesAll   = "all"
	PluginUpdatesNever = "never"
)

// Updates is the setting in force.
func (p *Plugin) Updates() string {
	if p.Spec.Automatic != nil && !*p.Spec.Automatic {
		return PluginUpdatesNever
	}
	return cmp.Or(p.Spec.Updates, PluginUpdatesAsk)
}

// SetPluginUpdates chooses how an outside plugin takes patch versions.
func SetPluginUpdates(to string) PluginEdit {
	return func(p *Plugin) (string, error) {
		said := map[string]string{
			PluginUpdatesAsk:   "takes patches, and asks when rights or key change",
			PluginUpdatesAll:   "takes all patches",
			PluginUpdatesNever: "never updates by itself",
		}[to]
		if said == "" {
			return "", fmt.Errorf("the update setting is %s, %s or %s", PluginUpdatesAsk, PluginUpdatesAll, PluginUpdatesNever)
		}
		if officialName(p.Metadata.Name) {
			return "", fmt.Errorf("%s is official: only a plugin from outside has this setting", p.Metadata.Name)
		}
		p.Spec.Updates, p.Spec.Automatic = to, nil
		return p.Metadata.Name + " " + said, nil
	}
}

// compare keeps in the status what target adds over the running version. A comparison that failed
// is made again after the next look at the index.
func (p *Plugins) compare(ctx context.Context, t *pluginTrial, target string) *PluginChanges {
	s := &t.obj.Status
	if c := s.Changes; c != nil && c.From == s.Version && c.Version == target && (c.Failed == "" || c.Checked.Equal(s.Checked)) {
		return c
	}
	s.Changes = &PluginChanges{From: s.Version, Version: target, Checked: s.Checked}
	added, err := p.added(ctx, t, s.Version, target)
	if err != nil {
		s.Changes.Failed = err.Error()
	}
	s.Changes.New = added
	return s.Changes
}

func (p *Plugins) added(ctx context.Context, t *pluginTrial, from, to string) ([]string, error) {
	old, ok := t.known.versions[from]
	if !ok {
		return nil, errors.New("the running version " + from + " cannot be read")
	}
	next := t.known.versions[to]
	reachOf := p.reach
	if reachOf == nil {
		reachOf = plugin.ReachOf
	}
	before, err := reachOf(ctx, old.file)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", from, err)
	}
	after, err := reachOf(ctx, next.file)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", to, err)
	}
	added := before.Added(&after)
	if old.key != "" && next.key != "" && old.key != next.key {
		added = append([]string{"a new publisher's key"}, added...)
	}
	return added, nil
}

// ChangeNote says what the compared version adds, for the page, the command and assistants.
func (s *PluginStatus) ChangeNote() string {
	c := s.Changes
	if c == nil || (c.Version != s.Available && c.Version != s.Version && c.Version != s.Candidate) {
		return ""
	}
	switch {
	case c.Failed != "":
		return c.Version + " could not be compared: " + c.Failed
	case len(c.New) == 0:
		return ""
	case c.Version == s.Version:
		return c.Version + " added " + strings.Join(c.New, "; ")
	}
	return c.Version + " asks for " + strings.Join(c.New, "; ")
}
