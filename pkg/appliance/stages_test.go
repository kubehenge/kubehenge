package appliance

import (
	"slices"
	"testing"
)

func TestStagesOfARun(t *testing.T) {
	t.Parallel()
	prepared := []string{"Preparing OpenTofu", "Applying the management cluster"}
	planned := append(slices.Clone(prepared), "Plan: 2 to add, 1 to change, 0 to destroy.")
	applying := append(slices.Clone(planned), "vm.a: Creating...", "vm.a: Creation complete after 5s [id=1]", "vm.b: Modifications complete after 1s")
	applied := append(slices.Clone(applying), "vm.c: Creation complete after 5s [id=3]", "Apply complete! Resources: 2 added, 1 changed, 0 destroyed.")
	for _, c := range []struct {
		name  string
		kind  string
		state string
		log   []string
		want  []JobStage
	}{
		{"starting", "apply", "running", []string{"Preparing OpenTofu"}, []JobStage{
			{"Prepare", "running", 0, 0}, {"Plan", "waiting", 0, 0}, {"Apply", "waiting", 0, 0}, {"Finish", "waiting", 0, 0},
		}},
		{"planning", "apply", "running", prepared, []JobStage{
			{"Prepare", "done", 0, 0}, {"Plan", "running", 0, 0}, {"Apply", "waiting", 0, 0}, {"Finish", "waiting", 0, 0},
		}},
		{"planned", "apply", "running", planned, []JobStage{
			{"Prepare", "done", 0, 0}, {"Plan", "done", 0, 0}, {"Apply", "running", 0, 3}, {"Finish", "waiting", 0, 0},
		}},
		{"applying", "apply", "running", applying, []JobStage{
			{"Prepare", "done", 0, 0}, {"Plan", "done", 0, 0}, {"Apply", "running", 2, 3}, {"Finish", "waiting", 0, 0},
		}},
		{"finishing", "apply", "running", applied, []JobStage{
			{"Prepare", "done", 0, 0}, {"Plan", "done", 0, 0}, {"Apply", "done", 3, 3}, {"Finish", "running", 0, 0},
		}},
		{"succeeded", "apply", "succeeded", applied, []JobStage{
			{"Prepare", "done", 0, 0}, {"Plan", "done", 0, 0}, {"Apply", "done", 3, 3}, {"Finish", "done", 0, 0},
		}},
		{"failed while applying", "apply", "failed", applying, []JobStage{
			{"Prepare", "done", 0, 0}, {"Plan", "done", 0, 0}, {"Apply", "failed", 2, 3}, {"Finish", "waiting", 0, 0},
		}},
		{"failed before planning", "apply", "failed", []string{"Preparing OpenTofu"}, []JobStage{
			{"Prepare", "failed", 0, 0}, {"Plan", "waiting", 0, 0}, {"Apply", "waiting", 0, 0}, {"Finish", "waiting", 0, 0},
		}},
		{"removing", "remove", "running", []string{"Destroying the management cluster", "Plan: 0 to add, 0 to change, 4 to destroy.", "vm.a: Destruction complete after 5s"}, []JobStage{
			{"Prepare", "done", 0, 0}, {"Plan", "done", 0, 0}, {"Remove", "running", 1, 4},
		}},
	} {
		if got := stagesOf(c.kind, c.state, c.log); !slices.Equal(got, c.want) {
			t.Errorf("%s: stages = %+v, want %+v", c.name, got, c.want)
		}
	}
	if got := stagesOf("etcd-restore", "running", applied); got != nil {
		t.Errorf("an etcd restore has stages %+v", got)
	}
	got := stagesOf("template", "failed", []string{"downloading https://x/y.img", "creating VM 9000 a from b"})
	want := []JobStage{{"Fetch image", "done", 0, 0}, {"Create VM", "failed", 0, 0}, {"Install", "waiting", 0, 0}, {"Finish", "waiting", 0, 0}}
	if !slices.Equal(got, want) {
		t.Errorf("template stages = %+v, want %+v", got, want)
	}
}

func TestJobViewCarriesTheStages(t *testing.T) {
	t.Parallel()
	j := &Job{Kind: "apply", State: "running"}
	j.Add("Applying the management cluster")
	if v := j.view(); len(v.Stages) != 4 || v.Stages[0].State != "done" || v.Stages[1].State != "running" {
		t.Fatalf("stages = %+v", v.Stages)
	}
}
