package appliance

import (
	"regexp"
	"strconv"
	"strings"
)

// Stage states of a run, as the interface shows them.
const (
	stageDone    = "done"
	stageRunning = "running"
	stageWaiting = "waiting"
	stageFailed  = "failed"
)

// JobStage is one named part of a run: where it stands and, for the part that changes resources,
// how many of them it has changed.
type JobStage struct {
	Name  string `json:"name"`
	State string `json:"state"`
	Done  int    `json:"done,omitempty"`
	Total int    `json:"total,omitempty"`
}

var (
	// plannedChanges is OpenTofu's summary of a plan.
	plannedChanges = regexp.MustCompile(`^Plan: (\d+) to add, (\d+) to change, (\d+) to destroy`)
	// changedResource ends the line of each resource a run has changed.
	changedResource = regexp.MustCompile(`: (?:Creation|Modifications|Destruction) complete`)
)

// stagesOf reads the stages of an apply or a removal off the whole log, so that the interface shows
// named steps and a count rather than the last line of OpenTofu's. Other runs have none.
func stagesOf(kind, state string, log []string) []JobStage {
	changing, begins := "Apply", "Applying the management cluster"
	switch kind {
	case "apply":
	case "remove":
		changing, begins = "Remove", "Destroying the management cluster"
	default:
		return nil
	}
	var prepared, planned, applied bool
	var total, done int
	for _, line := range log {
		switch {
		case line == begins:
			prepared = true
		case planned && strings.HasPrefix(line, "Apply complete!") || strings.HasPrefix(line, "Destroy complete!"):
			applied = true
		case !planned:
			if m := plannedChanges.FindStringSubmatch(line); m != nil {
				planned = true
				for _, n := range m[1:] {
					c, _ := strconv.Atoi(n)
					total += c
				}
			}
		case changedResource.MatchString(line):
			done++
		}
	}
	stages := []JobStage{
		{Name: "Prepare", State: stageWaiting},
		{Name: "Plan", State: stageWaiting},
		{Name: changing, State: stageWaiting, Total: total},
	}
	reached := []bool{prepared, planned, applied}
	if kind == "apply" {
		stages = append(stages, JobStage{Name: "Finish", State: stageWaiting})
		reached = append(reached, state == "succeeded")
	}
	// The stage under way is the first one not yet reached. A run that ended in failure leaves it
	// failed, and one that succeeded has reached them all.
	for i := range stages {
		switch {
		case reached[i] || state == "succeeded":
			stages[i].State = stageDone
		case i == 0 || stages[i-1].State == stageDone:
			stages[i].State = stageRunning
			if state == "failed" {
				stages[i].State = stageFailed
			}
		}
	}
	if stages[2].State != stageWaiting {
		stages[2].Done = min(done, total)
	}
	return stages
}
