package plugin

import "github.com/kubehenge/kubehenge/pkg/release"

// OfficialIndexURL is where the official plugin index is published, its signature at the same
// address with .sig appended. Nothing is fetched while OfficialIndexKey is empty.
const (
	OfficialIndexURL = "https://github.com/kubehenge/plugin-index/releases/latest/download/index.yaml"
	OfficialIndexKey = ""
)

// Fits reports whether the file's requires admits this Kubehenge. A build that is no release fits.
func (f *File) Fits(kubehenge string) bool {
	have, err := release.ParseVersion(kubehenge)
	if err != nil {
		return true
	}
	m := requires.FindStringSubmatch(f.Requires)
	if m == nil {
		return false
	}
	from, err := release.ParseVersion(m[1])
	if err != nil || have.Less(from) {
		return false
	}
	if m[3] == "" {
		return true
	}
	below, err := release.ParseVersion(m[3])
	return err == nil && have.Less(below)
}
