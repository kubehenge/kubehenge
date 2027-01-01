#!/bin/sh
# Throwaway proof for a shared services cluster. workload-cluster.sh sources it.
# shellcheck disable=SC2154,SC2016,SC2310,SC2311,SC2250,SC2248 # the lane's variables, jq's, and parts that read a failure as a finding.

proof_busybox=public.ecr.aws/docker/library/busybox:1.37.0@sha256:5b0da975d434fb4475a57a353c505122dffbe8b066b7414a3a4391e20bc41028
proof_signed=registry.k8s.io/kube-scheduler:v1.34.0@sha256:8fbe6d18415c8af9b31e177f6e444985f3a87349e083fe6eadd36753dddb17ff
proof_zot_image=ghcr.io/project-zot/zot:v2.1.24@sha256:d8e106547699efc16c0267d7ff29efd7b17d93ecfc8c3b4d76437c2a690d9030
proof_fresh=public.ecr.aws/docker/library/alpine:3.22@sha256:49340b346798875b5592e5d420241f2f9cfba5f47e62ebb1446a1b34734e898f
proof_all=${KUBEHENGE_E2E_SERVICES_PROOF_ALL:-}
proof_modes=healthy
proof_pulling=${proof_fresh}
[ -z "${proof_all}" ] || { proof_modes='healthy off blackhole slow 500 507' proof_pulling=${proof_busybox}; }
proof_zot_port=32380
proof_echo_port=32381
proof_mirror_port=8947
proof_dead=192.0.2.1
proof_talos_mirrored=

proof_say() {
    printf 'PROOF %s: %s = %s\n' "$1" "$2" "$3" | tee -a "${proof_out}"
}

proof_url_host() {
    case $1 in
        *:*) printf '[%s]' "$1" ;;
        *) printf '%s' "$1" ;;
    esac
}

proof_cert() {
    openssl req -new -newkey ec -pkeyopt ec_paramgen_curve:P-256 -nodes -subj "/CN=$1" \
        -keyout "${proof_dir}/$1.key" -out "${proof_dir}/$1.csr" 2> /dev/null
    printf 'subjectAltName = %s\nextendedKeyUsage = serverAuth\nauthorityKeyIdentifier = keyid\n' "$2" > "${proof_dir}/$1.san"
    openssl x509 -req -in "${proof_dir}/$1.csr" -CA "${proof_dir}/ca.crt" -CAkey "${proof_dir}/ca.key" -CAcreateserial \
        -days 2 -extfile "${proof_dir}/$1.san" -out "${proof_dir}/$1.crt" 2> /dev/null
}

proof_start() {
    ("$2") &
    proof_pid=$!
    (sleep "$1" && kill "${proof_pid}") > /dev/null 2>&1 &
    proof_dog=$!
}

proof_finish() {
    if ! wait "$1"; then
        proof_say "$3" "part" "could not run, see the job log"
        proof_broken="${proof_broken} $3"
    fi
    kill "$2" 2> /dev/null || true
}

proof_run() {
    proof_start "$2" "$3"
    proof_finish "${proof_pid}" "${proof_dog}" "$1"
}

proof_security='securityContext:
        allowPrivilegeEscalation: false
        capabilities:
          drop: [ALL]'
proof_pod_security='securityContext:
    runAsNonRoot: true
    runAsUser: 65532
    fsGroup: 65532
    seccompProfile:
      type: RuntimeDefault'

proof_setup() {
    proof_dir=${work}/proof
    mkdir -p "${proof_dir}"
    proof_machine=$(kubectl -n "${ns}" get machines -l "cluster.x-k8s.io/cluster-name=${name},cluster.x-k8s.io/deployment-name" -o json |
        jq -r '[.items[] | select(.status.nodeRef.name != null)][0].metadata.name')
    proof_machine_json=$(kubectl -n "${ns}" get machine "${proof_machine}" -o json)
    proof_node=$(printf '%s' "${proof_machine_json}" | jq -r .status.nodeRef.name)
    proof_node_ip=$(printf '%s' "${proof_machine_json}" | jq -r '[.status.addresses[] | select(.type == "InternalIP")][0].address')
    proof_zot=$(proof_url_host "${proof_node_ip}"):${proof_zot_port}
    proof_mirror=$(proof_url_host "${KUBEHENGE_E2E_OIDC_ADDRESS}"):${proof_mirror_port}
    openssl req -x509 -newkey ec -pkeyopt ec_paramgen_curve:P-256 -nodes -days 2 -subj /CN=kubehenge-proof-ca \
        -addext keyUsage=critical,keyCertSign,cRLSign \
        -keyout "${proof_dir}/ca.key" -out "${proof_dir}/ca.crt" 2> /dev/null
    proof_cert zot "IP:${proof_node_ip}"
    proof_cert mirror "IP:${KUBEHENGE_E2E_OIDC_ADDRESS}"
    proof_cert store "IP:127.0.0.1"
    proof_programs
    proof_api=${endpoint_host}
    new_namespace wl e2e-proof
}

proof_programs() {
    cat > "${proof_dir}/mirror.py" << 'EOF'
import http.server, socket, ssl, sys, time, urllib.error, urllib.request

mode, port, cert, key, upstream, ca = sys.argv[1:7]
port = int(port)
if mode == "blackhole":
    # A listener whose accept queue is full drops every new SYN.
    listener = socket.socket()
    listener.setsockopt(socket.SOL_SOCKET, socket.SO_REUSEADDR, 1)
    listener.bind(("0.0.0.0", port))
    listener.listen(0)
    held = []
    for _ in range(4):
        client = socket.socket()
        client.setblocking(False)
        client.connect_ex(("127.0.0.1", port))
        held.append(client)
    time.sleep(3600)

verify = ssl.create_default_context(cafile=ca)


class Handler(http.server.BaseHTTPRequestHandler):
    def do_GET(self):
        if mode in ("500", "507"):
            self.send_response(int(mode))
            self.send_header("Content-Length", "0")
            self.end_headers()
            return
        headers = {k: self.headers[k] for k in ("Accept", "Range") if self.headers[k]}
        request = urllib.request.Request(upstream + self.path, method=self.command, headers=headers)
        try:
            answer = urllib.request.urlopen(request, context=verify, timeout=300)
        except urllib.error.HTTPError as error:
            answer = error
        except OSError as error:
            self.log_message("relay failed: %s", error)
            self.send_error(502)
            return
        self.send_response(answer.code)
        for name in ("Content-Type", "Content-Length", "Content-Range", "Docker-Content-Digest", "Docker-Distribution-Api-Version"):
            if answer.headers.get(name):
                self.send_header(name, answer.headers[name])
        self.end_headers()
        while self.command == "GET":
            chunk = answer.read(4096 if mode == "slow" else 65536)
            if not chunk:
                break
            self.wfile.write(chunk)
            if mode == "slow":
                time.sleep(len(chunk) / 16384)

    do_HEAD = do_GET


server = http.server.ThreadingHTTPServer(("0.0.0.0", port), Handler)
context = ssl.SSLContext(ssl.PROTOCOL_TLS_SERVER)
context.load_cert_chain(cert, key)
server.socket = context.wrap_socket(server.socket, server_side=True, do_handshake_on_connect=False)
server.serve_forever()
EOF
    cat > "${proof_dir}/fetch.py" << 'EOF'
import hashlib, json, re, ssl, sys, time, urllib.error, urllib.parse, urllib.request

zot, ca, listing, deadline = sys.argv[1], sys.argv[2], sys.argv[3], time.time() + int(sys.argv[4])
verify = ssl.create_default_context(cafile=ca)
ACCEPT = ", ".join((
    "application/vnd.oci.image.index.v1+json",
    "application/vnd.docker.distribution.manifest.list.v2+json",
    "application/vnd.oci.image.manifest.v1+json",
    "application/vnd.docker.distribution.manifest.v2+json",
))
ENDPOINTS = {"docker.io": "registry-1.docker.io"}
PER_IMAGE, BUDGET = 100 << 20, 1500 << 20
tokens = {}


def parse(ref):
    name, digest = ref.split("@")
    name = re.sub(r":[^/:]+$", "", name)
    first = name.split("/")[0]
    if "/" not in name or not ("." in first or ":" in first):
        name = "docker.io/" + (name if "/" in name else "library/" + name)
    host, repo = name.split("/", 1)
    return host, repo, digest


def upstream(host, repo, digest):
    url = f"https://{ENDPOINTS.get(host, host)}/v2/{repo}/manifests/{digest}"
    for _ in range(2):
        headers = {"Accept": ACCEPT}
        if (host, repo) in tokens:
            headers["Authorization"] = "Bearer " + tokens[host, repo]
        try:
            with urllib.request.urlopen(urllib.request.Request(url, headers=headers), timeout=30) as answer:
                return answer.read()
        except urllib.error.HTTPError as error:
            challenge = dict(re.findall(r'(\w+)="([^"]*)"', error.headers.get("Www-Authenticate", "")))
            if error.code != 401 or "realm" not in challenge:
                raise
            query = urllib.parse.urlencode({k: v for k, v in challenge.items() if k in ("service", "scope")})
            with urllib.request.urlopen(challenge["realm"] + "?" + query, timeout=30) as answer:
                granted = json.load(answer)
            tokens[host, repo] = granted.get("token") or granted["access_token"]
    raise OSError("the upstream refused its own token")


def through(path, keep):
    hasher, body = hashlib.sha256(), b""
    request = urllib.request.Request(f"https://{zot}/v2/{path}", headers={"Accept": ACCEPT})
    with urllib.request.urlopen(request, context=verify, timeout=120) as answer:
        while chunk := answer.read(1 << 20):
            if time.time() > deadline:
                raise TimeoutError("the part's time ran out")
            hasher.update(chunk)
            if keep:
                body += chunk
        return "sha256:" + hasher.hexdigest(), body, answer.headers.get("Content-Type", "")


def child(manifest):
    for entry in manifest.get("manifests", []):
        platform = entry.get("platform", {})
        if platform.get("os") == "linux" and platform.get("architecture") == "amd64":
            return entry["digest"]
    return None


sized, failed, seen = [], [], set()
for ref in open(listing).read().split():
    host, repo, digest = parse(ref)
    if (host, repo, digest) in seen:
        continue
    seen.add((host, repo, digest))
    try:
        top = json.loads(upstream(host, repo, digest))
        below = child(top)
        manifest = json.loads(upstream(host, repo, below)) if below else top
        size = manifest["config"]["size"] + sum(layer["size"] for layer in manifest["layers"])
        sized.append((size, host, repo, digest, below))
    except (OSError, KeyError, ValueError) as error:
        print(f"source-unread {host}/{repo}@{digest} {error}", flush=True)

same, docker, differ, large, late, total = 0, 0, [], 0, 0, 0
for size, host, repo, digest, below in sorted(sized, key=lambda item: item[0]):
    name = f"{host}/{repo}@{digest}"
    if size > PER_IMAGE or total + size > BUDGET:
        large += 1
        continue
    if time.time() > deadline:
        late += 1
        continue
    total += size
    try:
        got, body, kind = through(f"{host}/{repo}/manifests/{digest}", True)
        wrong = [] if got == digest else [digest]
        if below:
            got, body, _ = through(f"{host}/{repo}/manifests/{below}", True)
            wrong += [] if got == below else [below]
        manifest = json.loads(body)
        for blob in [manifest["config"]] + manifest["layers"]:
            got, _, _ = through(f"{host}/{repo}/blobs/{blob['digest']}", False)
            wrong += [] if got == blob["digest"] else [blob["digest"]]
        if wrong:
            differ.append(name)
        else:
            same += 1
            docker += "vnd.docker." in kind
        print(f"{'differs' if wrong else 'same'} {name} {kind} {size}", flush=True)
    except (OSError, KeyError, ValueError) as error:
        failed.append(name)
        print(f"failed {name} {error}", flush=True)
print(f"SUMMARY {same} same digest ({docker} of them Docker media types), {len(differ)} differ, "
      f"{len(failed)} failed, {large} left out as too large, {late} not reached")
for name in (differ + failed)[:8]:
    print("WRONG " + name)
EOF
}

proof_zot_up() {
    jq -n '{distSpecVersion: "1.1.1", storage: {rootDirectory: "/var/lib/registry"},
        http: {address: "0.0.0.0", port: "5000", compat: ["docker2s2"], tls: {cert: "/etc/zot/tls.crt", key: "/etc/zot/tls.key"}},
        log: {level: "info"},
        extensions: {sync: {enable: true, registries: [
            {"docker.io": "https://index.docker.io", "quay.io": "https://quay.io", "ghcr.io": "https://ghcr.io",
             "registry.k8s.io": "https://registry.k8s.io", "gcr.io": "https://gcr.io", "public.ecr.aws": "https://public.ecr.aws"}
            | to_entries[] | {urls: [.value], onDemand: true, tlsVerify: true, stream: true, manifestCheckTimeout: "10s",
                content: [{prefix: "**", destination: ("/" + .key)}]}]}}}' > "${proof_dir}/config.json"
    wl -n e2e-proof create secret generic zot --from-file=config.json="${proof_dir}/config.json" \
        --from-file=tls.crt="${proof_dir}/zot.crt" --from-file=tls.key="${proof_dir}/zot.key"
    wl -n e2e-proof apply -f - << EOF
apiVersion: v1
kind: Pod
metadata:
  name: zot
  labels: {app: zot}
spec:
  ${proof_pod_security}
  containers:
    - name: zot
      image: ${proof_zot_image}
      args: [serve, /etc/zot/config.json]
      resources:
        requests: {cpu: 50m, memory: 64Mi}
        limits: {memory: 768Mi}
      ${proof_security}
      volumeMounts:
        - {name: config, mountPath: /etc/zot}
        - {name: store, mountPath: /var/lib/registry}
        - {name: tmp, mountPath: /tmp}
  volumes:
    - name: config
      secret: {secretName: zot}
    - name: store
      emptyDir: {sizeLimit: 5Gi}
    - name: tmp
      emptyDir: {}
---
apiVersion: v1
kind: Service
metadata:
  name: zot
spec:
  type: NodePort
  selector: {app: zot}
  ports:
    - {port: 5000, nodePort: ${proof_zot_port}}
EOF
    if wl -n e2e-proof wait --for=condition=Ready pod/zot --timeout=4m &&
        curl -sS --fail --cacert "${proof_dir}/ca.crt" --retry 12 --retry-all-errors --retry-delay 5 --max-time 10 -o /dev/null "https://${proof_zot}/v2/"; then
        proof_say 1 "zot with the design's settings starts and answers over TLS" yes
    else
        proof_say 1 "zot with the design's settings starts and answers over TLS" no
        wl -n e2e-proof logs pod/zot --tail=40 || true
    fi
}

proof_images() {
    {
        grep -ohE '[a-z0-9./_-]+(:[A-Za-z0-9_.-]+)?@sha256:[0-9a-f]{64}' "$(dirname "$0")/../../charts/kubehenge/values.yaml"
        wl get pods -A -o json | jq -r '.items[].spec | (.initContainers // [])[], .containers[] | .image | select(contains("@sha256:"))'
    } | grep / | sort -u > "${proof_dir}/images"
    python3 -I "${proof_dir}/fetch.py" "${proof_zot}" "${proof_dir}/ca.crt" "${proof_dir}/images" 420 > "${proof_dir}/images.txt"
    echo "-- fetch.py"
    cat "${proof_dir}/images.txt"
    proof_summary=$(sed -n 's/^SUMMARY //p' "${proof_dir}/images.txt")
    proof_say 1 "pinned images fetched through zot and compared with the source" "${proof_summary}"
    sed -n 's/^WRONG //p' "${proof_dir}/images.txt" | while read -r wrong; do
        proof_say 1 "not the same through zot" "${wrong}"
    done
}

proof_mirror_stop() {
    [ ! -s "${proof_dir}/mirror.pid" ] || kill "$(cat "${proof_dir}/mirror.pid")" 2> /dev/null || true
    rm -f "${proof_dir}/mirror.pid"
    sleep 1
}

proof_mirror_mode() {
    proof_mirror_stop
    : > "${proof_dir}/mirror.log"
    [ "$1" != off ] || return 0
    python3 -I "${proof_dir}/mirror.py" "$1" "${proof_mirror_port}" "${proof_dir}/mirror.crt" "${proof_dir}/mirror.key" \
        "https://${proof_zot}" "${proof_dir}/ca.crt" > /dev/null 2> "${proof_dir}/mirror.log" &
    echo "$!" > "${proof_dir}/mirror.pid"
    sleep 2
}

proof_mirror_log() {
    echo "-- the relay's log"
    head -n 100 "${proof_dir}/mirror.log"
}

proof_mirror_saw() {
    awk '/HTTP\/[0-9.]+" [0-9]+/ { n[$(NF - 1)]++ } END { for (c in n) printf "%d times %s, ", n[c], c }' "${proof_dir}/mirror.log" |
        sed 's/, $//' | grep . || printf 'no answered request'
}

proof_on_node() {
    proof_script=$(printf 'PATH=$PATH:/usr/local/bin\n%s' "$1" | base64 -w0)
    on_machines "${proof_machine}" "echo ${proof_script} | base64 -d | sh"
}

proof_crictl='crictl() { command crictl "$@"; }
[ ! -x /var/lib/rancher/rke2/bin/crictl ] || crictl() { CRI_CONFIG_FILE=/var/lib/rancher/rke2/agent/etc/crictl.yaml /var/lib/rancher/rke2/bin/crictl "$@"; }
! command -v k3s > /dev/null || crictl() { k3s crictl "$@"; }'

proof_pulled() {
    proof_took=$(proof_on_node 'cat /tmp/kubehenge-proof.pull 2>/dev/null') && [ -n "${proof_took}" ]
}

proof_pull() {
    proof_took=
    if [ "${distribution}" = talos ]; then
        timeout 30 talosctl --talosconfig "${work}/talosconfig" -e "${proof_node_ip}" -n "${proof_node_ip}" image remove "$1" > /dev/null 2>&1 || true
        proof_from=$(date +%s%N)
        if timeout 240 talosctl --talosconfig "${work}/talosconfig" -e "${proof_node_ip}" -n "${proof_node_ip}" image pull "$1" > "${proof_dir}/pull.log" 2>&1; then
            proof_took=ok
        else
            proof_took="failed ($(tail -n 1 "${proof_dir}/pull.log" | head -c 300))"
        fi
        proof_took="${proof_took} after $((($(date +%s%N) - proof_from) / 1000000)) ms"
        return 0
    fi
    proof_on_node "${proof_crictl}
rm -f /tmp/kubehenge-proof.pull
crictl rmi $1 > /dev/null 2>&1
cat > /tmp/kubehenge-proof.sh << 'PULL'
${proof_crictl}
from=\$(date +%s%N)
result=ok
crictl --timeout 240s pull $1 > /tmp/kubehenge-proof.log 2>&1 || result=failed
echo \"\$result after \$(((\$(date +%s%N) - from) / 1000000)) ms\" > /tmp/kubehenge-proof.pull
PULL
nohup sh /tmp/kubehenge-proof.sh > /dev/null 2>&1 &" || return 1
    proof_until=$(($(date +%s) + 260))
    until proof_pulled; do
        if [ "$(date +%s)" -ge "${proof_until}" ]; then
            proof_took="no end within 260 s"
            return 0
        fi
        sleep 3
    done
}

proof_scenarios() {
    for proof_mode in ${proof_modes}; do
        proof_mirror_mode "${proof_mode}"
        if [ "${proof_mode}" = blackhole ]; then
            proof_code=0
            curl -sk --connect-timeout 3 -o /dev/null "https://${proof_mirror}/v2/" || proof_code=$?
            proof_say 2 "black hole in force (curl exit 28 is a dropped connect)" "curl exit ${proof_code}"
        fi
        proof_pull "${proof_pulling}"
        proof_saw=$(proof_mirror_saw)
        proof_say 2 "fresh pull, mirror ${proof_mode}$1" "${proof_took}; mirror answered: ${proof_saw}"
        proof_mirror_log
    done
    proof_mirror_mode healthy
}

proof_hosts_toml() {
    proof_ca=$(base64 -w0 "${proof_dir}/ca.crt")
    proof_on_node "mkdir -p /etc/containerd/certs.d/public.ecr.aws
echo ${proof_ca} | base64 -d > /etc/containerd/certs.d/public.ecr.aws/ca.pem
cat > /etc/containerd/certs.d/public.ecr.aws/hosts.toml << 'TOML'
server = \"https://public.ecr.aws\"
[host.\"https://${proof_mirror}/v2/public.ecr.aws\"]
  capabilities = [\"pull\", \"resolve\"]
  ca = \"/etc/containerd/certs.d/public.ecr.aws/ca.pem\"
  override_path = true
$1
TOML"
}

proof_containers() {
    wl get pods -A --field-selector "spec.nodeName=${proof_node}" -o json |
        jq -S '[.items[] | .metadata as $m | .status.containerStatuses[]? | {key: "\($m.namespace)/\($m.name)/\(.name)", value: .containerID}] | from_entries'
}

proof_service_restart() {
    proof_on_node "systemctl restart --no-block ${proof_unit}"
    sleep 20
    until_true 300 "${proof_unit} active again" proof_on_node "systemctl is-active -q ${proof_unit}"
    wl wait --for=condition=Ready "node/${proof_node}" --timeout=5m
}

proof_registries() {
    case ${distribution} in
        k3s) proof_unit=k3s-agent ;;
        *) proof_unit=rke2-agent ;;
    esac
    proof_ca=$(base64 -w0 "${proof_dir}/ca.crt")
    proof_on_node "set -e
dir=/etc/rancher/${distribution}
mkdir -p \$dir
echo ${proof_ca} | base64 -d > \$dir/kubehenge-proof-ca.pem
file=\$dir/registries.yaml
[ ! -f \$file ] || cp \$file \$dir/registries.yaml.proof
touch \$file
grep -q '^mirrors:' \$file || echo 'mirrors:' >> \$file
grep -q '^configs:' \$file || echo 'configs:' >> \$file
awk -v ca=\$dir/kubehenge-proof-ca.pem '{ print }
/^mirrors:/ { print \"  \\\"public.ecr.aws\\\":\\n    endpoint:\\n      - \\\"https://${proof_mirror}/v2/public.ecr.aws\\\"\" }
/^configs:/ { print \"  \\\"${proof_mirror}\\\":\\n    tls:\\n      ca_file: \" ca }' \$file > \$file.new
cat \$file.new > \$file && rm \$file.new"
    if [ -z "${proof_all}" ]; then
        proof_service_restart
        return 0
    fi
    proof_mirror_mode healthy
    proof_pull "${proof_busybox}"
    proof_saw=$(proof_mirror_saw)
    proof_say 2 "registries.yaml used without a restart of ${proof_unit}" "pull ${proof_took}; mirror answered: ${proof_saw}"
    proof_containers > "${proof_dir}/containers.before"
    proof_service_restart
    sleep 30
    proof_containers > "${proof_dir}/containers.after"
    proof_changed=$(jq -rn --slurpfile b "${proof_dir}/containers.before" --slurpfile a "${proof_dir}/containers.after" \
        '[$b[0] | to_entries[] | select($a[0][.key] != .value) | .key] | "\(length): \(join(" "))"')
    proof_total=$(jq length "${proof_dir}/containers.before")
    proof_say 2 "containers on the node replaced or gone after restarting ${proof_unit} (of ${proof_total})" "${proof_changed}"
}

proof_mirror_part() {
    case ${distribution} in
        kubeadm)
            proof_hosts_toml ''
            proof_scenarios ", no dial_timeout"
            [ -n "${proof_all}" ] || return 0
            proof_hosts_toml '  dial_timeout = "3s"'
            proof_scenarios ", dial_timeout 3s"
            ;;
        *)
            proof_registries
            proof_scenarios ""
            ;;
    esac
}

proof_mirror_undo() {
    case ${distribution} in
        kubeadm) proof_on_node "rm -rf /etc/containerd/certs.d/public.ecr.aws /tmp/kubehenge-proof.*" ;;
        rke2 | k3s)
            proof_on_node "dir=/etc/rancher/${distribution}
rm -f \$dir/kubehenge-proof-ca.pem /tmp/kubehenge-proof.*
if [ -f \$dir/registries.yaml.proof ]; then mv \$dir/registries.yaml.proof \$dir/registries.yaml; else rm -f \$dir/registries.yaml; fi"
            case ${distribution} in
                k3s) proof_unit=k3s-agent ;;
                *) proof_unit=rke2-agent ;;
            esac
            proof_service_restart
            ;;
        *) ;;
    esac
}

proof_talos() {
    proof_talos_address=$1
    shift
    timeout 60 talosctl --talosconfig "${work}/talosconfig" -e "${proof_talos_address}" -n "${proof_talos_address}" "$@"
}

proof_talos_has() {
    proof_config=$(proof_talos "$1" get machineconfig v1alpha1 -o yaml) || return 2
    printf '%s' "${proof_config}" | grep -q "$2"
}

proof_talos_kept() {
    for proof_address in "${proof_node_ip}" "${proof_cp_ip}"; do
        proof_kept=no
        ! proof_talos_has "${proof_address}" "name: public.ecr.aws" || proof_kept=yes
        proof_role=worker
        [ "${proof_address}" = "${proof_node_ip}" ] || proof_role="control plane"
        proof_say 3 "mirror still in the ${proof_role}'s configuration $1" "${proof_kept}"
    done
}

proof_talos_part() {
    proof_cp_json=$(kubectl -n "${ns}" get machines -l "cluster.x-k8s.io/cluster-name=${name},cluster.x-k8s.io/control-plane" -o json)
    proof_cp_ip=$(printf '%s' "${proof_cp_json}" | jq -r '[.items[0].status.addresses[] | select(.type == "InternalIP")][0].address')
    proof_cp_node=$(printf '%s' "${proof_cp_json}" | jq -r '.items[0].status.nodeRef.name')
    printf '%s\n' "${proof_cp_ip}" > "${proof_dir}/cp"
    {
        for proof_host in public.ecr.aws registry.k8s.io; do
            printf 'apiVersion: v1alpha1\nkind: RegistryMirrorConfig\nname: %s\nendpoints:\n  - url: https://%s/v2/%s\n    overridePath: true\n---\n' \
                "${proof_host}" "${proof_mirror}" "${proof_host}"
        done
        printf 'apiVersion: v1alpha1\nkind: RegistryTLSConfig\nname: "%s"\nca: |-\n' "${proof_mirror}"
        sed 's/^/  /' "${proof_dir}/ca.crt"
    } > "${proof_dir}/talos-patch.yaml"
    proof_boot=$(node_boot "${proof_node}")
    proof_cp_boot=$(node_boot "${proof_cp_node}")
    for proof_address in "${proof_node_ip}" "${proof_cp_ip}"; do
        proof_talos "${proof_address}" patch machineconfig --mode=no-reboot --patch "@${proof_dir}/talos-patch.yaml"
    done
    proof_patched=$(date +%s)
    proof_say 3 "the mirror documents taken in no-reboot mode" yes
    proof_mirror_mode healthy
    proof_pull "${proof_pulling}"
    proof_saw=$(proof_mirror_saw)
    proof_say 3 "a pull goes through the mirror at once" "${proof_took}; mirror answered: ${proof_saw}"
    proof_mirror_log
    if [ -n "${proof_all}" ]; then
        proof_scenarios ""
        proof_wait=$((proof_patched + 600 - $(date +%s)))
        [ "${proof_wait}" -le 0 ] || sleep "${proof_wait}"
        proof_talos_kept "after ten minutes"
    fi
    proof_boot_now=$(node_boot "${proof_node}")
    proof_cp_boot_now=$(node_boot "${proof_cp_node}")
    proof_rebooted=no
    [ "${proof_boot} ${proof_cp_boot}" = "${proof_boot_now} ${proof_cp_boot_now}" ] || proof_rebooted=yes
    proof_say 3 "either node rebooted" "${proof_rebooted}"
    proof_mirror_mode healthy
    proof_pull "${proof_signed}"
    proof_saw=$(proof_mirror_saw)
    proof_asked=$(grep -cE 'registry\.k8s\.io/.*(referrers|\.sig|manifests/sha256-)' "${proof_dir}/mirror.log" || true)
    proof_say 3 "signed registry.k8s.io image accepted through the mirror (talosctl pull)" "${proof_took}; mirror answered: ${proof_saw}; ${proof_asked} signature requests"
    proof_mirror_log
    wl -n e2e-proof apply -f - << EOF
apiVersion: v1
kind: Pod
metadata:
  name: signed
spec:
  nodeName: ${proof_node}
  restartPolicy: Never
  ${proof_pod_security}
  containers:
    - name: signed
      image: ${proof_signed}
      imagePullPolicy: Always
      command: [kube-scheduler, --version]
      resources:
        requests: {cpu: 10m, memory: 32Mi}
      ${proof_security}
EOF
    if wl -n e2e-proof wait --for=jsonpath='{.status.phase}'=Succeeded pod/signed --timeout=3m; then
        proof_say 3 "a pod runs that signed image pulled through the mirror" yes
    else
        proof_why=$(wl -n e2e-proof get events --field-selector involvedObject.name=signed -o json | jq -r '[.items[] | .message] | join(" | ")' | head -c 600)
        proof_say 3 "a pod runs that signed image pulled through the mirror" "no: ${proof_why}"
    fi
}

proof_talos_remove() {
    printf 'apiVersion: v1alpha1\nkind: %s\nname: "%s"\n$patch: delete\n' "$2" "$3" > "${proof_dir}/talos-remove.yaml"
    proof_talos "$1" patch machineconfig --mode=no-reboot --patch "@${proof_dir}/talos-remove.yaml"
}

# The public.ecr.aws mirror stays until the lane's Talos upgrade is over.
proof_talos_undo() {
    for proof_address in "${proof_node_ip}" "$(cat "${proof_dir}/cp")"; do
        proof_talos_remove "${proof_address}" RegistryMirrorConfig registry.k8s.io || true
    done
}

services_proof_after_upgrade() {
    [ -n "${proof_talos_mirrored}" ] || return 0
    proof_cp_ip=$(cat "${proof_dir}/cp")
    [ -z "${proof_all}" ] || proof_talos_kept "after the Talos upgrade"
    for proof_address in "${proof_node_ip}" "${proof_cp_ip}"; do
        proof_talos_remove "${proof_address}" RegistryMirrorConfig public.ecr.aws || true
        proof_talos_remove "${proof_address}" RegistryTLSConfig "${proof_mirror}" || true
    done
}

proof_nodeport_pod() {
    "$1" -n e2e-proof apply -f - > /dev/null << EOF
apiVersion: v1
kind: Pod
metadata:
  name: $2
spec:
  restartPolicy: Never
  ${proof_pod_security}
  containers:
    - name: curl
      image: ${agnhost}
      command: [curl, -sS, --fail, --retry, "3", --retry-all-errors, --max-time, "10", "http://${proof_api}:${proof_echo_port}/hostname"]
      resources:
        requests: {cpu: 10m, memory: 16Mi}
        limits: {memory: 64Mi}
      ${proof_security}
EOF
    if "$1" -n e2e-proof wait --for=jsonpath='{.status.phase}'=Succeeded "pod/$2" --timeout=90s > /dev/null 2>&1; then
        proof_answer=yes
    else
        proof_answer=no
    fi
    "$1" -n e2e-proof delete "pod/$2" --wait --timeout=1m > /dev/null
}

proof_nodeport_ask() {
    if curl -sS --fail --retry 3 --retry-all-errors --max-time 10 -o /dev/null "http://${proof_api}:${proof_echo_port}/hostname"; then
        proof_answer=yes
    else
        proof_answer=no
    fi
    proof_say 4 "NodePort on the API address from the test host, $1" "${proof_answer}"
    proof_nodeport_pod kubectl outside
    proof_say 4 "NodePort on the API address from a pod of the management cluster's network, $1" "${proof_answer}"
    proof_nodeport_pod wl inside
    proof_say 4 "NodePort on the API address from a pod of the cluster itself, $1" "${proof_answer}"
}

proof_nodeport_up() {
    wl -n e2e-proof apply -f - << EOF
apiVersion: v1
kind: Pod
metadata:
  name: echo
  labels: {app: echo}
spec:
  ${proof_pod_security}
  containers:
    - name: echo
      image: ${agnhost}
      args: [netexec, --http-port=8080, --udp-port=-1]
      resources:
        requests: {cpu: 10m, memory: 16Mi}
        limits: {memory: 64Mi}
      ${proof_security}
---
apiVersion: v1
kind: Service
metadata:
  name: echo
spec:
  type: NodePort
  selector: {app: echo}
  ports:
    - {port: 8080, nodePort: ${proof_echo_port}}
EOF
    wl -n e2e-proof wait --for=condition=Ready pod/echo --timeout=3m
}

proof_nodeport_part() {
    kubectl get namespace e2e-proof > /dev/null 2>&1 || new_namespace kubectl e2e-proof
    proof_say 4 "network plugin" "${cni}"
    proof_nodeport_ask "datacenter firewall as the lane has it"
}

proof_nodeport_firewalled() {
    proof_nodeport_ask "datacenter firewall on"
}

proof_proxy_has() {
    wl -n kube-system get daemonset kube-proxy -o json | grep -q -e "--nodeport-addresses=${proof_cidrs}\""
}

proof_api_ready() {
    wl get --raw /readyz > /dev/null 2>&1
}

# On k3s only the control plane, which holds the API address, needs the setting.
proof_k3s_nodeport() {
    (
        proof_machine=$(cat "${proof_dir}/cp.machine")
        proof_on_node "$1
systemctl restart --no-block k3s"
    )
    sleep 30
    until_true 300 "the API server back after k3s restarted" proof_api_ready
    wl -n e2e-proof wait --for=condition=Ready pod/echo --timeout=5m
}

proof_nodeport_addresses() {
    proof_cidrs=$(kubectl -n "${ns}" get proxmoxclusters.infrastructure.cluster.x-k8s.io -l "cluster.x-k8s.io/cluster-name=${name}" -o json |
        jq -r '[.items[0].spec | .ipv4Config, .ipv6Config | select(. != null) | "\(.gateway)/\(.prefix)"] | join(",")')
    [ -n "${proof_cidrs}" ]
    kubectl -n "${ns}" get machines -l "cluster.x-k8s.io/cluster-name=${name},cluster.x-k8s.io/control-plane" \
        -o jsonpath='{.items[0].metadata.name}' > "${proof_dir}/cp.machine"
    if [ "${distribution}" = k3s ]; then
        proof_k3s_nodeport "mkdir -p /etc/rancher/k3s/config.yaml.d && printf 'kube-proxy-arg+:\n  - nodeport-addresses=%s\n' '${proof_cidrs}' > /etc/rancher/k3s/config.yaml.d/90-proof-nodeport.yaml"
        proof_nodeport_ask "nodeport-addresses ${proof_cidrs}"
        proof_k3s_nodeport "rm /etc/rancher/k3s/config.yaml.d/90-proof-nodeport.yaml"
        return 0
    fi
    proof_cp_ip=$(kubectl -n "${ns}" get machine "$(cat "${proof_dir}/cp.machine")" -o json |
        jq -r '[.status.addresses[] | select(.type == "InternalIP")][0].address')
    if wl -n kube-system get daemonset kube-proxy -o json | grep -q -e '"--config='; then
        proof_say 4 "nodeport-addresses" "not measured: kube-proxy reads a config file here, not flags"
        return 0
    fi
    proof_taken=yes
    proof_talos "${proof_cp_ip}" patch machineconfig --mode=no-reboot \
        --patch "{\"cluster\":{\"proxy\":{\"extraArgs\":{\"nodeport-addresses\":\"${proof_cidrs}\"}}}}" || proof_taken=no
    proof_say 4 "Talos takes cluster.proxy.extraArgs.nodeport-addresses in no-reboot mode" "${proof_taken}"
    sleep 60
    proof_live=yes
    if ! proof_proxy_has; then
        proof_live=no
        wl -n kube-system patch daemonset kube-proxy --type=json \
            -p "[{\"op\":\"add\",\"path\":\"/spec/template/spec/containers/0/command/-\",\"value\":\"--nodeport-addresses=${proof_cidrs}\"}]"
    fi
    proof_say 4 "Talos puts the argument into the running kube-proxy DaemonSet by itself" "${proof_live}"
    wl -n kube-system rollout status daemonset/kube-proxy --timeout=5m
    proof_nodeport_ask "nodeport-addresses ${proof_cidrs}"
}

proof_logs_settle() {
    wl -n logging-node get configmaps -o json | jq -e 'any(.items[].data // {} | .[]; contains("out_proof_dead"))' > /dev/null
}

proof_lag() {
    proof_query=$(jq -cn '{from: "now-20m", to: "now", queries: [{refId: "A", datasource: {uid: "loki", type: "loki"}, expr: "{namespace=\"e2e-proof\", pod=\"ticker\"} |= \"proof-tick\"", queryType: "range", maxLines: 20}]}')
    proof_found=$(curl -sS --fail --max-time 30 -u "${proof_grafana}" -H 'Content-Type: application/json' -d "${proof_query}" \
        "http://127.0.0.1:${proof_grafana_port}/api/ds/query") || proof_found='{}'
    proof_age=$(printf '%s' "${proof_found}" | jq -r --argjson now "$(date +%s)" \
        '[.results.A.frames[]?.data.values[]? | arrays | .[] | strings | capture("proof-tick (?<t>[0-9]+)") | .t | tonumber] | if length == 0 then "no line found" else "\($now - max) s" end')
}

proof_ticker() {
    wl -n e2e-proof apply -f - << EOF
apiVersion: v1
kind: Pod
metadata:
  name: ticker
spec:
  nodeName: ${proof_node}
  restartPolicy: Never
  activeDeadlineSeconds: 900
  ${proof_pod_security}
  containers:
    - name: ticker
      image: ${agnhost}
      command:
        - sh
        - -c
        - 'pad=\$(head -c 450 /dev/zero | tr "\\000" x); while :; do t=\$(date +%s); i=0; while [ \$i -lt 100 ]; do echo "proof-tick \$t \$pad"; i=\$((i+1)); done; sleep 1; done'
      resources:
        requests: {cpu: 20m, memory: 16Mi}
        limits: {memory: 64Mi}
      ${proof_security}
EOF
}

proof_logs_product() {
    until_true 120 "cluster/${name} read" read_cluster "${name}"
    proof_logs=$(printf '%s' "${cluster_json}" | jq -c '.spec.topology.variables[] | select(.name == "logs") | .value | select(.enabled == true)')
    if [ -z "${proof_logs}" ]; then
        proof_say 5 "the controller's extra loki.write output with local Loki" "not run: this lane has logs off"
        return 0
    fi
    printf '%s' "${proof_logs}" > "${proof_dir}/logs.before"
    proof_with=$(printf '%s' "${proof_logs}" | jq -c --arg e "http://${proof_dead}:3100/loki/api/v1/push" \
        '.outputs = ((.outputs // []) + [{name: "proof-dead", kind: "loki", endpoint: $e}])')
    set_variable logs "${proof_with}"
    until_true 420 "the dead output in Alloy's configuration" proof_logs_settle
    sleep 60
    wl -n logging-node rollout status daemonset/alloy-node --timeout=5m
    proof_ticker
    proof_from=$(date +%s)
    KUBECONFIG="${work}/workload" kubectl -n monitoring port-forward deployment/kube-prometheus-stack-grafana 0:3000 > "${proof_dir}/grafana.log" 2>&1 &
    proof_forward=$!
    echo "${proof_forward}" > "${proof_dir}/forward.pid"
    await_forward "${proof_dir}/grafana.log" "${proof_forward}"
    proof_grafana_port=${forward_port}
    proof_user=$(wl -n monitoring get secret kube-prometheus-stack-grafana -o jsonpath='{.data.admin-user}' | base64 -d)
    proof_password=$(wl -n monitoring get secret kube-prometheus-stack-grafana -o jsonpath='{.data.admin-password}' | base64 -d)
    proof_grafana="${proof_user}:${proof_password}"
    for proof_minute in 2 5 10; do
        sleep $((proof_from + proof_minute * 60 - $(date +%s)))
        proof_lag
        proof_say 5 "dead loki.write output, default queue: age of the newest line in the local Loki after ${proof_minute} min" "${proof_age}"
    done
}

proof_logs_undo() {
    [ ! -s "${proof_dir}/forward.pid" ] || kill "$(cat "${proof_dir}/forward.pid")" 2> /dev/null || true
    wl -n e2e-proof delete pod/ticker --ignore-not-found --wait --timeout=2m
    [ ! -s "${proof_dir}/logs.before" ] || set_variable logs "$(cat "${proof_dir}/logs.before")"
}

proof_alloy_config() {
    printf 'loki.source.api "sink" {\n  http {\n    listen_address = "127.0.0.1"\n    listen_port = 8080\n  }\n  forward_to = []\n}\n'
    for proof_variant in default limited drop otlp; do
        cat << EOF
local.file_match "${proof_variant}" {
  path_targets = [{__path__ = "/data/gen.log"}]
}
loki.source.file "${proof_variant}" {
  targets    = local.file_match.${proof_variant}.targets
EOF
        if [ "${proof_variant}" = otlp ]; then
            printf '  forward_to = [loki.write.%s.receiver, otelcol.receiver.loki.dead.receiver]\n}\n' "${proof_variant}"
        else
            printf '  forward_to = [loki.write.%s.receiver, loki.write.%s_dead.receiver]\n}\n' "${proof_variant}" "${proof_variant}"
        fi
        printf 'loki.write "%s" {\n  endpoint {\n    url = "http://127.0.0.1:8080/loki/api/v1/push"\n  }\n}\n' "${proof_variant}"
    done
    for proof_variant in default limited drop; do
        printf 'loki.write "%s_dead" {\n  endpoint {\n    url = "http://%s:3100/loki/api/v1/push"\n' "${proof_variant}" "${proof_dead}"
        case ${proof_variant} in
            limited) printf '    max_backoff_retries = 1\n    max_backoff_period = "5s"\n    remote_timeout = "5s"\n' ;;
            drop) printf '    queue_config {\n      block_on_overflow = false\n    }\n' ;;
            *) ;;
        esac
        printf '  }\n}\n'
    done
    printf 'otelcol.receiver.loki "dead" {\n  output {\n    logs = [otelcol.exporter.otlphttp.dead.input]\n  }\n}\n'
    printf 'otelcol.exporter.otlphttp "dead" {\n  client {\n    endpoint = "http://%s:4318"\n  }\n}\n' "${proof_dead}"
}

proof_sent() {
    wl get --raw /api/v1/namespaces/e2e-proof/pods/alloy:12345/proxy/metrics > "${proof_dir}/alloy.metrics"
}

proof_sent_of() {
    awk -v c="component_id=\"loki.write.$2\"" '/^loki_write_sent_entries_total\{/ && index($0, c) { n += $NF } END { printf "%d", n }' "$1"
}

proof_logs_variants() {
    proof_image=$(sed -n 's/^ *image: \(docker\.io\/grafana\/alloy:.*\)$/\1/p' "$(dirname "$0")/../../charts/kubehenge/values.yaml")
    proof_alloy_config > "${proof_dir}/config.alloy"
    wl -n e2e-proof create configmap alloy --from-file=config.alloy="${proof_dir}/config.alloy"
    wl -n e2e-proof apply -f - << EOF
apiVersion: v1
kind: Pod
metadata:
  name: alloy
spec:
  ${proof_pod_security}
  containers:
    - name: alloy
      image: ${proof_image}
      args: [run, /etc/alloy/config.alloy, --storage.path=/tmp/alloy, --server.http.listen-addr=0.0.0.0:12345, --stability.level=experimental]
      resources:
        requests: {cpu: 50m, memory: 128Mi}
        limits: {memory: 512Mi}
      ${proof_security}
      volumeMounts:
        - {name: config, mountPath: /etc/alloy}
        - {name: data, mountPath: /data}
        - {name: tmp, mountPath: /tmp}
    - name: gen
      image: ${agnhost}
      command:
        - sh
        - -c
        - 'pad=\$(head -c 450 /dev/zero | tr "\\000" x); while :; do i=0; while [ \$i -lt 200 ]; do echo "gen \$pad"; i=\$((i+1)); done >> /data/gen.log; sleep 1; done'
      resources:
        requests: {cpu: 20m, memory: 16Mi}
        limits: {memory: 128Mi}
      ${proof_security}
      volumeMounts:
        - {name: data, mountPath: /data}
  volumes:
    - name: config
      configMap: {name: alloy}
    - name: data
      emptyDir: {sizeLimit: 500Mi}
    - name: tmp
      emptyDir: {}
EOF
    wl -n e2e-proof wait --for=condition=Ready pod/alloy --timeout=5m
    sleep 480
    proof_sent
    cp "${proof_dir}/alloy.metrics" "${proof_dir}/alloy.first"
    sleep 120
    proof_sent
    for proof_variant in default limited drop otlp; do
        proof_first=$(proof_sent_of "${proof_dir}/alloy.first" "${proof_variant}")
        proof_last=$(proof_sent_of "${proof_dir}/alloy.metrics" "${proof_variant}")
        case ${proof_variant} in
            default) proof_label="dead loki.write, default queue" ;;
            limited) proof_label="dead loki.write, 1 retry and 5 s timeouts" ;;
            drop) proof_label="dead loki.write, block_on_overflow false (experimental in Alloy)" ;;
            *) proof_label="dead OTLP exporter, default queue" ;;
        esac
        proof_say 5 "${proof_label}: lines a second still reaching the healthy output in minutes 8 to 10, of about 200" "$(((proof_last - proof_first) / 120))"
    done
}

proof_store() {
    proof_auth="$1:$2" proof_verb=$3 proof_path=$4
    if [ -n "${5:-}" ]; then
        set -- --data-binary "$5"
    else
        set --
    fi
    curl -sS -o /dev/null -w '%{http_code}' --max-time 20 --cacert "${proof_dir}/ca.crt" --aws-sigv4 aws:amz:us-east-1:s3 --user "${proof_auth}" \
        "${proof_verb}" "https://127.0.0.1:24333/${proof_path}" "$@" || true
}

proof_store_ready() {
    [ "$(proof_store "${proof_admin}" "${proof_admin_secret}" -XPUT velero)" = 200 ]
}

proof_store_granted() {
    [ "$(proof_store "${proof_key}" "${proof_secret}" -XPUT velero/one/object content)" = 200 ]
}

proof_store_part() {
    proof_store_dir=${proof_dir}/store
    mkdir -p "${proof_store_dir}/s3-data"
    seaweedfs "${proof_store_dir}"
    proof_admin=admin$(head -c 8 /dev/urandom | od -An -tx1 | tr -d ' \n')
    proof_admin_secret=$(head -c 24 /dev/urandom | od -An -tx1 | tr -d ' \n')
    proof_key=one$(head -c 8 /dev/urandom | od -An -tx1 | tr -d ' \n')
    proof_secret=$(head -c 24 /dev/urandom | od -An -tx1 | tr -d ' \n')
    jq -n --arg k "${proof_admin}" --arg s "${proof_admin_secret}" \
        '{identities: [{name: "e2e", credentials: [{accessKey: $k, secretKey: $s}], actions: ["Admin", "Read", "Write", "List", "Tagging"]}]}' \
        > "${proof_store_dir}/s3.json"
    # weed's gRPC ports are each port plus 10000, so these stay clear of the lane's own store.
    "${proof_store_dir}/weed" server -dir="${proof_store_dir}/s3-data" -ip=127.0.0.1 -ip.bind=127.0.0.1 -master.port=21333 \
        -master.volumeSizeLimitMB=64 -volume.max=20 -volume.port=22080 -filer.port=23888 \
        -s3 -s3.port=24333 -s3.port.iceberg=0 -s3.port.lance=0 -s3.config="${proof_store_dir}/s3.json" -s3.iam=false \
        -s3.cert.file="${proof_dir}/store.crt" -s3.key.file="${proof_dir}/store.key" > "${proof_store_dir}/s3.log" 2>&1 &
    proof_weed=$!
    echo "${proof_weed}" > "${proof_dir}/weed.pid"
    if ! (until_true 120 "the second S3 store takes a bucket" proof_store_ready); then
        tail -n 40 "${proof_store_dir}/s3.log"
        return 1
    fi
    proof_store "${proof_admin}" "${proof_admin_secret}" -XPUT velero/two/object content > /dev/null
    printf 's3.configure -user=one -access_key=%s -secret_key=%s -buckets=velero/one/* -actions=Read,Write,List,Tagging -apply\n' "${proof_key}" "${proof_secret}" |
        timeout 60 "${proof_store_dir}/weed" shell -master=127.0.0.1:21333 -filer=127.0.0.1:23888 > /dev/null 2>&1 || true
    proof_from=$(date +%s)
    proof_until=$((proof_from + 60))
    until proof_store_granted; do
        if [ "$(date +%s)" -ge "${proof_until}" ]; then
            proof_say 6 "a key added with weed shell s3.configure works without a restart" "no, still refused after 60 s"
            proof_store_reload
            return 0
        fi
        sleep 2
    done
    proof_say 6 "a key added with weed shell s3.configure works without a restart" "yes, after $(($(date +%s) - proof_from)) s"
    proof_store_folders
}

proof_store_reload() {
    jq --arg k "${proof_key}" --arg s "${proof_secret}" \
        '.identities += [{name: "one", credentials: [{accessKey: $k, secretKey: $s}], actions: ["Read:velero/one/*", "Write:velero/one/*", "List:velero/one/*", "Tagging:velero/one/*"]}]' \
        "${proof_store_dir}/s3.json" > "${proof_store_dir}/s3.json.new"
    mv "${proof_store_dir}/s3.json.new" "${proof_store_dir}/s3.json"
    kill -HUP "${proof_weed}"
    sleep 10
    if proof_store_granted; then
        proof_say 6 "a key added to the config file works after SIGHUP, same process" yes
        proof_store_folders
    else
        proof_say 6 "a key added to the config file works after SIGHUP, same process" no
    fi
}

proof_store_folders() {
    proof_read=$(proof_store "${proof_key}" "${proof_secret}" -XGET velero/one/object)
    proof_list=$(proof_store "${proof_key}" "${proof_secret}" -XGET 'velero?list-type=2&prefix=one%2F')
    proof_delete=$(proof_store "${proof_key}" "${proof_secret}" -XDELETE velero/one/object)
    proof_say 6 "own folder: write, read, list, delete (HTTP)" "200 ${proof_read} ${proof_list} ${proof_delete}"
    proof_write=$(proof_store "${proof_key}" "${proof_secret}" -XPUT velero/two/new content)
    proof_read=$(proof_store "${proof_key}" "${proof_secret}" -XGET velero/two/object)
    proof_list=$(proof_store "${proof_key}" "${proof_secret}" -XGET 'velero?list-type=2&prefix=two%2F')
    proof_delete=$(proof_store "${proof_key}" "${proof_secret}" -XDELETE velero/two/object)
    proof_all=$(proof_store "${proof_key}" "${proof_secret}" -XGET 'velero?list-type=2')
    proof_say 6 "other folder: write, read, list, delete, and list of the whole bucket (HTTP, 403 is refused)" "${proof_write} ${proof_read} ${proof_list} ${proof_delete} ${proof_all}"
}

proof_store_undo() {
    [ ! -s "${proof_dir}/weed.pid" ] || kill "$(cat "${proof_dir}/weed.pid")" 2> /dev/null || true
}

services_proof() {
    proof_diagnostics=${KUBEHENGE_E2E_SCAN_DIR:-${work}}
    mkdir -p "${proof_diagnostics}"
    proof_out=${proof_diagnostics}/services-proof.txt
    : > "${proof_out}"
    proof_broken=
    proof_setup
    proof_say 0 "distribution, network plugin, worker under test" "${distribution}, ${cni}, ${proof_node}"

    case ${proof_all}:${distribution} in
        :k3s | :talos)
            proof_run 4 240 proof_nodeport_up
            proof_run 4 300 proof_nodeport_part
            proof_run 4 900 proof_nodeport_addresses
            ;;
        :*) ;;
        *)
            proof_run 4 240 proof_nodeport_up
            proof_run 4 240 proof_nodeport_part
            datacenter_firewall 1
            proof_run 4 200 proof_nodeport_firewalled
            datacenter_firewall "${datacenter_before}"
            case ${distribution} in
                k3s | talos) proof_run 4 900 proof_nodeport_addresses ;;
                *) ;;
            esac
            ;;
    esac

    proof_run 1 360 proof_zot_up

    if [ -n "${proof_all}" ]; then
        proof_start 900 proof_logs_product
        proof_product=${proof_pid} proof_product_dog=${proof_dog}
        proof_start 960 proof_logs_variants
        proof_variants=${proof_pid} proof_variants_dog=${proof_dog}
    fi
    proof_start 300 proof_store_part
    proof_seaweed=${proof_pid} proof_seaweed_dog=${proof_dog}

    proof_run 1 540 proof_images

    if [ "${distribution}" = talos ]; then
        proof_run 3 1080 proof_talos_part
        if [ -s "${proof_dir}/cp" ]; then
            proof_talos_mirrored=true
            proof_talos_undo
            [ -n "${proof_all}" ] || services_proof_after_upgrade
            [ -n "${proof_all}" ] || proof_talos_mirrored=
        fi
    else
        proof_run 2 1100 proof_mirror_part
        (proof_mirror_undo) || proof_say 2 "the node's registry settings put back" no
    fi
    proof_mirror_stop

    if [ -n "${proof_all}" ]; then
        proof_finish "${proof_product}" "${proof_product_dog}" 5
        proof_finish "${proof_variants}" "${proof_variants_dog}" 5
    fi
    proof_finish "${proof_seaweed}" "${proof_seaweed_dog}" 6
    proof_store_undo
    (proof_logs_undo) || proof_say 5 "the logs variable put back" no

    echo "-- zot's log: warnings and errors, then its end"
    wl -n e2e-proof logs pod/zot > "${proof_dir}/zot.log" 2>&1 || true
    grep -E '"level":"(warn|error|fatal|panic)"' "${proof_dir}/zot.log" | head -n 60 | cut -c1-600 || true
    tail -n 60 "${proof_dir}/zot.log" | cut -c1-600
    wl delete namespace e2e-proof --wait --timeout=5m
    kubectl delete namespace e2e-proof --ignore-not-found --wait --timeout=5m
    echo "-- the services proof's findings"
    cat "${proof_out}"
    [ -z "${proof_broken}" ] || fail "the services proof could not run part(s)${proof_broken}"
}
