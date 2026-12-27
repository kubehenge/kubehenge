package assist

import (
	"encoding/json"
	"maps"
	"regexp"
	"slices"
	"strconv"
	"strings"
)

// Input is one value of the body an assistant wrote, as the approver reads it.
type Input struct {
	Field string `json:"field"`
	Value string `json:"value"`
	// Hidden says the value may be a secret and is left out.
	Hidden bool `json:"hidden,omitempty"`
}

// secretField is a field whose value is a secret.
// spellchecker:disable-next-line
var secretField = regexp.MustCompile(`(?i)(password|passphrase|token|secret(access)?key|apikey|authorization)$`)

// address is a text that is one address with a scheme and nothing else.
var address = regexp.MustCompile(`^[A-Za-z][\w+.-]*://\S*$`)

// secretInput alone decides which values the approver is not shown.
func secretInput(name, value string) bool {
	return secretField.MatchString(name) || address.MatchString(value) && (login.MatchString(value) || queried.MatchString(value))
}

// InputOf lists every value of the request's body, so that nothing runs unseen. The confirmation
// is left out, as the approver types it.
func InputOf(r *Replay) []Input {
	var body map[string]any
	if len(r.Body) == 0 || decodeOne(r.Body, &body) != nil {
		return nil
	}
	if r.Confirm != "" {
		delete(body, "confirm")
	}
	var out []Input
	for _, k := range slices.Sorted(maps.Keys(body)) {
		out = appendInput(out, k, k, body[k])
	}
	return out
}

// Changing leaves out the pools' machine values and the variables that changed names no change of.
func Changing(inputs []Input, changed []string) []Input {
	return slices.DeleteFunc(inputs, func(in Input) bool {
		field, ok := settingField(in.Field)
		return ok && !in.Hidden && !slices.ContainsFunc(changed, func(c string) bool { return within(c, field) || within(field, c) })
	})
}

// settingField is an input's path as a change names it, without a list's places.
func settingField(path string) (string, bool) {
	path, _, _ = strings.Cut(path, "[")
	if v, ok := strings.CutPrefix(path, "variables."); ok {
		return v, true
	}
	if pool, ok := strings.CutPrefix(path, "pools."); ok {
		if name, rest, found := strings.Cut(pool, "."); found && strings.HasPrefix(rest, "machine.") {
			return "pools[" + name + "]." + rest, true
		}
	}
	return "", false
}

func within(path, of string) bool {
	rest, ok := strings.CutPrefix(path, of)
	return ok && (rest == "" || rest[0] == '.' || rest[0] == '[')
}

// appendInput adds the value at path, whose nearest field is name.
func appendInput(out []Input, path, name string, v any) []Input {
	switch v := v.(type) {
	case map[string]any:
		for _, k := range slices.Sorted(maps.Keys(v)) {
			out = appendInput(out, path+"."+k, k, v[k])
		}
		if len(v) > 0 {
			return out
		}
	case []any:
		for i, item := range v {
			out = appendInput(out, path+"["+strconv.Itoa(i)+"]", name, item)
		}
		if len(v) > 0 {
			return out
		}
	}
	text, ok := v.(string)
	if !ok || strings.TrimSpace(text) == "" {
		raw, err := json.Marshal(v)
		if err != nil {
			return append(out, Input{Field: path, Hidden: true})
		}
		text = string(raw)
	}
	if secretInput(name, text) {
		return append(out, Input{Field: path, Hidden: true})
	}
	return append(out, Input{Field: path, Value: text})
}
