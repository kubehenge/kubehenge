package appliance

import (
	"regexp"
	"slices"
	"strconv"
	"strings"
)

const (
	stageDone    = "done"
	stageRunning = "running"
	stageWaiting = "waiting"
	stageFailed  = "failed"
)

type JobStage struct {
	Name  string `json:"name"`
	State string `json:"state"`
	Done  int    `json:"done,omitempty"`
	Total int    `json:"total,omitempty"`
	// What OpenTofu waits for and since how long, such as "cert-manager 1m0s".
	Awaits string `json:"awaits,omitempty"`
}

var (
	plannedChanges  = regexp.MustCompile(`^Plan: (\d+) to add, (\d+) to change, (\d+) to destroy`)
	changedResource = regexp.MustCompile(`: (?:Creation|Modifications|Destruction) complete`)
	stillWaiting    = regexp.MustCompile(`^(.+?): Still \w+\.{3} \[(?:.*, )?(\S+) elapsed\]$`)
)

var awaitedResources = []struct{ address, name string }{
	{"proxmox_download_file.talos", "Talos image"},
	{"proxmox_virtual_environment_vm.node", "management VM"},
	{"talos_machine.this", "Talos"},
	{"talos_cluster.this", "Kubernetes"},
	{"talos_cluster_health.", "cluster health"},
	{"helm_release.cert_manager", "cert-manager"},
	{"helm_release.cluster_api_operator", "Cluster API operator"},
	{"helm_release.cluster_api_providers", "Cluster API providers"},
	{"helm_release.kubehenge", "Kubehenge"},
}

var templateParts = []struct{ name, begins string }{
	{"Fetch image", "downloading "},
	{"Create VM", "creating VM "},
	{"Install", "VM "},
	{"Finish", ""},
}

func templateStages(state string, log []string) []JobStage {
	reached := make([]bool, len(templateParts))
	for _, line := range log {
		for i, p := range templateParts[:3] {
			if p.begins != "" && strings.HasPrefix(line, p.begins) && (i < 2 || strings.Contains(line, "is building the node")) {
				reached[i] = true
			}
		}
	}
	reached[3] = state == StateSucceeded
	stages := make([]JobStage, len(templateParts))
	last := -1
	for i, r := range reached {
		if r {
			last = i
		}
	}
	for i, p := range templateParts {
		stages[i] = JobStage{Name: p.name, State: stageWaiting}
		switch {
		case state == StateSucceeded || i < last:
			stages[i].State = stageDone
		case i == max(last, 0):
			stages[i].State = stageRunning
			if state == StateFailed {
				stages[i].State = stageFailed
			}
		}
	}
	return stages
}

type runProgress struct {
	prepared, planned, applied bool
	total, done                int
	waitsFor, waited           string
}

func (p *runProgress) noteWait(line string) {
	if m := stillWaiting.FindStringSubmatch(line); m != nil {
		p.waitsFor, p.waited = m[1], m[2]
	} else if p.waitsFor != "" && strings.HasPrefix(line, p.waitsFor+": ") {
		p.waitsFor = ""
	}
}

func (p *runProgress) awaits() string {
	for _, r := range awaitedResources {
		if strings.Contains(p.waitsFor, r.address) {
			return r.name + " " + p.waited
		}
	}
	return ""
}

func scanRun(begins string, log []string) runProgress {
	var p runProgress
	for _, line := range log {
		p.noteWait(line)
		switch {
		case line == begins:
			p.prepared = true
		// A targeted run before the real one, with a plan of its own, is preparation.
		case !p.prepared:
		case p.planned && strings.HasPrefix(line, "Apply complete!") || strings.HasPrefix(line, "Destroy complete!"):
			p.applied = true
		case !p.planned:
			p.notePlan(line)
		case changedResource.MatchString(line):
			p.done++
		}
	}
	return p
}

func (p *runProgress) notePlan(line string) {
	m := plannedChanges.FindStringSubmatch(line)
	if m == nil {
		return
	}
	p.planned = true
	for _, n := range m[1:] {
		c, _ := strconv.Atoi(n)
		p.total += c
	}
}

func markStages(stages []JobStage, reached []bool, state string) {
	next := true
	for i := range stages {
		switch {
		case reached[i] || state == StateSucceeded:
			stages[i].State = stageDone
		case next:
			stages[i].State = stageRunning
			if state == StateFailed {
				stages[i].State = stageFailed
			}
		}
		next = stages[i].State == stageDone
	}
}

func locationStages(state string, log []string) []JobStage {
	removing := slices.Contains(log, "Removing the accounts")
	forgetting := slices.Contains(log, locationForgettingLine)
	changing := "Make accounts"
	switch {
	case removing:
		changing = "Remove accounts"
	case forgetting:
		changing = "Forget"
	}
	stages := []JobStage{{Name: "Prepare", State: stageWaiting}, {Name: changing, State: stageWaiting}, {Name: "Check", State: stageWaiting}}
	reached := []bool{
		slices.Contains(log, "Making the accounts") || removing || forgetting || slices.Contains(log, locationWritingLine),
		slices.Contains(log, locationWritingLine), state == StateSucceeded,
	}
	markStages(stages, reached, state)
	return stages
}

func stagesOf(kind, state string, log []string) []JobStage {
	switch kind {
	case "template":
		return templateStages(state, log)
	case "location":
		return locationStages(state, log)
	}
	changing, begins := "Apply", "Applying the management cluster"
	switch kind {
	case "apply":
	case "remove":
		changing, begins = "Remove", "Destroying the management cluster"
	default:
		return nil
	}
	p := scanRun(begins, log)
	stages := []JobStage{
		{Name: "Prepare", State: stageWaiting},
		{Name: "Plan", State: stageWaiting},
		{Name: changing, State: stageWaiting, Total: p.total},
	}
	reached := []bool{p.prepared, p.planned, p.applied}
	if kind == "apply" {
		stages = append(stages, JobStage{Name: "Finish", State: stageWaiting})
		reached = append(reached, state == StateSucceeded)
	}
	markStages(stages, reached, state)
	if stages[2].State != stageWaiting {
		stages[2].Done = min(p.done, p.total)
	}
	if stages[2].State == stageRunning {
		stages[2].Awaits = p.awaits()
	}
	return stages
}
