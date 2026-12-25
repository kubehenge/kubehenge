package assist

import (
	"encoding/json"
	"fmt"
	"maps"
	"reflect"
	"slices"
	"strconv"
	"strings"

	clusterv1 "sigs.k8s.io/cluster-api/api/core/v1beta2"
)

// Change is one kind of change to a cluster, as Kubehenge reads it from the objects.
type Change struct {
	// Action names the one action whose switch the change belongs to.
	Action string
	Field  string
	Old    string
	New    string
	Lost   bool
	Weaker bool
	// Credential says that a stored credential has to be entered again for a new address.
	Credential bool
}

const (
	changedValue = "changed"
	noValue      = "none"
	onValue      = "on"
	offValue     = "off"
	longestValue = 100
)

// Classify lists what a change from before to after does. class gives the variables' and timeouts'
// defaults. What no rule names counts as trusted.
func Classify(before, after *clusterv1.Cluster, class *clusterv1.ClusterClass) []Change {
	c := &classifier{before: before, after: after, class: class, schemas: map[string]*clusterv1.JSONSchemaProps{}}
	for i := range class.Spec.Variables {
		v := &class.Spec.Variables[i]
		c.schemas[v.Name] = &v.Schema.OpenAPIV3Schema
	}
	c.was, c.is = c.variables(before), c.variables(after)
	c.topology()
	for _, name := range union(c.was, c.is) {
		c.diff(name, name, c.schemas[name], c.was[name], c.is[name], c.is)
	}
	c.pools()
	c.marks("annotations", before.Annotations, after.Annotations)
	c.marks("labels", before.Labels, after.Labels)
	c.rest("spec", specRest(before), specRest(after))
	return c.changes
}

type classifier struct {
	before, after *clusterv1.Cluster
	class         *clusterv1.ClusterClass
	schemas       map[string]*clusterv1.JSONSchemaProps
	// was and is are the variables before and after, with their defaults written out.
	was, is map[string]any
	changes []Change
}

// variables are a cluster's variables as plain values, every default of the class written out.
func (c *classifier) variables(cluster *clusterv1.Cluster) map[string]any {
	raw := map[string]any{}
	for _, v := range cluster.Spec.Topology.Variables {
		raw[v.Name] = decode(v.Value.Raw)
	}
	out := map[string]any{}
	for _, name := range union(raw, c.schemas) {
		if v := fill(name, c.schemas[name], raw[name]); v != nil {
			out[name] = v
		}
	}
	return out
}

func jsonOf(v any) string {
	raw, err := json.Marshal(v)
	if err != nil {
		return ""
	}
	return string(raw)
}

func decode(raw []byte) any {
	var v any
	if json.Unmarshal(raw, &v) != nil {
		return string(raw)
	}
	return v
}

// impliedDefaults are defaults a schema leaves to what reads the variable.
var impliedDefaults = map[string]any{"monitoring.alertReceivers.requireTLS": true}

// fill writes out the defaults of value and drops what only says the same as leaving it out, so that
// two ways of writing one setting compare equal.
func fill(path string, s *clusterv1.JSONSchemaProps, value any) any {
	def := impliedDefaults[path]
	if s != nil && s.Default != nil {
		def = decode(s.Default.Raw)
	}
	if value == nil {
		value = def
	}
	if s == nil {
		return value
	}
	switch {
	case len(s.Properties) > 0 || s.AdditionalProperties != nil:
		return fillObject(path, s, value)
	case s.Items != nil:
		return fillList(path, s.Items, value, def)
	case value == false && def != true, value == "" && (def == nil || def == ""):
		return nil
	}
	return value
}

func fillObject(path string, s *clusterv1.JSONSchemaProps, value any) any {
	m, ok := value.(map[string]any)
	if !ok && value != nil {
		return value
	}
	out := map[string]any{}
	for _, k := range union(m, s.Properties) {
		p, child := property(path, s, k)
		if v := fill(p, child, m[k]); v != nil {
			out[k] = v
		}
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

func fillList(path string, items *clusterv1.JSONSchemaProps, value, def any) any {
	list, ok := value.([]any)
	if !ok || (len(list) == 0 && def == nil) {
		if ok {
			return nil
		}
		return value
	}
	out := make([]any, len(list))
	for i := range list {
		out[i] = fill(path, items, list[i])
	}
	if !slices.Contains(orderedLists, path) {
		sortValues(out)
	}
	return out
}

// property is the path and schema of an object's key.
func property(path string, s *clusterv1.JSONSchemaProps, key string) (string, *clusterv1.JSONSchemaProps) {
	if p, ok := s.Properties[key]; ok {
		return path + "." + key, &p
	}
	if s.AdditionalProperties != nil {
		return path + ".*", s.AdditionalProperties
	}
	return path + "." + key, nil
}

// diff adds what differs between two filled values of the rule path, shown as field. parent is the
// object after the change that holds the value.
func (c *classifier) diff(path, field string, s *clusterv1.JSONSchemaProps, was, is any, parent map[string]any) {
	if reflect.DeepEqual(was, is) {
		return
	}
	if s != nil && (c.diffObject(path, field, s, was, is) || c.diffKeyed(path, field, s, was, is)) {
		return
	}
	c.leaf(path, field, s, was, is, parent)
}

func (c *classifier) diffObject(path, field string, s *clusterv1.JSONSchemaProps, was, is any) bool {
	a, ok1 := asObject(was)
	b, ok2 := asObject(is)
	if !ok1 || !ok2 || (len(s.Properties) == 0 && s.AdditionalProperties == nil) {
		return false
	}
	for _, k := range union(a, b) {
		p, child := property(path, s, k)
		c.diff(p, field+"."+k, child, a[k], b[k], b)
	}
	return true
}

// diffKeyed compares a list's entries by their names, so that moving one is no change unless the
// list's order counts.
func (c *classifier) diffKeyed(path, field string, s *clusterv1.JSONSchemaProps, was, is any) bool {
	names := listKeys[path]
	if names == nil || s.Items == nil {
		return false
	}
	a, order1, ok1 := byKey(was, names)
	b, order2, ok2 := byKey(is, names)
	if !ok1 || !ok2 {
		return false
	}
	for _, k := range union(a, b) {
		entry, _ := asObject(b[k])
		c.diff(path, field+"["+k+"]", s.Items, a[k], b[k], entry)
	}
	if slices.Contains(orderedLists, path) && !slices.Equal(common(order1, b), common(order2, a)) {
		c.changes = append(c.changes, Change{Action: actionTrust, Field: field + " order", Old: changedValue, New: changedValue})
	}
	return true
}

func asObject(v any) (map[string]any, bool) {
	m, ok := v.(map[string]any)
	return m, ok || v == nil
}

func byKey(v any, names []string) (map[string]any, []string, bool) {
	list, ok := v.([]any)
	if !ok && v != nil {
		return nil, nil, false
	}
	out := map[string]any{}
	var order []string
	for _, x := range list {
		entry, ok := x.(map[string]any)
		if !ok {
			return nil, nil, false
		}
		parts := make([]string, 0, len(names))
		for _, n := range names {
			part, _ := entry[n].(string)
			parts = append(parts, part)
		}
		key := strings.Join(parts, " ")
		if _, twice := out[key]; twice {
			return nil, nil, false
		}
		out[key], order = x, append(order, key)
	}
	return out, order, true
}

func common(order []string, other map[string]any) []string {
	return slices.DeleteFunc(slices.Clone(order), func(k string) bool { _, ok := other[k]; return !ok })
}

// sortValues puts a list whose order says nothing in one order.
func sortValues(list []any) {
	slices.SortFunc(list, func(a, b any) int {
		return strings.Compare(jsonOf(a), jsonOf(b))
	})
}

// leaf adds one field's change by its rule.
func (c *classifier) leaf(path, field string, s *clusterv1.JSONSchemaProps, was, is any, parent map[string]any) {
	r, ok := rules[path]
	if !ok {
		c.changes = append(c.changes, Change{Action: actionTrust, Field: field, Old: changedValue, New: changedValue})
		return
	}
	change := r.judge(was, is)
	change.Field = field
	change.Old, change.New = changedValue, changedValue
	if !r.hidden {
		boolean := s != nil && s.Type == "boolean"
		old, ok1 := show(was, boolean)
		now, ok2 := show(is, boolean)
		if ok1 && ok2 {
			change.Old, change.New = old, now
		}
	}
	change.Credential = r.credential != nil && is != nil && r.credential(parent, c.is)
	c.changes = append(c.changes, change)
}

// show is a value fit to show a person, or false for one that may hold a secret, as an address with
// a user or a query does, or is too long to read.
func show(v any, boolean bool) (string, bool) {
	var text string
	switch x := v.(type) {
	case nil:
		if boolean {
			return offValue, true
		}
		return noValue, true
	case bool:
		if x {
			return onValue, true
		}
		return offValue, true
	case float64:
		return strconv.FormatFloat(x, 'f', -1, 64), true
	case string:
		text = x
	case []any:
		parts := make([]string, len(x))
		for i := range x {
			switch x[i].(type) {
			case string, float64:
				parts[i] = fmt.Sprint(x[i])
			default:
				return "", false
			}
		}
		text = strings.Join(parts, ", ")
	default:
		return "", false
	}
	return text, len(text) <= longestValue && !strings.ContainsAny(text, "@?\n")
}

func union[A, B any](a map[string]A, b map[string]B) []string {
	all := map[string]bool{}
	for k := range a {
		all[k] = true
	}
	for k := range b {
		all[k] = true
	}
	return slices.Sorted(maps.Keys(all))
}
