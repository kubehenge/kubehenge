package plugin

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"reflect"
	"strings"
	"time"

	"gopkg.in/yaml.v3"
)

const (
	maxFile  = 1 << 20
	maxIndex = 8 << 20
	// What aliases and nesting may make of a file, in times its size limit.
	expansion = 4
	maxPath   = 200
	mebiShift = 20
)

type header struct {
	APIVersion string `yaml:"apiVersion"`
	Kind       string `yaml:"kind"`
	Requires   any    `yaml:"requires"`
}

func decode(raw []byte, kind string, out any) []Fault {
	limit := maxFile
	if kind == indexKind {
		limit = maxIndex
	}
	if len(raw) > limit {
		return []Fault{{Message: fmt.Sprintf("the file is larger than %d MiB", limit>>mebiShift)}}
	}
	d := yaml.NewDecoder(bytes.NewReader(raw))
	var doc yaml.Node
	if err := d.Decode(&doc); errors.Is(err, io.EOF) {
		return []Fault{{Message: "the file is empty"}}
	} else if err != nil {
		return []Fault{{Message: "the file is not YAML: " + oneLine(err)}}
	}
	if err := d.Decode(new(yaml.Node)); !errors.Is(err, io.EOF) {
		return []Fault{{Message: "the file must hold one YAML document"}}
	}
	left := expansion * limit
	if !fits(&doc, 0, &left) {
		return []Fault{{Message: "the file grows too large through its aliases or nesting: repeat less with * and nest less"}}
	}
	var h header
	if err := doc.Decode(&h); err != nil {
		return []Fault{{Message: "the file must be a map of fields: " + oneLine(err)}}
	}
	// The version comes first: a newer format has fields this one would call unknown.
	if h.APIVersion != APIVersion {
		return []Fault{{"apiVersion", fmt.Sprintf("%q is not a format this Kubehenge reads, which is %s", h.APIVersion, APIVersion)}}
	}
	if h.Kind != kind {
		return []Fault{{"kind", fmt.Sprintf("must be %s, not %q", kind, h.Kind)}}
	}
	// An index may carry fields of a newer Kubehenge, which must not stop every plugin.
	if kind != indexKind {
		if faults := shape(doc.Content[0], reflect.TypeOf(out), ""); len(faults) > 0 {
			keepRequires(out, h.Requires)
			return faults
		}
	}
	if err := doc.Decode(out); err != nil {
		return []Fault{{Message: "the file cannot be read: " + oneLine(err)}}
	}
	return nil
}

// keepRequires lets a file of a newer format still say which Kubehenge it is for.
func keepRequires(out, requires any) {
	f, file := out.(*File)
	if r, ok := requires.(string); file && ok && isRange(r) {
		f.Requires = r
	}
}

func oneLine(err error) string { return strings.Join(strings.Fields(err.Error()), " ") }

// fits follows every alias and stops once the budget is spent, which also ends a cycle.
func fits(n *yaml.Node, depth int, left *int) bool {
	if n.Kind == yaml.AliasNode {
		n = n.Alias
	}
	*left -= len(n.Value) + depth + 1
	if *left < 0 {
		return false
	}
	for _, below := range n.Content {
		if !fits(below, depth+1, left) {
			return false
		}
	}
	return true
}

func clip(path string) string {
	if len(path) <= maxPath {
		return path
	}
	return strings.ToValidUTF8(path[:maxPath], "") + "..."
}

func shape(n *yaml.Node, t reflect.Type, path string) []Fault {
	for t.Kind() == reflect.Pointer {
		t = t.Elem()
	}
	if n.Kind == yaml.AliasNode {
		n = n.Alias
	}
	if n.ShortTag() == "!!null" || t.Kind() == reflect.Interface {
		return nil
	}
	wrong := func(want string) []Fault {
		return []Fault{{path, fmt.Sprintf("must be %s, at line %d", want, n.Line)}}
	}
	switch {
	case t == reflect.TypeFor[time.Time]():
		if n.Kind != yaml.ScalarNode {
			return wrong("a time")
		}
	case t.Kind() == reflect.Struct, t.Kind() == reflect.Map:
		if n.Kind != yaml.MappingNode {
			return wrong("a map")
		}
		return mapShape(n, t, path)
	case t.Kind() == reflect.Slice:
		if n.Kind != yaml.SequenceNode {
			return wrong("a list")
		}
		var faults []Fault
		for i, item := range n.Content {
			faults = append(faults, shape(item, t.Elem(), fmt.Sprintf("%s[%d]", path, i))...)
		}
		return faults
	case t.Kind() == reflect.String:
		if n.Kind != yaml.ScalarNode {
			return wrong("text")
		}
	case n.Kind != yaml.ScalarNode || n.ShortTag() != "!!int":
		return wrong("a whole number")
	}
	return nil
}

func mapShape(n *yaml.Node, t reflect.Type, path string) []Fault {
	fields := map[string]reflect.Type{}
	if t.Kind() == reflect.Struct {
		for f := range t.Fields() {
			name, _, _ := strings.Cut(f.Tag.Get("yaml"), ",")
			fields[name] = f.Type
		}
	}
	var faults []Fault
	for i := 0; i+1 < len(n.Content); i += 2 {
		key := n.Content[i]
		at := key.Value
		if path != "" {
			at = path + "." + key.Value
		}
		at = clip(at)
		var want reflect.Type
		if t.Kind() == reflect.Map {
			want = t.Elem()
		} else if want = fields[key.Value]; want == nil {
			faults = append(faults, Fault{at, fmt.Sprintf("unknown field, at line %d", key.Line)})
			continue
		}
		faults = append(faults, shape(n.Content[i+1], want, at)...)
	}
	return faults
}
