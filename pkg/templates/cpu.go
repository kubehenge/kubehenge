package templates

import (
	"fmt"
	"slices"
	"strings"
)

var cpuLevelFlags = [...][]string{
	2: {"cx16", "lahf_lm", "popcnt", "sse4_1", "sse4_2", "ssse3"},
	3: {"avx", "avx2", "bmi1", "bmi2", "f16c", "fma", "abm", "movbe", "xsave"},
	4: {"avx512f", "avx512bw", "avx512cd", "avx512dq", "avx512vl"},
}

func CPULevelOf(flags string) int {
	have := strings.Fields(flags)
	level := 1
	for l := 2; l < len(cpuLevelFlags); l++ {
		if !allIn(cpuLevelFlags[l], have) {
			break
		}
		level = l
	}
	return level
}

func allIn(want, have []string) bool {
	for _, f := range want {
		if !slices.Contains(have, f) {
			return false
		}
	}
	return true
}

func CPULevel(o NodeOS) int {
	_, r, err := ReleaseOf(o)
	if err != nil {
		return 1
	}
	return x86LevelOf(CPUTypeOf(&r))
}

func TalosCPULevel() int {
	return x86LevelOf(DefaultCPUType)
}

func SettingLevel(setting string) (int, bool) {
	model := SettingModel(setting)
	if model == "" || model == "host" || strings.HasPrefix(model, "custom-") {
		return 0, false
	}
	return CPUTypeLevel(model), true
}

func SettingModel(setting string) string {
	model, _, _ := strings.Cut(strings.TrimPrefix(setting, "cputype="), ",")
	return model
}

func x86LevelOf(cpuType string) int {
	for l := len(cpuLevelFlags) - 1; l >= 2; l-- {
		model := fmt.Sprintf("x86-64-v%d", l)
		if cpuType == model || strings.HasPrefix(cpuType, model+"-") {
			return l
		}
	}
	return 1
}
