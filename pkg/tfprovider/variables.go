package tfprovider

import (
	"encoding/json"
	"fmt"
	"maps"
	"slices"

	"github.com/hashicorp/terraform-plugin-framework/types"
)

func variablesOf(v types.String) (map[string]any, error) {
	out := map[string]any{}
	if v.IsNull() || v.IsUnknown() {
		return out, nil
	}
	if err := json.Unmarshal([]byte(v.ValueString()), &out); err != nil {
		return nil, fmt.Errorf("variables must be one JSON object, as jsonencode writes it: %w", err)
	}
	return out, nil
}

func overlay(have, want any) any {
	if w, ok := want.(map[string]any); ok {
		if h, ok := have.(map[string]any); ok {
			out := maps.Clone(h)
			for key, v := range w {
				out[key] = overlay(h[key], v)
			}
			return out
		}
	}
	if w, ok := want.([]any); ok {
		if h, ok := have.([]any); ok && len(h) == len(w) {
			out := make([]any, len(w))
			for i := range w {
				out[i] = overlay(h[i], w[i])
			}
			return out
		}
	}
	return want
}

func project(want, have any) any {
	if w, ok := want.(map[string]any); ok {
		if h, ok := have.(map[string]any); ok {
			out := map[string]any{}
			for key, v := range w {
				if value, there := h[key]; there {
					out[key] = project(v, value)
				}
			}
			return out
		}
	}
	if w, ok := want.([]any); ok {
		if h, ok := have.([]any); ok && len(h) == len(w) {
			out := make([]any, len(w))
			for i := range w {
				out[i] = project(w[i], h[i])
			}
			return out
		}
	}
	return have
}

func dropped(was, now map[string]any, prefix string) []string {
	var out []string
	for _, key := range slices.Sorted(maps.Keys(was)) {
		value, kept := now[key]
		if !kept {
			out = append(out, prefix+key)
			continue
		}
		before, wasObject := was[key].(map[string]any)
		after, isObject := value.(map[string]any)
		if wasObject && isObject {
			out = append(out, dropped(before, after, prefix+key+".")...)
		}
	}
	return out
}

func (p *patch) setVariables(want *model, have map[string]json.RawMessage) error {
	wanted, err := variablesOf(want.Variables)
	if err != nil {
		return err
	}
	for name, v := range wanted {
		var current any
		if raw, there := have[name]; there {
			if bad := json.Unmarshal(raw, &current); bad != nil {
				return fmt.Errorf("reading the setting %s: %w", name, bad)
			}
		}
		merged := overlay(current, v)
		if same(current, merged) {
			continue
		}
		if p.Variables[name], err = encoded(merged); err != nil {
			return err
		}
	}
	return nil
}

func watched(prior types.String, have map[string]json.RawMessage) (types.String, error) {
	if prior.IsNull() {
		return prior, nil
	}
	wanted, err := variablesOf(prior)
	if err != nil {
		return prior, err
	}
	current := map[string]any{}
	for name, raw := range have {
		var value any
		if bad := json.Unmarshal(raw, &value); bad != nil {
			return prior, fmt.Errorf("reading the setting %s: %w", name, bad)
		}
		current[name] = value
	}
	seen := project(wanted, current)
	if same(wanted, seen) {
		return prior, nil
	}
	raw, err := encoded(seen)
	return types.StringValue(string(raw)), err
}
