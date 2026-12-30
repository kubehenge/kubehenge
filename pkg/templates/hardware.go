package templates

import (
	"fmt"
	"regexp"
	"strings"
)

type Hardware struct {
	CPUType  string
	SSD      bool
	Discard  bool
	IOThread bool
	NUMA     bool
}

type HardwareChoice struct {
	CPUType                      string
	SSD, Discard, IOThread, NUMA *bool
}

func DefaultHardware(cpuType string) Hardware {
	return Hardware{CPUType: cpuType, SSD: true, Discard: true}
}

const NUMAMinCores = 2

const (
	ssdWord      = "ssd"
	discardWord  = "discard"
	ioThreadWord = "iothread"
	numaWord     = "numa"
)

type hardwareOption struct {
	word string
	on   bool
}

func (h Hardware) String() string {
	parts := []string{}
	if h.CPUType != "" {
		parts = append(parts, h.CPUType)
	}
	for _, o := range h.options() {
		if o.on {
			parts = append(parts, o.word)
		}
	}
	return strings.Join(parts, ",")
}

func parseHardware(s string) Hardware {
	var h Hardware
	for part := range strings.SplitSeq(s, ",") {
		switch part {
		case ssdWord:
			h.SSD = true
		case discardWord:
			h.Discard = true
		case ioThreadWord:
			h.IOThread = true
		case numaWord:
			h.NUMA = true
		default:
			h.CPUType = part
		}
	}
	return h
}

func (h Hardware) Describe() string {
	parts := []string{}
	if h.CPUType != "" {
		parts = append(parts, h.CPUType)
	}
	for _, o := range []struct {
		name string
		on   bool
	}{{"SSD", h.SSD}, {"discard", h.Discard}, {"IO thread", h.IOThread}, {"NUMA", h.NUMA}} {
		if o.on {
			parts = append(parts, o.name)
		}
	}
	return strings.Join(parts, ", ")
}

func (h Hardware) options() []hardwareOption {
	return []hardwareOption{{ssdWord, h.SSD}, {discardWord, h.Discard}, {ioThreadWord, h.IOThread}, {numaWord, h.NUMA}}
}

func (h Hardware) diskOptions() string {
	var s string
	if h.Discard {
		s += ",discard=on"
	}
	if h.SSD {
		s += ",ssd=1"
	}
	if h.IOThread {
		s += ",iothread=1"
	}
	return s
}

func (h Hardware) controller() string {
	if h.IOThread {
		return "virtio-scsi-single"
	}
	return "virtio-scsi-pci"
}

const (
	level1 = iota + 1
	level2
	level3
	level4
)

var cpuModels = map[string]int{
	"x86-64-v2": level2, "x86-64-v2-AES": level2, "x86-64-v3": level3, "x86-64-v4": level4,
	"host": level1, "max": level1, "kvm32": level1, "kvm64": level1, "qemu32": level1, "qemu64": level1,
	"486": level1, "pentium": level1, "pentium2": level1, "pentium3": level1, "coreduo": level1, "core2duo": level1, "Conroe": level1, "Penryn": level1,
	"Nehalem": level2, "Westmere": level2, "SandyBridge": level2, "IvyBridge": level2,
	"Haswell": level3, "Broadwell": level3, "Skylake-Client": level3,
	"Skylake-Server": level4, "Cascadelake-Server": level4, "Cooperlake": level4, "KnightsMill": level4,
	"Icelake-Client": level4, "Icelake-Server": level4, "SapphireRapids": level4, "GraniteRapids": level4,
	"SierraForest": level3, "ClearwaterForest": level3,
	"athlon": level1, "phenom": level1, "Opteron_G1": level1, "Opteron_G2": level1, "Opteron_G3": level1, "Opteron_G4": level2, "Opteron_G5": level2,
	"EPYC": level3, "EPYC-Rome": level3, "EPYC-Milan": level3, "EPYC-Genoa": level4, "EPYC-Turin": level4,
}

var cpuModelSuffix = regexp.MustCompile(`(?i)(-ibrs|-ibpb|-notsx|-v\d+)+$`)

var customCPUType = regexp.MustCompile(`^custom-[a-z0-9][a-z0-9_.-]*$`)

func baseCPUModel(cpuType string) (string, bool) {
	for model := range cpuModels {
		if strings.EqualFold(model, cpuType) {
			return model, true
		}
	}
	trimmed := cpuModelSuffix.ReplaceAllString(cpuType, "")
	for model := range cpuModels {
		if strings.EqualFold(model, trimmed) && trimmed != cpuType {
			return model, true
		}
	}
	return "", false
}

func canonicalCPUType(lower string) string {
	for model := range cpuModels {
		if strings.EqualFold(model, lower) {
			return model
		}
	}
	base, ok := baseCPUModel(lower)
	if !ok {
		return lower
	}
	suffix := lower[len(base):]
	return base + canonicalSuffix(suffix)
}

func canonicalSuffix(lower string) string {
	r := strings.NewReplacer("-ibrs", "-IBRS", "-ibpb", "-IBPB", "-notsx", "-noTSX")
	return r.Replace(lower)
}

func ValidateCPUType(cpuType string) error {
	if cpuType == "" || customCPUType.MatchString(cpuType) {
		return nil
	}
	if _, ok := baseCPUModel(cpuType); ok && canonicalCPUType(strings.ToLower(cpuType)) == cpuType {
		return nil
	}
	return fmt.Errorf("the CPU type %q is not one Proxmox VE offers. Use host, an x86-64-v2-AES style level, a model such as Haswell, or custom- and a lower case name", cpuType)
}

func CPUTypeLevel(cpuType string) int {
	if base, ok := baseCPUModel(cpuType); ok {
		return cpuModels[base]
	}
	return 1
}
