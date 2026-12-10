package cli

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/kubehenge/kubehenge/pkg/appliance"
	"github.com/kubehenge/kubehenge/pkg/pve"
	"github.com/kubehenge/kubehenge/pkg/templates"
)

// buildPollEvery is how often a template build the interface runs is asked how far it is.
const buildPollEvery = 3 * time.Second

// interfaceTemplate is a template as the interface's list shows it. Hardware reads the interface's
// camel-case names, which encoding/json matches without regard to case.
type interfaceTemplate struct {
	VMID     int                 `json:"vmid"`
	Node     string              `json:"node"`
	Name     string              `json:"name"`
	Tags     []string            `json:"tags"`
	Build    string              `json:"build"`
	Hardware *templates.Hardware `json:"hardware"`
}

type interfaceTemplates struct {
	Templates []interfaceTemplate `json:"templates"`
	Job       *appliance.JobView  `json:"job"`
}

func listInterfaceTemplates(ctx context.Context, c *interfaceClient) (interfaceTemplates, error) {
	var view interfaceTemplates
	if _, err := c.call(ctx, http.MethodGet, "/api/templates", nil, &view); err != nil {
		return view, fmt.Errorf("listing the templates: %w", err)
	}
	return view, nil
}

// ofLine are the templates on a template's line, its builds newest first as the interface lists them.
func (v *interfaceTemplates) ofLine(t *templates.Template) []interfaceTemplate {
	var line []interfaceTemplate
	for _, found := range v.Templates {
		if templates.LineKey(found.Tags) == templates.LineKey(t.Tags) {
			line = append(line, found)
		}
	}
	return line
}

func printInterfaceTemplates(cmd *cobra.Command, list []interfaceTemplate) error {
	for _, r := range list {
		line := fmt.Sprintf("%d %s %s %s", r.VMID, r.Node, r.Name, strings.Join(r.Tags, ";"))
		if r.Hardware != nil {
			line += " " + r.Hardware.String()
		}
		if _, err := fmt.Fprintln(cmd.OutOrStdout(), line); err != nil {
			return fmt.Errorf("writing the list: %w", err)
		}
	}
	return nil
}

// deleteViaInterface deletes the templates of a line, or one build of it, one request each. The
// interface refuses a build a cluster clones from, as its page does.
func deleteViaInterface(cmd *cobra.Command, c *interfaceClient, t *templates.Template, build string) (int, error) {
	if !t.Refreshed() && build != "" {
		return 0, fmt.Errorf("%s has no builds", t.LineName)
	}
	view, err := listInterfaceTemplates(cmd.Context(), c)
	if err != nil {
		return 0, err
	}
	deleted := 0
	for _, found := range view.ofLine(t) {
		if build != "" && found.Build != build {
			continue
		}
		if _, err = c.call(cmd.Context(), http.MethodDelete, "/api/templates/"+strconv.Itoa(found.VMID), nil, nil); err != nil {
			return deleted, fmt.Errorf("deleting %s: %w", found.Name, err)
		}
		deleted++
		if err = reportDeleted(cmd, found.VMID, found.Name); err != nil {
			return deleted, err
		}
	}
	return deleted, nil
}

// rollOutViaInterface asks the interface to move the clusters on the line to the build.
func rollOutViaInterface(ctx context.Context, c *interfaceClient, out io.Writer, t *templates.Template, build string) error {
	if !t.Refreshed() {
		return fmt.Errorf("%s has no builds", t.LineName)
	}
	if build == "" {
		return errors.New("give the build with --build, such as build-202610181200")
	}
	view, err := listInterfaceTemplates(ctx, c)
	if err != nil {
		return err
	}
	for _, found := range view.ofLine(t) {
		if found.Build != build {
			continue
		}
		var plan struct {
			Clusters []string `json:"clusters"`
		}
		if _, err = c.call(ctx, http.MethodPost, "/api/templates/"+strconv.Itoa(found.VMID)+"/rollout", nil, &plan); err != nil {
			return fmt.Errorf("rolling out %s: %w", build, err)
		}
		_, err = fmt.Fprintf(out, "rolling out %s to %s\n", build, strings.Join(plan.Clusters, ", "))
		return wrapPrint(err)
	}
	return fmt.Errorf("%s has no build %s", t.LineName, build)
}

// refreshViaInterface asks for the template refresh to run now, as the page's Build now does.
func refreshViaInterface(ctx context.Context, c *interfaceClient, out io.Writer) error {
	if _, err := c.call(ctx, http.MethodPost, "/api/templates/refresh", nil, nil); err != nil {
		return fmt.Errorf("asking for the template refresh: %w", err)
	}
	_, err := fmt.Fprintln(out, "template refresh asked for. kubehenge template list shows the builds as they appear")
	return wrapPrint(err)
}

// interfaceBuild is what the interface takes to build a template.
type interfaceBuild struct {
	Distribution      string   `json:"distribution"`
	KubernetesVersion string   `json:"kubernetesVersion,omitempty"`
	TalosVersion      string   `json:"talosVersion,omitempty"`
	NodeOS            string   `json:"nodeOS,omitempty"`
	Node              string   `json:"node"`
	Storage           string   `json:"storage"`
	ImportStorage     string   `json:"importStorage"`
	ISOStorage        string   `json:"isoStorage,omitempty"`
	Bridge            string   `json:"bridge,omitempty"`
	VLAN              int      `json:"vlan,omitempty"`
	BuildAddress      string   `json:"buildAddress,omitempty"`
	BuildGateway      string   `json:"buildGateway,omitempty"`
	BuildDNS          []string `json:"buildDNS,omitempty"`
	CPUType           string   `json:"cpuType,omitempty"`
	SSD               *bool    `json:"ssd,omitempty"`
	Discard           *bool    `json:"discard,omitempty"`
	IOThread          *bool    `json:"ioThread,omitempty"`
	NUMA              *bool    `json:"numa,omitempty"`
}

// interfaceStorage picks the storage as the direct build does, from the storages the user sees.
func interfaceStorage(ctx context.Context, c *interfaceClient, storage, node string) (string, error) {
	if storage != "" {
		return storage, nil
	}
	var list []pve.Storage
	if _, err := c.call(ctx, http.MethodGet, "/api/proxmox/storages", nil, &list); err != nil {
		return "", fmt.Errorf("listing the storages to choose one for the template: %w. Name the storage with --storage", err)
	}
	res := make([]storageResource, 0, len(list))
	for i := range list {
		s := &list[i]
		r := storageResource{Storage: s.Storage, Node: s.Node, Content: strings.Join(s.Content, ","), Status: "unavailable", Disk: s.Total - s.Avail, MaxDisk: s.Total}
		if s.Shared {
			r.Shared = 1
		}
		if s.Active {
			r.Status = "available"
		}
		res = append(res, r)
	}
	return defaultTemplateStorage(res, []string{node})
}

// createViaInterface has the interface build the template, and follows the build to its end. Ending
// the command leaves the build running there.
func createViaInterface(cmd *cobra.Command, c *interfaceClient, t *templates.Template, body *interfaceBuild) error {
	ctx := cmd.Context()
	var err error
	if body.Storage, err = interfaceStorage(ctx, c, body.Storage, body.Node); err != nil {
		return err
	}
	var job *appliance.JobView
	var view interfaceTemplates
	if _, err = c.call(ctx, http.MethodPost, "/api/templates", body, &job); err != nil {
		return fmt.Errorf("creating template %s: %w", t.LineName, err)
	}
	seen := 0
	for job != nil && job.State == appliance.StateRunning {
		seen = logNew(cmd.ErrOrStderr(), job, seen)
		select {
		case <-ctx.Done():
			return fmt.Errorf("following the build, which goes on in the interface: %w", ctx.Err())
		case <-time.After(buildPollEvery):
		}
		err = retryPoll(ctx, func() error {
			var listErr error
			view, listErr = listInterfaceTemplates(ctx, c)
			return listErr
		})
		if err != nil {
			return fmt.Errorf("following the build, which goes on in the interface: %w", err)
		}
		job = view.Job
	}
	if job != nil {
		logNew(cmd.ErrOrStderr(), job, seen)
		if job.State == appliance.StateFailed {
			return fmt.Errorf("creating template %s: %s", t.LineName, job.Error)
		}
	}
	if view, err = listInterfaceTemplates(ctx, c); err != nil {
		return err
	}
	line := view.ofLine(t)
	if len(line) == 0 {
		return fmt.Errorf("creating template %s: the build ended and no template is in the pool", t.LineName)
	}
	_, err = fmt.Fprintf(cmd.OutOrStdout(), "%d %s\n", line[0].VMID, t.LineName)
	return wrapPrint(err)
}

// logNew writes the lines of the job's log that come after the seen ones, and returns how many the
// log has now. Progress is best effort, as the direct build's is.
func logNew(w io.Writer, job *appliance.JobView, seen int) int {
	total := max(job.Lines, len(job.Log))
	fresh := max(min(total-seen, len(job.Log)), 0)
	for _, line := range job.Log[len(job.Log)-fresh:] {
		_, _ = fmt.Fprintln(w, line)
	}
	return total
}
