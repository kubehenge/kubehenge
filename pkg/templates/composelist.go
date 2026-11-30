package templates

import (
	"fmt"
	"path"
	"slices"
	"strings"

	"gopkg.in/yaml.v3"
)

// composeDir is where the bootc tools image keeps the manifests bootc-base-imagectl composes from.
const composeDir = "usr/share/doc/bootc-base-imagectl/manifests/"

// composePackages lists the packages the manifest at root asks for, with the manifests it includes
// as the tools image holds them in files, sorted. Excluded packages stay in the list: the build's
// medium carries a package a manifest drops, which costs a little space and no correctness.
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
		var m struct {
			Include  []any    `yaml:"include"`
			Packages []string `yaml:"packages"`
			X86      []string `yaml:"packages-x86_64"`
		}
		if err := yaml.Unmarshal(f.Data, &m); err != nil {
			return fmt.Errorf("reading the manifest %s: %w", name, err)
		}
		for _, p := range slices.Concat(m.Packages, m.X86) {
			for _, word := range strings.Fields(p) {
				found[word] = true
			}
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
