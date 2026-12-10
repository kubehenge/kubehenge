<script setup>
import "./home.css";
import { onBeforeUnmount, onMounted, useTemplateRef } from "vue";

import { bare, built, room, start } from "./henge.js";
import Logo from "./Logo.vue";

const root = useTemplateRef("root");
let stop = () => {};
onMounted(() => (stop = start(root.value)));
onBeforeUnmount(() => stop());

// What a reader without script sees instead of the animation: the finished henge, unchanged.
const stones = [
  { name: "prod", dist: "RKE2", ver: "v1.37.1+rke2r1", decos: ["Rancher"] },
  { name: "staging", dist: "k3s", ver: "v1.37.1+k3s1", decos: ["Headlamp"] },
  { name: "ci", dist: "kubeadm", ver: "v1.36.5", decos: ["Monitoring"] },
  { name: "edge", dist: "Talos", ver: "v1.37.1", decos: [] },
];
const label = (c) =>
  `${c.name}: ${c.dist} ${c.ver}${c.decos.length ? `, with ${c.decos.join(" and ")}` : ""}, Provisioned`;
</script>

<template>
  <div ref="root" class="kh">
    <header class="top">
      <div class="wrap">
        <!-- target="_self" keeps VitePress from prefetching a page the reader may never open: it skips links with a target. -->
        <a class="brand" href="/" target="_self"><Logo /><span>Kubehenge</span></a>
        <nav aria-label="Site">
          <a href="/docs/install" target="_self">docs</a>
          <a class="opt" href="/docs/clusters" target="_self">clusters</a>
          <a class="opt" href="/docs/architecture" target="_self">architecture</a>
          <a class="opt" href="/docs/roadmap" target="_self">roadmap</a>
        </nav>
        <span class="spacer"></span>
        <span class="ver"><b>alpha</b></span>
        <a class="src" href="https://github.com/kubehenge/kubehenge">source ↗</a>
      </div>
    </header>

    <main>
      <section class="hero" aria-labelledby="h-hero">
        <div class="wrap">
          <div class="hero-head">
            <h1 id="h-hero" class="display">Kubernetes<br />for <span>Proxmox VE</span></h1>
            <div class="lede">
              <p class="prose">Kubehenge creates Kubernetes clusters on Proxmox VE and keeps them running.</p>
              <div class="win cmdbox" data-copy-scope>
                <div class="bar">
                  <span class="title">as root, in a Proxmox VE node's shell</span><span class="spacer"></span
                  ><button class="btn copy" type="button" data-copy=".cmd">copy</button>
                </div>
                <!-- One line: the box keeps white space, and the prompt's space must stay. -->
                <!-- prettier-ignore -->
                <div class="tbody"><span class="ps">#</span> <span class="cmd" data-text="curl -fsSLO https://github.com/kubehenge/kubehenge/releases/latest/download/install.sh &amp;&amp; sh install.sh">curl -fsSLO <wbr />https://github.com/<wbr />kubehenge/kubehenge/<wbr />releases/<wbr />latest/download/<wbr />install.sh &amp;&amp; sh install.sh</span><span class="cur" aria-hidden="true"></span></div>
              </div>
            </div>
          </div>

          <div class="henge">
            <!-- The five slots ship empty, so the ring has its size before the script draws into them. -->
            <ul class="ring ring-live" data-ring aria-label="The henge: one stone per cluster, sample clusters">
              <li v-for="n in 5" :key="n" class="slot bare">
                <div class="aw">
                  <pre class="art" aria-hidden="true" v-html="bare"></pre>
                  <pre class="top-stone" aria-hidden="true" hidden></pre>
                  <div class="decos" aria-hidden="true"></div>
                </div>
                <div class="lab">
                  <p class="nm"></p>
                  <p class="ds"></p>
                  <p class="ph"></p>
                </div>
              </li>
            </ul>
            <!-- Shown only where script does not run (the noscript style in config.mts). -->
            <ul class="ring ring-still" aria-label="The henge: one stone per cluster, sample clusters">
              <li v-for="c in stones" :key="c.name" class="slot up" :aria-label="label(c)">
                <div class="aw">
                  <pre class="art" aria-hidden="true" v-html="built"></pre>
                  <div class="decos" aria-hidden="true">
                    <span v-for="d in c.decos" :key="d" :class="['flag', d.toLowerCase()]"><span>{{ d }}</span></span>
                  </div>
                </div>
                <div class="lab">
                  <p class="nm">{{ c.name }}</p>
                  <p class="ds">{{ c.dist }} {{ c.ver }}</p>
                  <p class="ph ok">Provisioned</p>
                </div>
              </li>
              <li class="slot ghost" aria-label="empty: room for another cluster">
                <div class="aw"><pre class="art" aria-hidden="true" v-html="room"></pre></div>
                <div class="lab">
                  <p class="nm">next</p>
                  <p class="ds">room for one more</p>
                </div>
              </li>
            </ul>
            <svg class="ley" data-ley aria-hidden="true"></svg>
            <div class="controls">
              <div class="acts">
                <button class="btn act" type="button" data-act="raise" disabled>
                  <span class="lb">raise another</span><code>kubectl apply -f web.yaml</code>
                </button>
                <button class="btn act" type="button" data-act="decorate" disabled>
                  <span class="lb">decorate one</span><code>headlamp: on, in edge</code>
                </button>
                <button class="btn act" type="button" data-act="connect" disabled>
                  <span class="lb">connect two</span><code>cluster mesh: prod ↔ staging</code>
                </button>
                <button class="btn act" type="button" data-act="topple" disabled>
                  <span class="lb">topple one</span><code>kubehenge cluster delete edge --yes</code>
                </button>
              </div>
              <output class="said" data-said aria-live="polite"></output>
            </div>
          </div>
        </div>
      </section>

      <section class="sec does" aria-labelledby="h-does">
        <div class="wrap grid">
          <div class="points">
            <h2 id="h-does" class="display">What it does</h2>
            <ul>
              <li>
                <b>Creates clusters.</b> kubeadm, RKE2, k3s or Talos, built by Cluster API from VM templates. Create one
                with <b>Create cluster</b> in the interface or with <code>kubectl apply</code>. kubeadm, RKE2 and k3s
                nodes run AlmaLinux or Rocky Linux as an image-mode system. Its <code>/usr</code> is read-only, it runs
                SELinux enforcing and it holds only what a node needs. Its template is built again every week with its
                updates. Talos nodes run Talos, upgraded in place. Each cluster gets its own Proxmox VE pool, user and
                API token, and an ingress controller on every node. MetalLB or kube-vip can give its load-balanced
                Services addresses.
              </li>
              <li>
                <b>Add-ons.</b> Add them when a cluster is created or later. Headlamp is a web interface inside the
                cluster. Rancher registers every other cluster. Velero backs up to your S3 store, encrypted with the
                cluster's own keys. Argo CD or Flux sync the cluster from a Git repository. Cilium Cluster Mesh joins
                clusters into one pod network. Monitoring, pod security and Istio are add-ons too.
              </li>
              <li>
                <b>Signs in with your Proxmox VE users.</b> Any Proxmox VE realm, TOTP and Yubico OTP included. Proxmox
                VE's own permissions on each cluster's pool decide who may change it.
              </li>
              <li>
                <b>Keeps them running.</b> A node that stays not ready for five minutes is replaced. Kubernetes is
                upgraded one node at a time, by hand or inside an upgrade window. Kubehenge can upgrade itself and
                installs only signed releases.
              </li>
            </ul>
          </div>
          <div class="win browser" data-rise aria-label="The Kubehenge interface: its sign-in page">
            <div class="bar">
              <span class="burl"><b>https://10.20.0.40/</b></span>
            </div>
            <div class="ui u-signin">
              <div class="u-signin-panel">
                <p class="u-brand"><Logo />Kubehenge</p>
                <p class="u-muted">Sign in with your Proxmox VE account.</p>
                <div class="u-field">
                  <span class="u-label">User name</span
                  ><span><span class="u-input">alice</span><span class="u-hint">or user@realm</span></span>
                </div>
                <div class="u-field">
                  <span class="u-label">Password</span><span class="u-input">••••••••••••</span>
                </div>
                <div class="u-field">
                  <span class="u-label">Realm</span
                  ><span class="u-select"><span>Proxmox VE authentication server (pve)</span></span>
                </div>
                <div class="u-actions"><button type="button" class="primary" tabindex="-1">Sign in</button></div>
              </div>
            </div>
          </div>
        </div>
      </section>

      <section class="sec inst" aria-labelledby="h-inst">
        <div class="wrap grid">
          <div class="node">
            <h2 id="h-inst" class="display">One line, one container</h2>
            <ul class="lines">
              <li>
                One unprivileged Debian container on a Proxmox VE 9 node. Nothing else changes on the node unless you
                add the Kubernetes button to Proxmox VE's interface.
              </li>
              <li>
                Every download is checked against the checksums the script carries. The appliance's certificate is
                signed by the Proxmox VE cluster's own CA.
              </li>
              <li>
                Then, from the interface, an administrator sets up the management cluster: one, three or five Talos
                Linux VMs running Cluster API and Kubehenge's controller.
              </li>
            </ul>
            <p class="readit">
              <a href="https://github.com/kubehenge/kubehenge/blob/main/appliance/install.sh"
                >read install.sh before you run it ↗</a
              >
            </p>
          </div>
          <nav class="links" aria-label="Documentation and source">
            <a href="/docs/install" target="_self">Install</a>
            <a href="/docs/clusters" target="_self">Clusters</a>
            <a href="/docs/architecture" target="_self">Architecture</a>
            <a href="/docs/roadmap" target="_self">Roadmap</a>
            <a href="https://github.com/kubehenge/kubehenge">Source ↗</a>
          </nav>
        </div>
        <div class="wrap">
          <p class="alpha">
            <b>Kubehenge is alpha.</b> Not everything on this page is built yet. The
            <a href="/docs/roadmap" target="_self">roadmap</a>
            says what is. Any release may change it completely, its settings, interface and ClusterClasses included. Do
            not run production on it yet.
          </p>
        </div>
      </section>
    </main>

    <footer class="foot">
      <div class="wrap">
        <p>
          Apache-2.0. Kubehenge is an independent project and is not affiliated with or endorsed by Proxmox Server
          Solutions GmbH. Proxmox is a registered trademark of Proxmox Server Solutions GmbH.
        </p>
      </div>
    </footer>
  </div>
</template>
