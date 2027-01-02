package assist

import (
	"bytes"
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
)

type Args struct {
	Namespace string            `json:"namespace,omitempty"`
	Cluster   string            `json:"cluster,omitempty"`
	Machine   string            `json:"machine,omitempty"`
	Backup    string            `json:"backup,omitempty"`
	Snapshot  string            `json:"snapshot,omitempty"`
	Version   string            `json:"version,omitempty"`
	VMID      int               `json:"vmid,omitempty"`
	Purpose   string            `json:"purpose,omitempty"`
	Target    string            `json:"target,omitempty"`
	Plugin    string            `json:"plugin,omitempty"`
	Undo      bool              `json:"undo,omitempty"`
	Step      string            `json:"step,omitempty"`
	Body      json.RawMessage   `json:"body,omitempty"`
	Grant     string            `json:"grant,omitempty"`
	Answers   map[string]string `json:"answers,omitempty"`
}

type Replay struct {
	Method  string
	Route   string
	Path    string
	Values  map[string]string
	Body    json.RawMessage
	Confirm string
	Stamp   string
	Opened  json.RawMessage
}

var ErrNoReplay = errors.New("this cannot be asked for by an assistant")

type replayed struct {
	method, pattern string
	confirm         string
	fill            []string
	body            bool
	wrap            string
	query           string
	snapshot        bool
	word            string
	sent            any
}

const (
	clusterPattern = "/api/clusters/{namespace}/{name}"
	machinePattern = clusterPattern + "/machines/{machine}"
	pluginPattern  = "/api/plugins/{plugin}"

	certificatePattern = "/api/appliance/certificate"
	snapshotPattern    = "/api/appliance/etcd-backups/snapshots/{name}"
	targetKeyPattern   = "/api/backup-targets/{target}/key"
	wordOverwrite      = "overwrite"
)

var (
	patched = replayed{method: http.MethodPatch, pattern: clusterPattern, body: true}
	replays = map[string]replayed{
		ActionPause:                       {method: http.MethodPatch, pattern: clusterPattern, fill: []string{keyPaused}},
		ActionAdd:                         patched,
		ActionCreate:                      {method: http.MethodPost, pattern: "/api/clusters", body: true},
		ActionCreate + "/spec":            {method: http.MethodPost, pattern: "/api/cluster-specs", body: true},
		ActionRemove:                      patched,
		ActionRemove + "/machine":         {method: http.MethodDelete, pattern: machinePattern},
		ActionUpgrade:                     {method: http.MethodPatch, pattern: clusterPattern, fill: []string{keyVersion}},
		ActionSettings:                    patched,
		ActionLossy:                       patched,
		ActionTrust:                       patched,
		"cordon_machine":                  {method: http.MethodPut, pattern: machinePattern + "/cordon"},
		"cordon_machine/undo":             {method: http.MethodDelete, pattern: machinePattern + "/cordon"},
		ActionSilence:                     {method: http.MethodPut, pattern: clusterPattern + "/silence", body: true},
		ActionSilence + "/undo":           {method: http.MethodDelete, pattern: clusterPattern + "/silence"},
		ActionSilence + "/machine":        {method: http.MethodPut, pattern: machinePattern + "/silence", body: true},
		ActionSilence + "/machine/undo":   {method: http.MethodDelete, pattern: machinePattern + "/silence"},
		ActionDefrag:                      {method: http.MethodPost, pattern: clusterPattern + "/etcd-defrag"},
		"test_notifications":              {method: http.MethodPost, pattern: "/api/notifications/test"},
		"back_up_cluster":                 {method: http.MethodPost, pattern: clusterPattern + "/backups"},
		ActionSnapshot:                    {method: http.MethodPost, pattern: clusterPattern + "/etcd-snapshots"},
		"snapshot_management_cluster":     {method: http.MethodPost, pattern: "/api/appliance/etcd-backups/snapshots"},
		ActionContinue:                    {method: http.MethodDelete, pattern: clusterPattern + "/talos-upgrade-failure"},
		ActionContinue + "/addon-changes": {method: http.MethodPost, pattern: clusterPattern + "/addon-changes"},
		"reboot_machine":                  {method: http.MethodPost, pattern: machinePattern + "/reboot"},
		ActionReplace:                     {method: http.MethodPut, pattern: machinePattern + "/replacement"},
		ActionReplace + "/undo":           {method: http.MethodDelete, pattern: machinePattern + "/replacement"},
		ActionDelete:                      {method: http.MethodDelete, pattern: clusterPattern, confirm: "name", body: true},
		ActionDeleteBackup:                {method: http.MethodDelete, pattern: clusterPattern + "/backups/{backup}", confirm: "backup"},
		ActionDeleteBackup + "/removed-snapshots": {
			method: http.MethodDelete, pattern: "/api/removed-etcd-snapshots/{namespace}/{name}", confirm: "name",
		},
		"restore_backup":              {method: http.MethodPost, pattern: clusterPattern + "/restores", body: true},
		ActionRestoreEtcd:             {method: http.MethodPost, pattern: clusterPattern + "/etcd-restores", confirm: "name", fill: []string{"snapshot"}},
		"recover_control_plane":       {method: http.MethodPost, pattern: clusterPattern + "/control-plane-recovery", confirm: "name", fill: []string{keyMachine}},
		"forget_machine":              {method: http.MethodPut, pattern: machinePattern + "/forgotten", confirm: keyMachine},
		ActionAbandon:                 {method: http.MethodPost, pattern: clusterPattern + "/abandon-deletion", confirm: "name"},
		"rotate_deploy_key":           {method: http.MethodPost, pattern: clusterPattern + "/gitops/rotate-key"},
		"set_release_pin":             {method: http.MethodPost, pattern: "/api/release-pins", body: true},
		"set_release_pin/undo":        {method: http.MethodDelete, pattern: "/api/release-pins/{version}"},
		"change_plugin/hold":          {method: http.MethodPost, pattern: pluginPattern + "/hold", body: true},
		"change_plugin/unhold":        {method: http.MethodPost, pattern: pluginPattern + "/unhold"},
		"change_plugin/update":        {method: http.MethodPost, pattern: pluginPattern + "/update"},
		"change_plugin/retry":         {method: http.MethodPost, pattern: pluginPattern + "/retry"},
		"change_plugin/rollback":      {method: http.MethodPost, pattern: pluginPattern + "/rollback"},
		"change_plugin/updates":       {method: http.MethodPost, pattern: pluginPattern + "/updates", body: true},
		"change_plugin/install":       {method: http.MethodPost, pattern: pluginPattern + "/install", body: true},
		"change_plugin/remove":        {method: http.MethodPost, pattern: pluginPattern + "/remove"},
		"change_plugin/add_index":     {method: http.MethodPost, pattern: "/api/plugin-indexes/{plugin}/add", body: true},
		"change_plugin/remove_index":  {method: http.MethodPost, pattern: "/api/plugin-indexes/{plugin}/remove"},
		"upgrade_appliance":           {method: http.MethodPost, pattern: "/api/appliance/upgrades", fill: []string{keyVersion}},
		ActionLossy + "/undo":         {method: http.MethodDelete, pattern: "/api/appliance/etcd-backups"},
		"set_appliance_upgrades/undo": {method: http.MethodDelete, pattern: "/api/appliance/upgrades/management"},
		"build_template/refresh":      {method: http.MethodPost, pattern: "/api/templates/refresh"},
		"set_appliance_upgrades":      {method: http.MethodPut, pattern: "/api/appliance/upgrades/settings", body: true},
		"change_management_cluster":   {method: http.MethodPost, pattern: "/api/setup", body: true, wrap: "settings"},
		"build_template":              {method: http.MethodPost, pattern: "/api/templates", body: true},
		ActionRollOut:                 {method: http.MethodPost, pattern: "/api/templates/{vmid}/rollout"},
		"delete_template":             {method: http.MethodDelete, pattern: "/api/templates/{vmid}"},
		"add_appliance_backup":        {method: http.MethodPost, pattern: "/api/appliance/backup-job"},
		ActionContinue + "/accept": {
			method: http.MethodPost, pattern: clusterPattern + "/upgrade-checks/accept", query: keyVersion,
		},
		"set_appliance_upgrades/management":       {method: http.MethodPut, pattern: "/api/appliance/upgrades/management", body: true},
		"set_appliance_upgrades/management_token": {method: http.MethodPost, pattern: "/api/appliance/upgrades/management/token"},
		"change_certificate/upload":               {method: http.MethodPut, pattern: certificatePattern, body: true},
		"change_certificate/installer":            {method: http.MethodDelete, pattern: certificatePattern},
		"change_certificate/self_signed":          {method: http.MethodPost, pattern: certificatePattern + "/self-signed"},
		"change_certificate/appliance_ca":         {method: http.MethodPost, pattern: certificatePattern + "/appliance-ca"},
		"change_certificate/address":              {method: http.MethodPut, pattern: certificatePattern + "/address", body: true},
		"change_certificate/acme":                 {method: http.MethodPut, pattern: certificatePattern + "/acme", body: true},
		"change_certificate/order":                {method: http.MethodPost, pattern: certificatePattern + "/acme/order"},
		ActionCredential:                          {method: http.MethodPut, pattern: clusterPattern + "/credentials/{purpose}", body: true},
		ActionCredential + "/undo":                {method: http.MethodDelete, pattern: clusterPattern + "/credentials/{purpose}"},
		ActionCredential + "/appliance":           {method: http.MethodPut, pattern: "/api/credentials/{purpose}", body: true},
		ActionCredential + "/appliance/undo":      {method: http.MethodDelete, pattern: "/api/credentials/{purpose}"},
		ActionCredential + "/target":              {method: http.MethodPut, pattern: targetKeyPattern, body: true},
		ActionCredential + "/target/undo":         {method: http.MethodDelete, pattern: targetKeyPattern},
		"change_management_cluster/backups":       {method: http.MethodPut, pattern: "/api/appliance/etcd-backups", body: true},
		"change_management_cluster/take_over":     {method: http.MethodPost, pattern: "/api/setup/take-over", body: true},
		"change_management_cluster/cancel":        {method: http.MethodPost, pattern: "/api/setup/cancel"},
		"change_management_cluster/state_passphrase": {
			method: http.MethodPut, pattern: "/api/setup/state-passphrase", body: true,
		},
		"change_management_cluster/spec_key": {method: http.MethodPost, pattern: "/api/appliance/spec-key/rotation"},
		"change_management_cluster/import":   {method: http.MethodPost, pattern: "/api/appliance/import", body: true},
		"recover_management_cluster/restore": {
			method: http.MethodPost, pattern: snapshotPattern + "/restore", body: true, snapshot: true,
			word: wordOverwrite, sent: true,
		},
		"recover_management_cluster/recreate": {
			method: http.MethodPost, pattern: snapshotPattern + "/recreate", body: true, snapshot: true, word: wordOverwrite,
		},
		"recover_management_cluster/recover": {
			method: http.MethodPost, pattern: "/api/appliance/etcd-backups/recover", body: true, word: wordOverwrite,
		},
		"remove_management_cluster": {
			method: http.MethodPost, pattern: "/api/setup/remove", body: true, word: "remove", sent: "remove",
		},
	}
)

func (a *Args) Canonical() (json.RawMessage, error) {
	c := *a
	if len(c.Body) > 0 {
		var body map[string]any
		if err := decodeOne(c.Body, &body); err != nil {
			return nil, err
		}
		raw, err := json.Marshal(body)
		if err != nil {
			return nil, fmt.Errorf("writing the settings: %w", err)
		}
		c.Body = raw
	}
	raw, err := json.Marshal(c)
	if err != nil {
		return nil, fmt.Errorf("writing the arguments: %w", err)
	}
	return raw, nil
}

func decodeOne(raw json.RawMessage, into any) error {
	d := json.NewDecoder(bytes.NewReader(raw))
	d.UseNumber()
	if err := d.Decode(into); err != nil {
		return fmt.Errorf("%w: the settings are not an object", ErrNoReplay)
	}
	return nil
}

func (a *Args) variant(action string) string {
	key := action
	if action == ActionSilence && a.Machine != "" || action == ActionRemove && a.Machine != "" {
		key += "/machine"
	}
	switch {
	case action != ActionCredential:
	case a.Target != "":
		key += "/target"
	case a.Cluster == "" && a.Namespace == "":
		key += "/appliance"
	}
	if a.Undo && action != ActionPause {
		key += "/undo"
	}
	if a.Step != "" {
		key += "/" + a.Step
	}
	if action == ActionCreate && a.fromSpec() {
		key += "/spec"
	}
	return key
}

func (a *Args) fromSpec() bool {
	var body map[string]json.RawMessage
	return json.Unmarshal(a.Body, &body) == nil && body["spec"] != nil
}

func ReplayRoutes() []string {
	routes := slices.Clone(accessRoutes)
	for key := range replays {
		routes = append(routes, replays[key].method+" "+replays[key].pattern)
	}
	slices.Sort(routes)
	return slices.Compact(routes)
}

func ReplayOf(action string, a *Args) (Replay, error) {
	if action == ActionChangeAccess {
		return accessReplay(a)
	}
	r, ok := replays[a.variant(action)]
	if !ok {
		return Replay{}, ErrNoReplay
	}
	vmid := ""
	if a.VMID > 0 {
		vmid = strconv.Itoa(a.VMID)
	}
	given := map[string]string{
		"namespace": a.Namespace, "name": a.Cluster, keyMachine: a.Machine, "backup": a.Backup,
		keyVersion: a.Version, "vmid": vmid, "purpose": a.Purpose, "target": a.Target, "plugin": a.Plugin,
	}
	if r.snapshot {
		given["name"] = a.Snapshot
	}
	out := Replay{Method: r.method, Route: r.method + " " + r.pattern, Values: map[string]string{}}
	parts := strings.Split(r.pattern, "/")
	for i, part := range parts {
		key, ok := strings.CutPrefix(part, "{")
		if !ok {
			continue
		}
		key = strings.TrimSuffix(key, "}")
		value := given[key]
		if value == "" || value == "." || value == ".." || strings.Contains(value, "/") {
			return Replay{}, fmt.Errorf("%w: %s is missing or not a name", ErrNoReplay, key)
		}
		out.Values[key] = value
		parts[i] = url.PathEscape(value)
	}
	out.Path = strings.Join(parts, "/")
	if r.query != "" {
		if given[r.query] == "" {
			return Replay{}, fmt.Errorf("%w: %s is missing", ErrNoReplay, r.query)
		}
		out.Path += "?" + url.Values{r.query: {given[r.query]}}.Encode()
	}
	if r.method == http.MethodPatch && r.pattern == clusterPattern && switchesCISOff(a.Body) {
		r.confirm = "name"
	}
	body, err := r.bodyOf(a, out.Values)
	if err != nil {
		return Replay{}, err
	}
	out.Body, out.Confirm = body, cmp.Or(r.word, out.Values[r.confirm])
	return out, nil
}

func switchesCISOff(settings json.RawMessage) bool {
	var body struct {
		Variables map[string]json.RawMessage `json:"variables"`
	}
	if json.Unmarshal(settings, &body) != nil {
		return false
	}
	v, ok := body.Variables["cis"]
	return ok && (string(v) == "false" || string(v) == "null")
}

func (r *replayed) bodyOf(a *Args, values map[string]string) (json.RawMessage, error) {
	body := map[string]any{}
	if len(a.Body) > 0 {
		if !r.body {
			return nil, fmt.Errorf("%w: it takes no settings", ErrNoReplay)
		}
		if err := decodeOne(a.Body, &body); err != nil {
			return nil, err
		}
	}
	if r.wrap != "" {
		body = map[string]any{r.wrap: body}
	}
	from := map[string]any{keyPaused: !a.Undo, keyVersion: a.Version, "snapshot": a.Snapshot, keyMachine: a.Machine}
	for _, field := range r.fill {
		if from[field] == "" {
			return nil, fmt.Errorf("%w: %s is missing", ErrNoReplay, field)
		}
		body[field] = from[field]
	}
	if r.confirm != "" {
		body["confirm"] = values[r.confirm]
	}
	if r.sent != nil {
		body["confirm"] = r.sent
	}
	if len(body) == 0 && !r.body {
		return nil, nil
	}
	raw, err := json.Marshal(body)
	if err != nil {
		return nil, fmt.Errorf("writing the settings: %w", err)
	}
	return raw, nil
}
