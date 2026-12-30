package appliance

import (
	"bytes"
	"cmp"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
)

const NetworkFile = "network"

var cardKey = regexp.MustCompile(`^net(\d+)$`)

func NetworkCards(config map[string]string) []byte {
	type card struct {
		n    int
		line string
	}
	var cards []card
	for key, value := range config {
		m := cardKey.FindStringSubmatch(key)
		value = strings.TrimSpace(value)
		if m == nil || value == "" || strings.ContainsAny(value, "\r\n") {
			continue
		}
		n, err := strconv.Atoi(m[1])
		if err != nil {
			continue
		}
		cards = append(cards, card{n, key + ": " + value + "\n"})
	}
	slices.SortFunc(cards, func(a, b card) int { return cmp.Compare(a.n, b.n) })
	var out []byte
	for _, c := range cards {
		out = append(out, c.line...)
	}
	return out
}

func (a *Appliance) RecordNetwork(config map[string]string) error {
	cards := NetworkCards(config)
	if len(cards) == 0 {
		return nil
	}
	path := filepath.Join(a.Dir, NetworkFile)
	if held, err := os.ReadFile(path); err == nil && bytes.Equal(held, cards) { //nolint:gosec // the appliance's own file
		return nil
	}
	return WriteFileAtomic(path, cards)
}

func (a *Appliance) segments() (map[string]string, error) {
	data, err := os.ReadFile(filepath.Join(a.Dir, NetworkFile))
	if errors.Is(err, fs.ErrNotExist) {
		return map[string]string{}, nil
	}
	if err != nil {
		return nil, fmt.Errorf("reading the appliance's network: %w", err)
	}
	segments := map[string]string{}
	for line := range strings.Lines(string(data)) {
		if name, segment := cardSegment(line); name != "" {
			segments[name] = segment
		}
	}
	return segments, nil
}

func cardSegment(line string) (string, string) {
	_, value, ok := strings.Cut(strings.TrimSpace(line), ": ")
	if !ok {
		return "", ""
	}
	var name, bridge string
	vlan := 0
	var err error
	for part := range strings.SplitSeq(value, ",") {
		if v, ok := strings.CutPrefix(part, "name="); ok {
			name = v
		} else if v, ok := strings.CutPrefix(part, "bridge="); ok {
			bridge = v
		} else if v, ok := strings.CutPrefix(part, "tag="); ok {
			if vlan, err = strconv.Atoi(v); err != nil {
				return "", ""
			}
		}
	}
	if name == "" || bridge == "" {
		return "", ""
	}
	return name, fmt.Sprintf("%s/%d", bridge, vlan)
}
