package appliance

import (
	"bytes"
	"encoding/json"
	"fmt"
	"maps"
	"slices"
)

func Rebase(opened, typed, saved *Settings) (*Settings, []string, error) {
	o, err := fieldsOf(opened)
	if err != nil {
		return nil, nil, err
	}
	y, err := fieldsOf(typed)
	if err != nil {
		return nil, nil, err
	}
	t, err := fieldsOf(saved)
	if err != nil {
		return nil, nil, err
	}
	merged, clashes := maps.Clone(y), []string{}
	for _, fields := range fieldsThatCountAsOne(saved, o, y, t) {
		clashes = append(clashes, mergeFields(merged, fields, o, y, t)...)
	}
	raw, err := json.Marshal(merged)
	if err != nil {
		return nil, nil, fmt.Errorf("encoding the settings: %w", err)
	}
	out := &Settings{}
	if err = json.Unmarshal(raw, out); err != nil {
		return nil, nil, fmt.Errorf("reading the settings: %w", err)
	}
	out.takeWorkedOut(saved)
	slices.Sort(clashes)
	return out, clashes, nil
}

func mergeFields(merged map[string]json.RawMessage, fields []string, opened, typed, saved map[string]json.RawMessage) []string {
	same := func(a, b map[string]json.RawMessage) bool {
		return !slices.ContainsFunc(fields, func(f string) bool { return !bytes.Equal(a[f], b[f]) })
	}
	var clashes []string
	switch {
	case same(opened, saved):
	case same(opened, typed):
		for _, f := range fields {
			delete(merged, f)
			if v, ok := saved[f]; ok {
				merged[f] = v
			}
		}
	default:
		for _, f := range fields {
			if !bytes.Equal(typed[f], saved[f]) {
				clashes = append(clashes, f)
			}
		}
	}
	return clashes
}

func fieldsThatCountAsOne(saved *Settings, all ...map[string]json.RawMessage) [][]string {
	gateway := "gateway"
	if len(saved.IPFamilies) > 0 && saved.IPFamilies[0] == "IPv6" {
		gateway = "gatewayIPv6"
	}
	together := [][]string{{"nodes", "nodeAddresses", "nodeAddressesIPv6"}, {"apiAddress", gateway}}
	rest := map[string]bool{}
	for _, fields := range all {
		for f := range fields {
			rest[f] = true
		}
	}
	for _, f := range slices.Concat(together...) {
		delete(rest, f)
	}
	groups := make([][]string, 0, len(together)+len(rest))
	groups = append(groups, together...)
	for f := range rest {
		groups = append(groups, []string{f})
	}
	return groups
}

func fieldsOf(s *Settings) (map[string]json.RawMessage, error) {
	raw, err := json.Marshal(s.withoutWorkedOut())
	if err != nil {
		return nil, fmt.Errorf("encoding the settings: %w", err)
	}
	var out map[string]json.RawMessage
	if err = json.Unmarshal(raw, &out); err != nil {
		return nil, fmt.Errorf("reading the settings: %w", err)
	}
	return out, nil
}

func (s *Settings) withoutWorkedOut() *Settings {
	out := *s
	out.ControllerImageRelease = ""
	if s.Proxy != nil {
		p := *s.Proxy
		out.Proxy = &p
	}
	clearBundles(&out)
	out.ClusterOIDC = slices.Clone(s.ClusterOIDC)
	for i := range out.ClusterOIDC {
		out.ClusterOIDC[i].PublicIssuer = false
	}
	return &out
}

func (s *Settings) takeWorkedOut(saved *Settings) {
	s.ControllerImageRelease = saved.ControllerImageRelease
	if s.SiteCA == saved.SiteCA {
		s.SiteBundle = saved.SiteBundle
	}
	if s.Proxy != nil && saved.Proxy != nil && s.Proxy.CABundle == saved.Proxy.CABundle {
		s.Proxy.Bundle = saved.Proxy.Bundle
	}
	for i := range s.ClusterOIDC {
		for j := range saved.ClusterOIDC {
			if saved.ClusterOIDC[j].IssuerURL == s.ClusterOIDC[i].IssuerURL {
				s.ClusterOIDC[i].PublicIssuer = saved.ClusterOIDC[j].PublicIssuer
			}
		}
	}
}
