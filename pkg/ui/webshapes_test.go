package ui

import (
	"io/fs"
	"os"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/kubehenge/kubehenge/pkg/assist"
)

// jsonNames are the fields a value of a type is written with.
func jsonNames(t reflect.Type) []string {
	var names []string
	for f := range t.Fields() {
		name, _, _ := strings.Cut(f.Tag.Get("json"), ",")
		switch {
		case f.Anonymous && name == "":
			names = append(names, jsonNames(f.Type)...)
		case name != "" && name != "-":
			names = append(names, name)
		}
	}
	return names
}

// The pages' types and their fixtures are typed by these interfaces, so a name the server does not
// send would pass every web test.
func TestThePagesReadOnlyWhatTheServerSends(t *testing.T) {
	t.Parallel()
	declared := regexp.MustCompile(`(?ms)^export interface (\w+) \{\n(.*?)\n\}`)
	field := regexp.MustCompile(`(?m)^ {2}(\w+)\??:`)
	sent := map[string]reflect.Type{
		"AssistantRequest": reflect.TypeFor[requestView](),
		"Preview":          reflect.TypeFor[preview](),
		"Thing":            reflect.TypeFor[previewItem](),
		"Input":            reflect.TypeFor[assist.Input](),
		"Decision":         reflect.TypeFor[decisionRequest](),
		"AssistantActions": nil,
		"Grant":            reflect.TypeFor[grantView](),
		"Assistants":       reflect.TypeFor[assistantsView](),
		"NewGrant":         reflect.TypeFor[grantRequest](),
		"ConsentRequest":   reflect.TypeFor[consentView](),
	}
	var seen []string
	for _, file := range []string{"requests-api.ts", "assistants-api.ts"} {
		text, err := fs.ReadFile(os.DirFS("../../web/src"), file)
		if err != nil {
			t.Fatal(err)
		}
		for _, found := range declared.FindAllStringSubmatch(strings.ReplaceAll(string(text), "\r\n", "\n"), -1) {
			name, body := found[1], found[2]
			seen = append(seen, name)
			of, known := sent[name]
			if !known {
				t.Errorf("%s: %s is held against no server type", file, name)
			}
			if of == nil {
				continue
			}
			names := jsonNames(of)
			for _, f := range field.FindAllStringSubmatch(body, -1) {
				if !slices.Contains(names, f[1]) {
					t.Errorf("%s reads %s.%s, which %s does not send", file, name, f[1], of)
				}
			}
		}
	}
	if len(seen) != len(sent) {
		t.Error("read", seen)
	}
}
