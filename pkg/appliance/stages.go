package appliance

import (
	"regexp"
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
}

var (
	plannedChanges  = regexp.MustCompile(`^Plan: (\d+) to add, (\d+) to change, (\d+) to destroy`)
	changedResource = regexp.MustCompile(`: (?:Creation|Modifications|Destruction) complete`)
)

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
}

func scanRun(begins string, log []string) runProgress {
	var p runProgress
	for _, line := range log {
		switch {
		case line == begins:
			p.prepared = true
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
	for i := range stages {
		switch {
		case reached[i] || state == StateSucceeded:
			stages[i].State = stageDone
		case i == 0 || stages[i-1].State == stageDone:
			stages[i].State = stageRunning
			if state == StateFailed {
				stages[i].State = stageFailed
			}
		}
	}
}

func stagesOf(kind, state string, log []string) []JobStage {
	if kind == "template" {
		return templateStages(state, log)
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
	return stages
}
