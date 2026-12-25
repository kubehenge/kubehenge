package provisioner

import (
	"encoding/json"
	"testing"
)

func TestProposedMachinesHaveRoomForTheAddons(t *testing.T) {
	t.Parallel()
	class := addonClass()
	for name, replicas := range map[string]int32{"without workers": 0, "one worker": 1, "two workers": 2} {
		c := withAddons(sized("", new(replicas)), everyAddon)
		if replicas < 2 && checkAddonRoom(nil, c, class) == nil {
			t.Fatalf("%s: the class defaults have room", name)
		}
		controlPlane, worker, err := ProposedMachines(c, class)
		if err != nil {
			t.Fatal(err)
		}
		machines := map[string]string{}
		for variable, m := range map[string]Machine{"controlPlaneMachine": controlPlane, "workerMachine": worker} {
			raw, err := json.Marshal(m)
			if err != nil {
				t.Fatal(err)
			}
			machines[variable] = string(raw)
		}
		if err := checkAddonRoom(nil, withAddons(c, machines), class); err != nil {
			t.Errorf("%s: %v", name, err)
		}
	}
}
