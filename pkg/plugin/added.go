package plugin

import (
	"encoding/json"
	"fmt"
	"slices"
	"strings"
)

const (
	anyRule    = "*"
	coreGroup  = "core"
	ruleFields = 4
	maxAdded   = 12
)

// allows notes what a ClusterRole lets its holder do.
func (r *reached) allows(doc map[string]any) {
	if gathers, ok := doc["aggregationRule"]; ok {
		raw, err := json.Marshal(gathers)
		if err == nil {
			r.rules["gather * "+strings.ReplaceAll(string(raw), " ", "")+" *"] = true
		}
	}
	rules, ok := doc["rules"].([]any)
	if !ok {
		return
	}
	for _, one := range rules {
		if rule, ok := one.(map[string]any); ok {
			r.allowsRule(rule)
		}
	}
}

func (r *reached) allowsRule(rule map[string]any) {
	targets := words(rule["resources"], "")
	groups := words(rule["apiGroups"], coreGroup)
	if urls := words(rule["nonResourceURLs"], ""); len(urls) > 0 {
		targets, groups = urls, []string{"url"}
	}
	names := words(rule["resourceNames"], "")
	if len(names) == 0 {
		names = []string{anyRule}
	}
	for _, verb := range words(rule["verbs"], "") {
		for _, group := range groups {
			for _, target := range targets {
				for _, name := range names {
					r.rules[strings.Join([]string{verb, group, target, name}, " ")] = true
				}
			}
		}
	}
}

// words are the strings of a list, with empty in place of "".
func words(v any, empty string) []string {
	list, ok := v.([]any)
	if !ok {
		return nil
	}
	out := make([]string, 0, len(list))
	for _, one := range list {
		word := fmt.Sprint(one)
		if word == "" {
			word = empty
		}
		out = append(out, strings.ReplaceAll(word, " ", ""))
	}
	return out
}

// Added names what next reaches that r does not: roles, wider rules, privileged pods, namespaces
// and hosts.
func (r *Reach) Added(next *Reach) []string {
	var out []string
	note := func(kind string, before, after []string) {
		for _, one := range after {
			if !slices.Contains(before, one) {
				out = append(out, kind+" "+one)
			}
		}
	}
	note("the cluster role", r.Roles, next.Roles)
	out = append(out, wider(r.Rules, next.Rules)...)
	note("privileged pods", r.Privileged, next.Privileged)
	note("the namespace", r.Namespaces, next.Namespaces)
	note("the host", r.Hosts, next.Hosts)
	if len(out) > maxAdded {
		out = append(out[:maxAdded], fmt.Sprintf("%d more", len(out)-maxAdded))
	}
	return out
}

// wider names the rules of after that no rule of before covers, the verbs of one target together.
func wider(before, after []string) []string {
	held := make([][]string, 0, len(before))
	for _, rule := range before {
		held = append(held, strings.Fields(rule))
	}
	var targets []string
	verbs := map[string][]string{}
	for _, rule := range after {
		f := strings.Fields(rule)
		if len(f) != ruleFields || slices.ContainsFunc(held, func(h []string) bool { return covers(h, f) }) {
			continue
		}
		target := f[2]
		if f[1] != coreGroup && f[1] != "url" && f[0] != "gather" {
			target += "." + f[1]
		}
		if f[3] != anyRule {
			target += " named " + f[3]
		}
		if verbs[target] == nil {
			targets = append(targets, target)
		}
		verbs[target] = append(verbs[target], f[0])
	}
	out := make([]string, len(targets))
	for i, target := range targets {
		out[i] = "the right to " + strings.Join(verbs[target], ", ") + " " + target
	}
	return out
}

func covers(held, asked []string) bool {
	if len(held) != len(asked) {
		return false
	}
	for i := range held {
		if held[i] != anyRule && held[i] != asked[i] {
			return false
		}
	}
	return true
}
