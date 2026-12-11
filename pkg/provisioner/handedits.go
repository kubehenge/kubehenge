package provisioner

import (
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	clusterv1 "sigs.k8s.io/cluster-api/api/core/v1beta2"

	"github.com/kubehenge/kubehenge/pkg/templates"
)

// VMLeftPoolCondition is true on a Cluster while a VM of one of its machines is in another pool or
// in none, where the pool-scoped checks no longer see it.
const VMLeftPoolCondition = "VMLeftPool"

// VMLeftPoolReason is the reason of VMLeftPoolCondition.
const VMLeftPoolReason = "Moved"

// TemplateDuplicateCondition is true on a Cluster while two VM templates carry the same identity
// tags as a template line its machines clone, which makes Cluster API's provider find two.
const TemplateDuplicateCondition = "TemplateDuplicate"

// TemplateDuplicateReason is the reason of TemplateDuplicateCondition.
const TemplateDuplicateReason = "Copies"

// templateCopies are the VM templates, by VM ID, that carry the same identity tags.
type templateCopies struct {
	tags  []string
	vmids []int64
}

// templateCopiesOf finds VM templates anywhere the token sees that share identity tags.
func templateCopiesOf(guests []pveResource) []templateCopies {
	byTags := map[string]*templateCopies{}
	for i := range guests {
		g := &guests[i]
		tags := templates.ParseTags(g.Tags)
		if g.Type != qemuType || g.Template == 0 || len(tags) == 0 {
			continue
		}
		key := strings.Join(tags, ";")
		if byTags[key] == nil {
			byTags[key] = &templateCopies{tags: tags}
		}
		byTags[key].vmids = append(byTags[key].vmids, g.VMID)
	}
	var out []templateCopies
	for _, c := range byTags {
		if len(c.vmids) > 1 {
			slices.Sort(c.vmids)
			out = append(out, *c)
		}
	}
	slices.SortFunc(out, func(a, b templateCopies) int { return int(a.vmids[0] - b.vmids[0]) })
	return out
}

// templateDuplicateCondition names the copies of the templates the cluster's machines clone, nil
// when there are none.
func templateDuplicateCondition(c *clusterv1.Cluster, look *vmLook) *metav1.Condition {
	if len(look.copies) == 0 || !RefreshesNodes(c) {
		return nil
	}
	lines, err := ClusterLines(c)
	if err != nil {
		return nil
	}
	var found []string
	for _, cp := range look.copies {
		if !slices.ContainsFunc(lines, func(l []string) bool { return templates.LineKey(l) == templates.LineKey(cp.tags) }) {
			continue
		}
		ids := make([]string, len(cp.vmids))
		for i, id := range cp.vmids {
			ids[i] = strconv.FormatInt(id, 10)
		}
		found = append(found, fmt.Sprintf("VM templates %s carry the same tags", strings.Join(ids, ", ")))
	}
	if len(found) == 0 {
		return nil
	}
	return &metav1.Condition{
		Status: metav1.ConditionTrue, Reason: TemplateDuplicateReason,
		Message: strings.Join(found, "; ") + ". Remove the tags from the copy in Proxmox VE.",
	}
}

// vmLeftPoolCondition names the VMs of the cluster's machines that Proxmox VE lists outside the
// cluster's pool, nil when none is. A VM the token does not list is not named.
func vmLeftPoolCondition(vms []clusterVM, pool string, look *vmLook) *metav1.Condition {
	var left []string
	for _, vm := range vms {
		g, ok := look.guests[vm.vmid]
		if !ok || g.Pool == pool {
			continue
		}
		where := ""
		if g.Pool != "" {
			where = " for pool " + g.Pool
		}
		left = append(left, fmt.Sprintf("VM %d of %s left pool %s%s", vm.vmid, vm.machine, pool, where))
	}
	if len(left) == 0 {
		return nil
	}
	return &metav1.Condition{
		Status: metav1.ConditionTrue, Reason: VMLeftPoolReason,
		Message: strings.Join(left, "; ") + ". Move it back in Proxmox VE.",
	}
}

// replacementNote says when a held machine is replaced unless its VM starts, from the time its hold
// began. It is empty without a ceiling or a recorded start.
func replacementNote(m *clusterv1.Machine, ceiling time.Duration, now time.Time) string {
	since, err := time.Parse(time.RFC3339, m.Annotations[HoldSinceAnnotation])
	if err != nil || ceiling == 0 {
		return ""
	}
	at := since.Add(ceiling)
	if !now.Before(at) {
		return ", replaced unless started"
	}
	return ", replaced at " + at.UTC().Format(holdClockLayout) + " unless started"
}
