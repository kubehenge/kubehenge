package provisioner

import (
	"bytes"
	"cmp"
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/pbkdf2"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"slices"
	"strings"
	"time"

	clusterv1 "sigs.k8s.io/cluster-api/api/core/v1beta2"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/kubehenge/kubehenge/pkg/templates"
)

const (
	// RestoreWorkDir is where a restore keeps its files on a control-plane node: the snapshot, and
	// what it held back of the control plane while it was stopped.
	RestoreWorkDir = "/var/lib/kubehenge-restore"
	// RestoreSnapshotPath is where the restore reads the plain snapshot from on the node it restores.
	RestoreSnapshotPath = RestoreWorkDir + "/snapshot.db"

	// The transcoded snapshot is encrypted as openssl's enc reads it, since every node has openssl
	// and none has age. The iterations only slow guessing a password, and this one is random.
	opensslMagic      = "Salted__"
	opensslSaltSize   = 8
	opensslIterations = 10000
	opensslKeySize    = 32
	opensslPassword   = 32

	// serviceUmask is the umask systemd gives RKE2's and k3s's services.
	serviceUmask = "022"

	// restoreLockFile is held by the scripts that change etcd's data and by those that start it,
	// so that a start never runs under a restore script a cut-off call left running. It lies
	// outside RestoreWorkDir, which a restore removes.
	restoreLockFile = RestoreWorkDir + ".lock"
	// restoreLockWait is how long a script waits for it: the longest a step on a node may take.
	restoreLockWait = int(guestStepTimeout/time.Second) - 30
)

// restoreLock takes the lock for the rest of the script. Fd 9 is closed for long-running commands,
// so that none outlives the script holding it.
var restoreLock = fmt.Sprintf(`exec 9>%q
flock -w %d 9 || { echo "another restore script still runs on this node" >&2; exit 1; }
`, restoreLockFile, restoreLockWait)

// The pieces of the restore scripts. Each runs as root under bash, after restoreCommon.
const (
	restoreCommon = `set -euo pipefail
export PATH=/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin:/opt/rke2/bin:/var/lib/rancher/rke2/bin
work=` + RestoreWorkDir + `
umask 077
mkdir -p "$work"
wait_for() {
  local deadline=$((SECONDS + $1))
  shift
  until "$@"; do
    if ((SECONDS >= deadline)); then
      echo "timed out waiting for $*" >&2
      return 1
    fi
    sleep 2
  done
}
`

	// kubeadm runs the control plane as static pods: the kubelet stops them once their manifests
	// are gone. The controller manager and the scheduler stop too, so that none of them carries a
	// cache of the objects from before the restore.
	kubeadmStop = `mkdir -p "$work/manifests"
for m in etcd kube-apiserver kube-controller-manager kube-scheduler; do
  if [ -f "/etc/kubernetes/manifests/$m.yaml" ]; then
    mv "/etc/kubernetes/manifests/$m.yaml" "$work/manifests/"
  fi
done
stopped() { [ -z "$(crictl ps -q --name '^(etcd|kube-apiserver|kube-controller-manager|kube-scheduler)$')" ]; }
wait_for 300 stopped
echo "the control plane is stopped"
`

	// etcdutl comes from the etcd image the node already runs, so the restore writes the database
	// the version of etcd that will open it. The revision moves on past any a client saw before
	// and everything up to it reads as compacted, so every watch from before ends and its client
	// lists again, rather than taking the older revisions for news it already had.
	kubeadmEtcdSettings = `manifest="$work/manifests/etcd.yaml"
if [ ! -f "$manifest" ]; then
  echo "etcd is not stopped here: $manifest is missing" >&2
  exit 1
fi
flag() { sed -n "s/^ *- --$1=//p" "$manifest" | head -n 1; }
name=$(flag name)
peer=$(flag initial-advertise-peer-urls)
data=$(flag data-dir)
image=$(sed -n 's/^ *image: *//p' "$manifest" | head -n 1)
if [ -z "$name" ] || [ -z "$peer" ] || [ -z "$data" ] || [ -z "$image" ]; then
  echo "cannot read etcd's settings from $manifest" >&2
  exit 1
fi
`
	// A member's own database is a snapshot without the checksum a snapshot ends with, which
	// etcdutl is told to do without.
	kubeadmOwnDatabase = `if [ ! -f "$data/member/snap/db" ]; then
  echo "etcd has no database at $data/member/snap/db" >&2
  exit 1
fi
cp "$data/member/snap/db" "$work/snapshot.db"
skip=(--skip-hash-check)
`
	kubeadmFromSnapshot = `skip=()
`
	kubeadmRestoreDatabase = `rm -rf "$work/data"
# A run cut short leaves its container behind, whose name the next run needs.
ctr -n k8s.io container rm kubehenge-etcd-restore >/dev/null 2>&1 || true
ctr -n k8s.io run --rm --mount "type=bind,src=$work,dst=$work,options=rbind:rw" "$image" kubehenge-etcd-restore \
  etcdutl snapshot restore "$work/snapshot.db" --name "$name" --initial-cluster "$name=$peer" \
  --initial-advertise-peer-urls "$peer" --data-dir "$work/data" --bump-revision 1000000000 --mark-compacted "${skip[@]}" 9>&-
old="$data.before-restore-$(date -u +%Y%m%dT%H%M%SZ)"
mv "$data" "$old"
mv "$work/data" "$data"
touch "$work/restored"
echo "restored etcd into $data; its database from before is in $old"
`

	kubeadmStart = `for m in etcd kube-apiserver kube-controller-manager kube-scheduler; do
  if [ -f "$work/manifests/$m.yaml" ]; then
    mv "$work/manifests/$m.yaml" /etc/kubernetes/manifests/
  fi
done
ready() { kubectl --kubeconfig /etc/kubernetes/admin.conf --server https://127.0.0.1:6443 --tls-server-name kubernetes get --raw /readyz >/dev/null 2>&1; }
`

	// rke2-killall.sh stops the static pods, etcd among them, that stopping the service leaves.
	rke2Stop = `systemctl stop rke2-server
rke2-killall.sh >/dev/null
echo "RKE2 is stopped"
`
	k3sStop = `systemctl stop k3s
echo "k3s is stopped"
`

	// RKE2 and k3s refuse to reset a server that names another to join, so the server line leaves
	// the configuration for the reset alone. Their restore keeps the snapshot's revision, so the
	// snapshot it reads has its revision moved on already (bumpedEtcdSnapshot), and ends with the
	// checksum the restore checks. The server runs under the service's umask, not the script's:
	// its containerd and runc inherit it, and runc makes an etcd container's mount points with it, so
	// under 077 a CIS-hardened RKE2's etcd, which runs as the etcd user, cannot reach its data.
	rancherRestore = `config=/etc/rancher/%[1]s/config.yaml
if [ ! -f "$work/config.yaml" ]; then
  cp -p "$config" "$work/config.yaml"
fi
trap 'cp -p "$work/config.yaml" "$config"' EXIT
sed -i '/^server:/d' "$config"
(umask ` + serviceUmask + ` && %[1]s server --cluster-reset --cluster-reset-restore-path="$work/snapshot.db" --etcd-s3=false 9>&-)
touch "$work/restored"
echo "restored etcd from the snapshot"
`
	// Without a restore path, the reset keeps the server's own etcd data and makes it a cluster of
	// this one member.
	rancherReset = `config=/etc/rancher/%[1]s/config.yaml
if [ ! -f "$work/config.yaml" ]; then
  cp -p "$config" "$work/config.yaml"
fi
trap 'cp -p "$work/config.yaml" "$config"' EXIT
sed -i '/^server:/d' "$config"
(umask ` + serviceUmask + ` && %[1]s server --cluster-reset --etcd-s3=false 9>&-)
touch "$work/restored"
echo "reset etcd to this server alone"
`
	// The service starts without waiting: on a node of several that are all stopped, it would wait
	// for the others.
	rancherStart = `if [ -f "$work/config.yaml" ]; then
  cp -p "$work/config.yaml" /etc/rancher/%[1]s/config.yaml
fi
systemctl enable %[2]s >/dev/null 2>&1
systemctl start --no-block %[2]s
ready() { %[3]s get --raw /readyz >/dev/null 2>&1; }
`

	startWait = `wait_for 600 ready
rm -rf "$work"
echo "the API server is ready"
`
	startNoWait = `rm -f "$work/snapshot.db" "$work/snapshot.enc" "$work/restored"
echo "started the control plane"
`

	// fetchScript downloads the transcoded snapshot from a link, decrypts it and checks it against
	// the checksum the snapshot was stored with. The link, password and the target's CA, empty when
	// it has none, are set before it: a store with a CA of its own is one the node does not trust.
	fetchScript = `trust=()
if [ -n "$ca" ]; then
  printf '%%s\n' "$ca" >"$work/store-ca.pem"
  trust=(--cacert "$work/store-ca.pem")
fi
curl -fsS --retry 3 "${trust[@]}" --config - -o "$work/snapshot.enc" <<<"url = \"$url\""
rm -f "$work/store-ca.pem"
KUBEHENGE_PASSWORD="$password" openssl enc -d -aes-256-ctr -pbkdf2 -iter %d -md sha256 \
  -pass env:KUBEHENGE_PASSWORD -in "$work/snapshot.enc" -out "$work/snapshot.db"
rm -f "$work/snapshot.enc"
echo "$sha256  $work/snapshot.db" | sha256sum -c --quiet -
echo "fetched the snapshot: $(stat -c %%s "$work/snapshot.db") bytes"
`
	markerCheck = `test -e "$work/restored"
`
	// The kubelet starts no static pod whose manifest the stop moved away.
	kubeadmHold = `echo "the control plane stays stopped, its manifests in $work/manifests"
`
	// A disabled service stays stopped across a reboot. Start enables it again.
	rancherHold = `systemctl disable %[1]s >/dev/null 2>&1
echo "%[1]s stays stopped, also after a reboot"
`
	cleanScript = `rm -rf "$work"
`
)

// RestoreScripts are the bash scripts a restore runs as root on control-plane nodes.
type RestoreScripts struct {
	// Stop stops etcd and the API server. It runs on every control-plane node.
	Stop string
	// Restore restores etcd on one stopped node from RestoreSnapshotPath.
	Restore string
	// Reset makes etcd on one stopped node a cluster of that node alone. It keeps what it holds.
	Reset string
	// Start starts the control plane again and waits for its API server.
	Start string
	// StartNoWait starts it without waiting, as on nodes whose etcd has no quorum alone.
	StartNoWait string
	// Restored exits 0 once Restore has replaced the node's etcd database.
	Restored string
	// Clean removes what a restore that went no further than fetching left on the node.
	Clean string
	// Hold keeps a stopped node's control plane from starting again, a reboot included.
	Hold string
	// Bumps tells that Restore moves etcd's revision on itself. Where it does not, as with RKE2's
	// and k3s's restore, the node gets the snapshot with its revision moved on already.
	Bumps bool
}

// restoreScriptsFor are a distribution's restore scripts.
func restoreScriptsFor(d templates.Distribution) (RestoreScripts, error) {
	var stop, restore, reset, start, hold string
	switch d {
	case templates.Kubeadm:
		stop, start, hold = kubeadmStop, kubeadmStart, kubeadmHold
		restore = restoreLock + kubeadmEtcdSettings + kubeadmFromSnapshot + kubeadmRestoreDatabase
		reset = restoreLock + kubeadmEtcdSettings + kubeadmOwnDatabase + kubeadmRestoreDatabase
	case templates.RKE2:
		stop, hold = rke2Stop, fmt.Sprintf(rancherHold, "rke2-server")
		restore, reset = restoreLock+fmt.Sprintf(rancherRestore, "rke2"), restoreLock+fmt.Sprintf(rancherReset, "rke2")
		start = fmt.Sprintf(rancherStart, "rke2", "rke2-server", "kubectl --kubeconfig /etc/rancher/rke2/rke2.yaml")
	case templates.K3s:
		stop, hold = k3sStop, fmt.Sprintf(rancherHold, "k3s")
		restore, reset = restoreLock+fmt.Sprintf(rancherRestore, "k3s"), restoreLock+fmt.Sprintf(rancherReset, "k3s")
		start = fmt.Sprintf(rancherStart, "k3s", "k3s", "k3s kubectl")
	case templates.Talos:
	}
	if stop == "" {
		return RestoreScripts{}, fmt.Errorf("restoring etcd is not offered for %s clusters", d)
	}
	return RestoreScripts{
		Stop:        script(stop),
		Restore:     script(restore),
		Reset:       script(reset),
		Start:       script(start + startWait),
		StartNoWait: script(restoreLock + start + startNoWait),
		Restored:    script(restoreLock + markerCheck),
		Clean:       script(cleanScript),
		Hold:        script(hold),
		Bumps:       d == templates.Kubeadm,
	}, nil
}

// script makes a script whole. Its body is one group with nothing on its standard input, so that
// bash reads all of it before running any, and no command inside reads the script itself, which
// reaches bash on its standard input.
func script(body string, vars ...string) string {
	var sb strings.Builder
	for i := 0; i+1 < len(vars); i += 2 {
		fmt.Fprintf(&sb, "%s=%s\n", vars[i], shellQuote(vars[i+1]))
	}
	sb.WriteString("{\n")
	sb.WriteString(restoreCommon)
	sb.WriteString(body)
	sb.WriteString("} </dev/null\n")
	return sb.String()
}

// shellQuote quotes s for bash as one word, taken literally.
func shellQuote(s string) string {
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}

// fetchScriptFor downloads a transcoded snapshot from link onto a node, trusting the store by ca
// when it is set, and checks it.
func fetchScriptFor(link, password, sum, ca string) string {
	return script(fmt.Sprintf(fetchScript, opensslIterations), "url", link, "password", password, "sha256", sum, "ca", ca)
}

// newRestorePassword is the password a snapshot is transcoded with for one restore.
func newRestorePassword() (string, error) {
	b := make([]byte, opensslPassword)
	if _, err := rand.Read(b); err != nil {
		return "", fmt.Errorf("making a password: %w", err)
	}
	return base64.RawURLEncoding.EncodeToString(b), nil
}

// opensslSeal encrypts r as "openssl enc -aes-256-ctr -pbkdf2 -iter 10000 -md sha256" does, as it
// is read.
func opensslSeal(r io.Reader, password string) (io.Reader, error) {
	salt := make([]byte, opensslSaltSize)
	if _, err := rand.Read(salt); err != nil {
		return nil, fmt.Errorf("making a salt: %w", err)
	}
	stream, err := opensslStream(password, salt)
	if err != nil {
		return nil, err
	}
	header := append([]byte(opensslMagic), salt...)
	return io.MultiReader(bytes.NewReader(header), cipher.StreamReader{S: stream, R: r}), nil
}

// opensslStream is the AES-256-CTR stream openssl's enc derives from a password and salt with
// PBKDF2: the key, then the counter's start.
func opensslStream(password string, salt []byte) (cipher.Stream, error) {
	keyIV, err := pbkdf2.Key(sha256.New, password, salt, opensslIterations, opensslKeySize+aes.BlockSize)
	if err != nil {
		return nil, fmt.Errorf("deriving the key: %w", err)
	}
	block, err := aes.NewCipher(keyIV[:opensslKeySize])
	if err != nil {
		return nil, fmt.Errorf("deriving the key: %w", err)
	}
	return cipher.NewCTR(block, keyIV[opensslKeySize:]), nil
}

// EtcdRestorePlan is how a cluster's etcd is restored from a snapshot by hand, step by step, for
// a management cluster that does not restore through the guest agent.
type EtcdRestorePlan struct {
	// Snapshot is nil for a reset to a control-plane machine's own etcd.
	Snapshot     *EtcdSnapshot `json:"snapshot,omitempty"`
	Distribution string        `json:"distribution"`
	Steps        []RestoreStep `json:"steps"`
	// Replaced are the control-plane machines Cluster API makes again, empty for a cluster of one.
	Replaced []string `json:"replaced,omitempty"`
}

// RestoreStep is one step of a restore by hand: a command and where it runs.
type RestoreStep struct {
	Title string `json:"title"`
	// Where is the management cluster, or the control-plane nodes the command runs on as root.
	Where   string `json:"where"`
	Command string `json:"command"`
}

// RestoreNode is a control-plane machine of a cluster and the node it runs.
type RestoreNode struct {
	Machine string
	Node    string
	VMID    int64
	// Address is where a Talos node serves its API.
	Address string

	object *clusterv1.Machine
}

// controlPlaneMachines lists a cluster's control-plane machines that are not being deleted, by
// name.
func controlPlaneMachines(ctx context.Context, c client.Reader, cluster *clusterv1.Cluster) ([]RestoreNode, error) {
	var machines clusterv1.MachineList
	err := c.List(ctx, &machines, client.InNamespace(cluster.Namespace),
		client.MatchingLabels{clusterv1.ClusterNameLabel: cluster.Name}, client.HasLabels{clusterv1.MachineControlPlaneLabel})
	if err != nil {
		return nil, fmt.Errorf("listing the control-plane machines: %w", err)
	}
	var out []RestoreNode
	for i := range machines.Items {
		m := &machines.Items[i]
		if m.DeletionTimestamp.IsZero() {
			out = append(out, RestoreNode{Machine: m.Name, Node: m.Status.NodeRef.Name, object: m})
		}
	}
	slices.SortFunc(out, func(a, b RestoreNode) int { return strings.Compare(a.Machine, b.Machine) })
	return out, nil
}

// controlPlaneNodes are controlPlaneMachines with their VMs.
func controlPlaneNodes(ctx context.Context, c client.Reader, cluster *clusterv1.Cluster) ([]RestoreNode, error) {
	nodes, err := controlPlaneMachines(ctx, c, cluster)
	if err != nil {
		return nil, err
	}
	for i := range nodes {
		if _, nodes[i].VMID, err = proxmoxMachineOf(ctx, c, nodes[i].object); err != nil {
			return nil, err
		}
	}
	return nodes, nil
}

// PlanEtcdRestore writes out the steps that restore a cluster's etcd from a snapshot by hand, the
// snapshot downloaded onto its first control-plane node. Where the node's restore keeps the
// snapshot's revision, etcdutl moves it on first, as the controller does.
func PlanEtcdRestore(ctx context.Context, c client.Reader, cluster *clusterv1.Cluster, snapshot *EtcdSnapshot) (*EtcdRestorePlan, error) {
	if err := Restorable(cluster, snapshot); err != nil {
		return nil, err
	}
	if isTalos(cluster) {
		return planTalosRestore(ctx, c, cluster, snapshot)
	}
	scripts, err := restoreScriptsFor(distributionOf(cluster))
	if err != nil {
		return nil, err
	}
	nodes, err := controlPlaneMachines(ctx, c, cluster)
	if err != nil {
		return nil, err
	}
	if len(nodes) == 0 {
		return nil, errors.New("the cluster has no control-plane machines")
	}
	names := make([]string, len(nodes))
	for i, n := range nodes {
		names[i] = cmp.Or(n.Node, n.Machine)
	}
	first := names[0]
	plan := &EtcdRestorePlan{Snapshot: snapshot, Distribution: string(distributionOf(cluster))}
	patch := fmt.Sprintf("kubectl --namespace %s patch cluster %s --type merge --patch ", cluster.Namespace, cluster.Name)
	plan.Steps = append(plan.Steps,
		pauseStep(patch),
		RestoreStep{"Stop etcd and the API server", strings.Join(names, ", "), asRoot(scripts.Stop)},
	)
	if scripts.Bumps {
		plan.Steps = append(plan.Steps, RestoreStep{
			"Copy the snapshot to " + RestoreSnapshotPath + " as root and check it", first,
			fmt.Sprintf("echo '%s  %s' | sudo sha256sum -c -", snapshot.SHA256, RestoreSnapshotPath),
		})
	} else {
		// The restore checks the checksum the bumped snapshot ends with, so the copy needs no other.
		const here = "a machine with the snapshot and etcdutl"
		plan.Steps = append(plan.Steps,
			RestoreStep{"Save the snapshot as snapshot.db and check it", here, fmt.Sprintf("echo '%s  snapshot.db' | sha256sum -c -", snapshot.SHA256)},
			RestoreStep{
				"Move the snapshot's revision on, so that the cluster's clients list again", here,
				fmt.Sprintf("etcdutl snapshot restore snapshot.db --data-dir restored --bump-revision %d --mark-compacted && "+
					"openssl dgst -sha256 -binary restored/member/snap/db | cat restored/member/snap/db - > snapshot.db && rm -r restored", etcdRevisionBump),
			},
			RestoreStep{"Copy snapshot.db to the node and put it in place as root", first, "sudo install -D -m 600 snapshot.db " + RestoreSnapshotPath},
		)
	}
	plan.Steps = append(plan.Steps,
		RestoreStep{"Restore etcd from the snapshot", first, asRoot(scripts.Restore)},
		RestoreStep{startControlPlane, first, asRoot(scripts.Start)},
	)
	if len(nodes) > 1 {
		for _, n := range nodes[1:] {
			plan.Replaced = append(plan.Replaced, n.Machine)
		}
		plan.Steps = append(plan.Steps, replaceStep(cluster, plan.Replaced))
	}
	plan.Steps = append(plan.Steps, resumeStep(patch))
	return plan, nil
}

// onManagement is where a plan's kubectl steps run.
const onManagement = "the management cluster"

const (
	startControlPlane = "Start the control plane"
	waitForEtcd       = "Wait until etcd is Preparing"
)

// pauseStep keeps Cluster API from replacing machines while etcd is restored by hand, and
// resumeStep hands the cluster back to it. The argument patch is the kubectl command that patches the Cluster.
func pauseStep(patch string) RestoreStep {
	return RestoreStep{"Pause the cluster", onManagement, patch + `'{"spec":{"paused":true}}'`}
}

func resumeStep(patch string) RestoreStep {
	return RestoreStep{"Resume the cluster", onManagement, patch + `'{"spec":{"paused":false}}'`}
}

// replaceStep deletes the control-plane machines whose etcd belongs to the cluster from before.
func replaceStep(cluster *clusterv1.Cluster, machines []string) RestoreStep {
	return RestoreStep{
		"Replace the other control-plane machines", onManagement,
		fmt.Sprintf("kubectl --namespace %s delete machine --wait=false %s", cluster.Namespace, strings.Join(machines, " ")),
	}
}

// PlanControlPlaneReset writes out the steps that reset a cluster's etcd to one control-plane
// machine's own by hand, and replace the others, for a management cluster that does not restore
// through the guest agent: the way out of a roll that stalled with the only old control plane and
// its successor each waiting for the other's etcd member.
func PlanControlPlaneReset(ctx context.Context, c client.Reader, cluster *clusterv1.Cluster, keep string) (*EtcdRestorePlan, error) {
	nodes, err := controlPlaneMachines(ctx, c, cluster)
	if err != nil {
		return nil, err
	}
	i := slices.IndexFunc(nodes, func(n RestoreNode) bool { return n.Machine == keep })
	if i < 0 {
		return nil, fmt.Errorf("%s is not one of the cluster's control-plane machines, or is being deleted", keep)
	}
	kept := nodes[i]
	var others []string
	for _, n := range nodes {
		if n.Machine != keep {
			others = append(others, n.Machine)
		}
	}
	plan := &EtcdRestorePlan{Distribution: string(distributionOf(cluster)), Replaced: others}
	patch := fmt.Sprintf("kubectl --namespace %s patch cluster %s --type merge --patch ", cluster.Namespace, cluster.Name)
	plan.Steps = append(plan.Steps, pauseStep(patch))
	if isTalos(cluster) {
		address := machineAddress(kept.object)
		if address == "" {
			return nil, fmt.Errorf("control-plane machine %s has no address yet", keep)
		}
		const here = "a machine that reaches the node's Talos API"
		talosctl := "talosctl --talosconfig talosconfig --nodes " + address
		plan.Steps = append(plan.Steps,
			RestoreStep{
				"Write the cluster's talosconfig", onManagement,
				fmt.Sprintf("kubectl --namespace %s get secret %s --output jsonpath='{.data.%s}' | base64 --decode > talosconfig",
					cluster.Namespace, TalosconfigSecret(cluster.Name), TalosconfigKey),
			},
			RestoreStep{"Copy the node's etcd", here, talosctl + " etcd snapshot db.snapshot"},
			RestoreStep{"Wipe etcd on the node (it reboots)", here, talosctl + " reset --graceful=false --reboot --system-labels-to-wipe=EPHEMERAL"},
			RestoreStep{waitForEtcd, here, talosctl + " service etcd"},
			RestoreStep{"Bootstrap etcd from the copy", here, talosctl + " bootstrap --recover-from=db.snapshot"},
		)
	} else {
		scripts, err := restoreScriptsFor(distributionOf(cluster))
		if err != nil {
			return nil, err
		}
		names := make([]string, len(nodes))
		for j, n := range nodes {
			names[j] = cmp.Or(n.Node, n.Machine)
		}
		where := cmp.Or(kept.Node, kept.Machine)
		plan.Steps = append(plan.Steps,
			RestoreStep{"Stop etcd and the API server where they run", strings.Join(names, ", "), asRoot(scripts.Stop)},
			RestoreStep{"Reset etcd to this node", where, asRoot(scripts.Reset)},
			RestoreStep{startControlPlane, where, asRoot(scripts.Start)},
		)
	}
	if len(others) > 0 {
		plan.Steps = append(plan.Steps, replaceStep(cluster, others))
	}
	plan.Steps = append(plan.Steps, resumeStep(patch))
	return plan, nil
}

// asRoot is a script as a command to paste into a shell on a node.
func asRoot(s string) string {
	return "sudo bash <<'KUBEHENGE'\n" + s + "KUBEHENGE"
}

// Restorable refuses a snapshot a cluster cannot be restored from: one of another distribution, or
// of another Kubernetes minor, whose objects the cluster's API server may not read, and one without
// a SHA-256 in lower-case hex. The checksum comes from the store's metadata, which anyone holding
// the store's keys can write, and goes into the commands a restore runs as root on the nodes.
func Restorable(cluster *clusterv1.Cluster, s *EtcdSnapshot) error {
	if !isDigest(s.SHA256) {
		return fmt.Errorf("snapshot %s has no SHA-256 of 64 lowercase hexadecimal digits to check it by", s.Name)
	}
	if d := string(distributionOf(cluster)); s.Distribution != "" && s.Distribution != d {
		return fmt.Errorf("snapshot %s is from a %s cluster, not %s", s.Name, s.Distribution, d)
	}
	want, known := kubernetesMinor(s.KubernetesVersion)
	if !known {
		return nil
	}
	if have, ok := kubernetesMinor(cluster.Spec.Topology.Version); !ok || have != want {
		return fmt.Errorf("snapshot %s is from Kubernetes v1.%d, not %s. Choose one from the same minor version",
			s.Name, want, cluster.Spec.Topology.Version)
	}
	return nil
}
