package assist

import (
	"encoding/json"
	"maps"
	"reflect"
	"regexp"
	"slices"
	"strconv"
	"strings"

	apiextensionsv1 "k8s.io/apiextensions-apiserver/pkg/apis/apiextensions/v1"
	clusterv1 "sigs.k8s.io/cluster-api/api/core/v1beta2"

	"github.com/kubehenge/kubehenge/pkg/provisioner"
	"github.com/kubehenge/kubehenge/pkg/redact"
)

type Change struct {
	Action     string
	Field      string
	Old        string
	New        string
	Lost       bool
	Weaker     bool
	Credential bool
}

const (
	changedValue        = "changed"
	noValue             = "none"
	onValue             = "on"
	offValue            = "off"
	longestValue        = 100
	createdByAnnotation = "kubehenge.dev/created-by"
)

var login = regexp.MustCompile(`^([A-Za-z][\w+.-]*://)\S*@|^[^/\s@]+:\S*@|(://)\S*@`)

var queried = regexp.MustCompile(`://\S*[?#]`)

func Classify(before, after *clusterv1.Cluster, class *clusterv1.ClusterClass, mirrors ...provisioner.RegistryMirror) []Change {
	if class == nil {
		return append(Classify(before, after, &clusterv1.ClusterClass{}, mirrors...),
			Change{Action: ActionTrust, Field: "class", Old: changedValue, New: changedValue})
	}
	if before == nil {
		return created(after, class, mirrors)
	}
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

func created(after *clusterv1.Cluster, class *clusterv1.ClusterClass, mirrors []provisioner.RegistryMirror) []Change {
	out := []Change{{Action: ActionCreate, Field: "cluster", Old: noValue, New: after.Name}}
	for _, change := range Classify(baseline(after, class, mirrors), after, class) {
		if change.Action == ActionTrust || change.Lost {
			if change.Action == ActionLossy {
				change.Action, change.Lost = ActionCreate, false
			}
			change.Credential = false
			out = append(out, change)
		}
	}
	return out
}

func baseline(after *clusterv1.Cluster, class *clusterv1.ClusterClass, mirrors []provisioner.RegistryMirror) *clusterv1.Cluster {
	b := &clusterv1.Cluster{}
	b.Spec.Topology.ClassRef = after.Spec.Topology.ClassRef
	b.Annotations = map[string]string{}
	for _, key := range []string{createdByAnnotation, provisioner.CreateRequestKey} {
		if value, ok := after.Annotations[key]; ok {
			b.Annotations[key] = value
		}
	}
	for _, v := range after.Spec.Topology.Variables {
		if value, ok := given(v, class, mirrors); ok {
			b.Spec.Topology.Variables = append(b.Spec.Topology.Variables,
				clusterv1.ClusterVariable{Name: v.Name, Value: apiextensionsv1.JSON{Raw: []byte(jsonOf(value))}})
		}
	}
	return b
}

func given(v clusterv1.ClusterVariable, class *clusterv1.ClusterClass, mirrors []provisioner.RegistryMirror) (any, bool) {
	value := decode(v.Value.Raw)
	switch v.Name {
	case "network":
		for i := range class.Spec.Variables {
			if s := &class.Spec.Variables[i]; s.Name == v.Name {
				return known(&s.Schema.OpenAPIV3Schema, value), true
			}
		}
	case "backups", "etcdSnapshots":
		m, ok := value.(map[string]any)
		targets, err := provisioner.BackupTargets(class)
		offered := func(key string) bool {
			// the services cluster's store is a target no class lists
			return v.Name == "backups" && m[key] == provisioner.ServicesTargetName ||
				slices.ContainsFunc(targets, func(t provisioner.BackupTarget) bool { return t.Name != "" && m[key] == t.Name })
		}
		if ok && err == nil && offered("target") {
			out := map[string]any{"target": m["target"]}
			if offered("secondTarget") {
				out["secondTarget"] = m["secondTarget"]
			}
			return out, true
		}
	case registryMirrorsVariable:
		return value, len(mirrors) > 0 && reflect.DeepEqual(value, decode([]byte(jsonOf(mirrors))))
	}
	return nil, false
}

func known(s *clusterv1.JSONSchemaProps, value any) any {
	m, ok := value.(map[string]any)
	if !ok || len(s.Properties) == 0 {
		return value
	}
	out := map[string]any{}
	for k, x := range m {
		if p, ok := s.Properties[k]; ok {
			out[k] = known(&p, x)
		}
	}
	return out
}

type classifier struct {
	before, after *clusterv1.Cluster
	class         *clusterv1.ClusterClass
	schemas       map[string]*clusterv1.JSONSchemaProps
	was, is       map[string]any
	changes       []Change
}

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

var impliedDefaults = map[string]any{"monitoring.alertReceivers.requireTLS": true}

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
	on, boolean := value.(bool)
	switch {
	case len(s.Properties) > 0 || s.AdditionalProperties != nil:
		return fillObject(path, s, value)
	case s.Items != nil:
		return fillList(path, s.Items, value, def)
	case boolean && !on && !as[bool](def), value == "" && (def == nil || def == ""):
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

func property(path string, s *clusterv1.JSONSchemaProps, key string) (string, *clusterv1.JSONSchemaProps) {
	if p, ok := s.Properties[key]; ok {
		return path + "." + key, &p
	}
	if s.AdditionalProperties != nil {
		return path + ".*", s.AdditionalProperties
	}
	return path + "." + key, nil
}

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
	for i, k := range union(a, b) {
		entry, _ := asObject(b[k])
		name := k
		if text, ok := showText(k); !ok || text != k {
			name = "#" + strconv.Itoa(i+1)
		}
		c.diff(path, field+"["+name+"]", s.Items, a[k], b[k], entry)
	}
	if slices.Contains(orderedLists, path) && !slices.Equal(common(order1, b), common(order2, a)) {
		c.changes = append(c.changes, Change{Action: ActionTrust, Field: field + " order", Old: changedValue, New: changedValue})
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
			parts = append(parts, as[string](entry[n]))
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

func sortValues(list []any) {
	slices.SortFunc(list, func(a, b any) int {
		return strings.Compare(jsonOf(a), jsonOf(b))
	})
}

func (c *classifier) leaf(path, field string, s *clusterv1.JSONSchemaProps, was, is any, parent map[string]any) {
	r, ok := rules[path]
	if path == "namespaceLabels.*" && !strings.HasPrefix(field, "namespaceLabels.pod-security.kubernetes.io/") {
		r = setting
	}
	if !ok || !fits(s, was) || !fits(s, is) {
		c.changes = append(c.changes, Change{Action: ActionTrust, Field: field, Old: changedValue, New: changedValue})
		return
	}
	change := r.judge(was, is)
	change.Field = field
	change.Old, change.New = changedValue, changedValue
	if !r.hidden {
		unset := noValue
		if s != nil && s.Type == "boolean" {
			unset = offValue
		}
		old, ok1 := show(was, unset)
		now, ok2 := show(is, unset)
		if ok1 && ok2 {
			change.Old, change.New = old, now
		}
	}
	change.Credential = r.credential != nil && is != nil && introduces(was, is) && r.credential(parent, c.is)
	c.changes = append(c.changes, change)
}

func fits(s *clusterv1.JSONSchemaProps, value any) bool {
	if s == nil || value == nil {
		return true
	}
	ok := true
	switch s.Type {
	case "string":
		_, ok = value.(string)
	case "integer", "number":
		_, ok = value.(float64)
	case "boolean":
		_, ok = value.(bool)
	case "array":
		_, ok = value.([]any)
	case "object":
		_, ok = value.(map[string]any)
	}
	return ok
}

func introduces(was, is any) bool {
	_, list := is.([]any)
	return !list || added(was, is)
}

func show(v any, unset string) (string, bool) {
	switch x := v.(type) {
	case nil:
		return unset, true
	case bool:
		if x {
			return onValue, true
		}
		return offValue, true
	case float64:
		return strconv.FormatFloat(x, 'f', -1, 64), true
	case string:
		return showText(x)
	case []any:
		parts := make([]string, len(x))
		for i, part := range x {
			if entry, isObject := part.(map[string]any); isObject {
				part = jsonOf(entry)
			}
			text, ok := show(part, noValue)
			if !ok {
				return "", false
			}
			parts[i] = text
		}
		return strings.Join(parts, ", "), true
	}
	return "", false
}

func showText(text string) (string, bool) {
	out := login.ReplaceAllString(text, "${1}${2}"+changedValue+"@")
	bare := login.ReplaceAllString(text, "${1}${2}")
	ok := len(out) <= longestValue && !strings.Contains(out, "\n") && !queried.MatchString(out) && redact.Text(bare) == bare
	return out, ok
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
