package appliance

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

// releaseListTimeout bounds reading a release's records, so that a cluster that does not answer
// holds the run up only briefly.
const releaseListTimeout = 10 * time.Second

type plannedRelease struct {
	Type   string      `json:"type"`
	Change releaseDiff `json:"change"`
}

type releaseDiff struct {
	Actions []string    `json:"actions"`
	After   releaseName `json:"after"`
}

type releaseName struct {
	Name      string `json:"name"`
	Namespace string `json:"namespace"`
}

// clearReleases deletes the pending records a killed run left of the releases the plan installs or
// upgrades, which Helm refuses with "cannot re-use a name that is still in use" or as another
// operation in progress.
func (a *Appliance) clearReleases(ctx context.Context, j *Job, env []string, shown []byte) error {
	var plan struct {
		ResourceChanges []plannedRelease `json:"resource_changes"`
	}
	if err := json.Unmarshal(shown, &plan); err != nil {
		return fmt.Errorf("reading the plan: %w", err)
	}
	releases := slices.DeleteFunc(plan.ResourceChanges, func(r plannedRelease) bool {
		return r.Type != "helm_release" || !slices.Contains(r.Change.Actions, "create") && !slices.Contains(r.Change.Actions, "update")
	})
	if len(releases) == 0 {
		return nil
	}
	pulled, err := a.read(ctx, env, "state", "pull")
	if err != nil {
		return err
	}
	admin, err := stateKubeconfig(pulled)
	if err != nil || admin == "" {
		return err
	}
	kube, err := a.managementClient([]byte(admin))
	if err != nil {
		return err
	}
	for i := range releases {
		release := releases[i].Change.After
		secrets := kube.CoreV1().Secrets(release.Namespace)
		listing, cancel := context.WithTimeout(ctx, releaseListTimeout)
		records, err := secrets.List(listing, metav1.ListOptions{LabelSelector: "owner=helm,name=" + release.Name})
		cancel()
		if err != nil {
			return fmt.Errorf("reading the records of release %s: %w", release.Name, err)
		}
		for k := range records.Items {
			record := &records.Items[k]
			if !strings.HasPrefix(record.Labels["status"], "pending-") {
				continue
			}
			j.Add("Clearing the record " + record.Name + " of a release an unfinished run left")
			if err := secrets.Delete(ctx, record.Name, metav1.DeleteOptions{}); err != nil {
				return fmt.Errorf("clearing the record of release %s: %w", release.Name, err)
			}
		}
	}
	return nil
}

// stateKubeconfig is the management cluster's admin kubeconfig in a pulled state, empty without
// one. A run cut off has written no outputs, so the resource is read.
func stateKubeconfig(pulled []byte) (string, error) {
	if strings.TrimSpace(string(pulled)) == "" {
		return "", nil
	}
	var state struct {
		Resources []pulledResource `json:"resources"`
	}
	if err := json.Unmarshal(pulled, &state); err != nil {
		return "", fmt.Errorf("reading the state: %w", err)
	}
	for _, r := range state.Resources {
		if r.Type == "talos_cluster_kubeconfig" && len(r.Instances) > 0 {
			return r.Instances[0].Attributes.Kubeconfig, nil
		}
	}
	return "", nil
}
