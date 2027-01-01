package templates

import (
	"fmt"
	"strconv"
	"strings"
	"unicode"
)

const (
	factsMarker    = "kubehenge-build:"
	hardwareMarker = "kubehenge-hardware:"
)

const factsCommand = `uname -r && rpm -qa --qf '%{NAME}-%{VERSION}-%{RELEASE}.%{ARCH}\n' | LC_ALL=C sort | sha256sum | cut -d' ' -f1`

type BuildFacts struct {
	Kernel, Packages string
}

func parseFactsOutput(out string) (BuildFacts, error) {
	lines := strings.Fields(out)
	if len(lines) != 2 || len(lines[1]) != 64 {
		return BuildFacts{}, fmt.Errorf("the build's kernel and package hash: expected two values, got %q", strings.TrimSpace(out))
	}
	return BuildFacts{Kernel: lines[0], Packages: lines[1]}, nil
}

func Notes(text string, hw Hardware, facts *BuildFacts) string {
	notes := fmt.Sprintf("%s\n%s %s", text, hardwareMarker, hw)
	if facts != nil {
		notes += fmt.Sprintf("\n%s kernel=%s packages=%s", factsMarker, facts.Kernel, facts.Packages)
	}
	return notes
}

func HardwareOfNotes(description string) (Hardware, bool) {
	for line := range strings.Lines(description) {
		if rest, ok := strings.CutPrefix(strings.TrimSpace(line), hardwareMarker); ok {
			if rest = strings.TrimSpace(rest); rest != "" {
				return parseHardware(rest), true
			}
		}
	}
	return Hardware{}, false
}

func ParseBuildFacts(description string) (BuildFacts, bool) {
	for line := range strings.Lines(description) {
		rest, ok := strings.CutPrefix(strings.TrimSpace(line), factsMarker)
		if !ok {
			continue
		}
		var f BuildFacts
		for field := range strings.FieldsSeq(rest) {
			if v, ok := strings.CutPrefix(field, "kernel="); ok {
				f.Kernel = v
			}
			if v, ok := strings.CutPrefix(field, "packages="); ok {
				f.Packages = v
			}
		}
		return f, f.Kernel != ""
	}
	return BuildFacts{}, false
}

func (f BuildFacts) OlderThan(previous BuildFacts) bool {
	return CompareKernels(f.Kernel, previous.Kernel) < 0
}

func OlderBuilds(facts []*BuildFacts) []bool {
	older := make([]bool, len(facts))
	var baseline *BuildFacts
	for i, f := range facts {
		switch {
		case f == nil:
		case baseline != nil && f.OlderThan(*baseline):
			older[i] = true
		default:
			baseline = f
		}
	}
	return older
}

func CompareKernels(a, b string) int {
	for a != "" || b != "" {
		a, b = strings.TrimLeftFunc(a, isSeparator), strings.TrimLeftFunc(b, isSeparator)
		if a == "" || b == "" {
			break
		}
		numeric := unicode.IsDigit(rune(a[0]))
		var segA, segB string
		segA, a = takeSegment(a, numeric)
		segB, b = takeSegment(b, numeric)
		if segB == "" {
			if numeric {
				return 1
			}
			return -1
		}
		if numeric {
			if c := compareNumbers(segA, segB); c != 0 {
				return c
			}
		} else if c := strings.Compare(segA, segB); c != 0 {
			return c
		}
	}
	switch {
	case a == "" && b == "":
		return 0
	case a == "":
		return -1
	}
	return 1
}

func isSeparator(r rune) bool { return !unicode.IsDigit(r) && !unicode.IsLetter(r) }

func takeSegment(s string, numeric bool) (string, string) {
	end := 0
	for end < len(s) && ((numeric && unicode.IsDigit(rune(s[end]))) || (!numeric && unicode.IsLetter(rune(s[end])))) {
		end++
	}
	return s[:end], s[end:]
}

func compareNumbers(a, b string) int {
	x, errA := strconv.ParseUint(a, 10, 64)
	y, errB := strconv.ParseUint(b, 10, 64)
	if errA != nil || errB != nil {
		a, b = strings.TrimLeft(a, "0"), strings.TrimLeft(b, "0")
		if len(a) != len(b) {
			return len(a) - len(b)
		}
		return strings.Compare(a, b)
	}
	switch {
	case x < y:
		return -1
	case x > y:
		return 1
	}
	return 0
}
