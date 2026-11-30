package ui

import (
	"testing"
	"time"

	"github.com/kubehenge/kubehenge/pkg/appliance"
)

func TestJobRunCarriesTheStagesAsSteps(t *testing.T) {
	t.Parallel()
	j := &appliance.JobView{
		Kind: "apply", State: runRunning, Started: time.Now(), Log: []string{"last line"},
		Stages: []appliance.JobStage{
			{Name: "Prepare", State: "done"},
			{Name: "Apply", State: "running", Done: 2, Total: 5},
			{Name: "Finish", State: "waiting"},
		},
	}
	v := jobRun("management-cluster", runManagement, "Apply management cluster", j)
	if v.Phase != "Apply, 2 of 5" {
		t.Errorf("phase = %q", v.Phase)
	}
	if len(v.Steps) != 3 || v.Steps[1].State != stepRunning || v.Steps[1].Detail != "2 of 5" {
		t.Errorf("steps = %+v", v.Steps)
	}
	j.Stages = nil
	if v := jobRun("template", runTemplate, "Build template", j); v.Phase != "last line" || v.Steps != nil {
		t.Errorf("without stages: phase %q, steps %+v", v.Phase, v.Steps)
	}
}
