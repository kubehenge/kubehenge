package templates

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"slices"
	"strings"

	"github.com/luthermonson/go-proxmox"

	"github.com/kubehenge/kubehenge/pkg/pve"
)

type listedNode struct {
	Node   string `json:"node"`
	Status string `json:"status"`
}

func (b *Builder) pickNode(ctx context.Context, t *Template) error {
	if len(b.Candidates) == 0 {
		return nil
	}
	need := 1
	if t.Bake != nil {
		need = CPULevel(t.Bake.NodeOS)
	}
	var listed []listedNode
	if err := b.Client.Get(ctx, "/nodes", &listed); err != nil {
		return fmt.Errorf("listing the nodes to build on: %w", err)
	}
	var why []string
	for _, name := range b.Candidates {
		i := slices.IndexFunc(listed, func(n listedNode) bool { return n.Node == name })
		if i < 0 || listed[i].Status != "online" {
			why = append(why, name+" is not online")
			continue
		}
		var status nodeStatus
		if err := b.Client.Get(ctx, "/nodes/"+url.PathEscape(name)+"/status", &status); err != nil {
			why = append(why, name+" is not answering through the cluster ("+pve.Reason(err)+")")
			continue
		}
		if have := CPULevelOf(status.CPUInfo.Flags); have < need {
			why = append(why, fmt.Sprintf("%s reaches only x86-64-v%d", name, have))
			continue
		}
		if b.Storage != "" {
			if reason := b.storageFault(ctx, name); reason != "" {
				b.logf("skipping node %s: %s", name, reason)
				why = append(why, name+" "+reason)
				continue
			}
		}
		if name != b.Node {
			b.logf("building on node %s", name)
		}
		b.Node = name
		return nil
	}
	return fmt.Errorf("none of the nodes %s can build %s: %s", strings.Join(b.Candidates, ", "), t.LineName, strings.Join(why, ", "))
}

func (b *Builder) storageFault(ctx context.Context, node string) string {
	list, err := listNodeStorages(ctx, b.Client, node)
	if err != nil {
		return "cannot list its storages (" + pve.Reason(err) + ")"
	}
	i := slices.IndexFunc(list, func(s nodeStorage) bool { return s.Storage == b.Storage })
	switch {
	case i < 0:
		return "does not have storage " + b.Storage
	case list[i].Active == 0 || list[i].Enabled == 0:
		return "has storage " + b.Storage + " inactive"
	case !list[i].takes("images"):
		return "has storage " + b.Storage + " without disk images content"
	}
	return ""
}

const (
	privAllocateTemplate = "Datastore.AllocateTemplate"
	privAllocate         = "Datastore.Allocate"
)

var isoPrivileges = []string{privAllocateTemplate, privAllocate}

func holdsAll(ctx context.Context, c *proxmox.Client, path string, privs ...string) bool {
	return !slices.ContainsFunc(privs, func(p string) bool { return !holds(ctx, c, path, p) })
}

type nodeStorage struct {
	Storage string `json:"storage"`
	Content string `json:"content"`
	Active  int    `json:"active"`
	Enabled int    `json:"enabled"`
}

func (s *nodeStorage) takes(content string) bool {
	return slices.Contains(strings.Split(s.Content, ","), content)
}

func listNodeStorages(ctx context.Context, c *proxmox.Client, node string) ([]nodeStorage, error) {
	var list []nodeStorage
	if err := c.Get(ctx, "/nodes/"+url.PathEscape(node)+"/storage", &list); err != nil {
		return nil, fmt.Errorf("listing the storages of node %s: %w", node, err)
	}
	return list, nil
}

func holds(ctx context.Context, c *proxmox.Client, path, priv string) bool {
	var held map[string]map[string]int
	if err := c.Get(ctx, "/access/permissions?"+url.Values{"path": {path}}.Encode(), &held); err != nil {
		return true
	}
	_, ok := held[path][priv]
	return ok
}

var storageContentName = map[string]string{"import": "Import", "iso": "ISO image", "images": "Disk image"}

func wrongContent(storage, content string) error {
	return lasting(fmt.Errorf("storage %s does not take %s content. In Proxmox VE open Datacenter, Storage, %s, Edit, Content and add %q, or choose another storage",
		storage, content, storage, storageContentName[content]))
}

func (b *Builder) checkBuild(ctx context.Context, t *Template, recipe *Recipe) error {
	list, err := b.preflight(ctx, t)
	if err != nil || recipe == nil {
		return err
	}
	b.isoChosen, err = b.chooseISO(ctx, list)
	return err
}

func (b *Builder) preflight(ctx context.Context, t *Template) ([]nodeStorage, error) {
	list, err := listNodeStorages(ctx, b.Client, b.Node)
	if err != nil {
		return nil, err
	}
	find := func(name string) (nodeStorage, bool) {
		i := slices.IndexFunc(list, func(s nodeStorage) bool { return s.Storage == name })
		if i < 0 {
			return nodeStorage{}, false
		}
		return list[i], true
	}
	for _, check := range []struct{ name, content string }{{b.ImportStorage, "import"}, {b.Storage, "images"}} {
		s, ok := find(check.name)
		switch {
		case !ok && check.name == b.ImportStorage:
			return nil, lasting(fmt.Errorf("storage %s is not on node %s or not visible to the builder's token. Choose another storage for the downloaded image, or pass --import-storage", check.name, b.Node))
		case !ok:
			return nil, lasting(fmt.Errorf("storage %s is not on node %s or not visible to the builder's token", check.name, b.Node))
		case !s.takes(check.content):
			return nil, wrongContent(check.name, check.content)
		case s.Active == 0 || s.Enabled == 0:
			return nil, lasting(fmt.Errorf("storage %s is not active on node %s. In Proxmox VE check that it is enabled and online, or choose another storage", check.name, b.Node))
		}
	}
	if !holds(ctx, b.Client, "/storage/"+b.ImportStorage, privAllocateTemplate) {
		return nil, lasting(fmt.Errorf("the builder's token lacks %s on /storage/%s, where the image is downloaded", privAllocateTemplate, b.ImportStorage))
	}
	return list, CheckTags(ctx, b.Client, append(slices.Clone(t.Tags), kubehengeTag, buildingTag))
}

func (b *Builder) chooseISO(ctx context.Context, list []nodeStorage) (string, error) {
	if b.ISOStorage != "" {
		i := slices.IndexFunc(list, func(s nodeStorage) bool { return s.Storage == b.ISOStorage })
		switch {
		case i < 0:
			return "", lasting(fmt.Errorf("ISO storage %s is not on node %s or not visible to the builder's token", b.ISOStorage, b.Node))
		case !list[i].takes("iso"):
			return "", wrongContent(b.ISOStorage, "iso")
		case !holdsAll(ctx, b.Client, "/storage/"+b.ISOStorage, isoPrivileges...):
			return "", lasting(fmt.Errorf("the builder's token needs %s on /storage/%s, where the cloud-init ISO is written and removed",
				strings.Join(isoPrivileges, " and "), b.ISOStorage))
		}
		return b.ISOStorage, nil
	}
	var readOnly []string
	for _, s := range list {
		if !s.takes("iso") || s.Active == 0 || s.Enabled == 0 {
			continue
		}
		if holdsAll(ctx, b.Client, "/storage/"+s.Storage, isoPrivileges...) {
			return s.Storage, nil
		}
		readOnly = append(readOnly, s.Storage)
	}
	if len(readOnly) > 0 {
		return "", lasting(fmt.Errorf("the builder's token needs %s on a storage of node %s that takes ISO images (%s). Grant them on one, or pass --iso-storage",
			strings.Join(isoPrivileges, " and "), b.Node, strings.Join(readOnly, ", ")))
	}
	return "", lasting(fmt.Errorf("no storage on node %s takes ISO images. In Proxmox VE open Datacenter, Storage, a file storage, Edit, Content and add %q",
		b.Node, storageContentName["iso"]))
}

type TagOptions struct {
	Access     TagAccess `json:"user-tag-access"`
	Registered []string  `json:"registered-tags"`
}

const tagAccessExisting = "existing"

type TagAccess struct {
	Allow string   `json:"user-allow"`
	List  []string `json:"user-allow-list"`
}

func (o *TagOptions) Refusal(tags, visible []string) string {
	var blocked []string
	for _, r := range o.Registered {
		if slices.Contains(tags, r) {
			blocked = append(blocked, r)
		}
	}
	if len(blocked) > 0 {
		return fmt.Sprintf("the datacenter option registered-tags lists %s, which only Sys.Modify on / may set. "+
			"Remove them from Datacenter, Options, Registered Tags, or let the token hold Sys.Modify", strings.Join(blocked, ", "))
	}
	switch o.Access.Allow {
	case "none":
		return "the datacenter option user-tag-access is none, so users cannot set tags. " +
			"Choose list in Datacenter, Options, User Tag Access and add " + strings.Join(tags, ", ")
	case "list", tagAccessExisting:
		allowed := slices.Clone(o.Access.List)
		if o.Access.Allow == tagAccessExisting {
			allowed = append(allowed, visible...)
		}
		var missing []string
		for _, tag := range tags {
			if !slices.Contains(allowed, tag) {
				missing = append(missing, tag)
			}
		}
		if len(missing) > 0 {
			return "the datacenter option user-tag-access refuses " + strings.Join(missing, ", ") +
				". Add them to its list in Datacenter, Options, User Tag Access"
		}
	}
	return ""
}

func visibleTags(ctx context.Context, c *proxmox.Client) []string {
	var guests []struct {
		Tags string `json:"tags"`
	}
	if err := c.Get(ctx, "/cluster/resources?type=vm", &guests); err != nil {
		return nil
	}
	var out []string
	for _, g := range guests {
		out = append(out, strings.FieldsFunc(g.Tags, isTagSeparator)...)
	}
	return out
}

func isTagSeparator(r rune) bool { return r == ';' || r == ',' || r == ' ' }

func CheckTags(ctx context.Context, c *proxmox.Client, tags []string) error {
	var options TagOptions
	if err := c.Get(ctx, "/cluster/options", &options); err != nil {
		return nil //nolint:nilerr // options that cannot be read cannot judge the tags
	}
	var visible []string
	if options.Access.Allow == tagAccessExisting {
		visible = visibleTags(ctx, c)
	}
	why := options.Refusal(tags, visible)
	if why == "" || holds(ctx, c, "/", "Sys.Modify") {
		return nil
	}
	return lasting(errors.New(why))
}
