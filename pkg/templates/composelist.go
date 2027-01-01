package templates

import (
	"fmt"
	"iter"
	"path"
	"slices"
	"strings"

	"gopkg.in/yaml.v3"
)

const composeDir = "usr/share/doc/bootc-base-imagectl/manifests/"

type composeFile struct {
	Include  []any    `yaml:"include"`
	Packages []string `yaml:"packages"`
	X86      []string `yaml:"packages-x86_64"`
}

func (m *composeFile) words() iter.Seq[string] {
	return func(yield func(string) bool) {
		for _, p := range slices.Concat(m.Packages, m.X86) {
			for word := range strings.FieldsSeq(p) {
				if !yield(word) {
					return
				}
			}
		}
	}
}

func composePackages(files map[string]imageFile, root string) ([]string, error) {
	seen := map[string]bool{}
	found := map[string]bool{}
	var read func(name string) error
	read = func(name string) error {
		name = path.Clean(name)
		if seen[name] {
			return nil
		}
		seen[name] = true
		f, ok := files[composeDir+name]
		if !ok {
			return fmt.Errorf("the tools image has no manifest %s", name)
		}
		var m composeFile
		if err := yaml.Unmarshal(f.Data, &m); err != nil {
			return fmt.Errorf("reading the manifest %s: %w", name, err)
		}
		for word := range m.words() {
			found[word] = true
		}
		for _, inc := range m.Include {
			if s, ok := inc.(string); ok {
				if err := read(path.Join(path.Dir(name), s)); err != nil {
					return err
				}
			}
		}
		return nil
	}
	if err := read(root); err != nil {
		return nil, err
	}
	names := make([]string, 0, len(found))
	for n := range found {
		names = append(names, n)
	}
	slices.Sort(names)
	return names, nil
}
