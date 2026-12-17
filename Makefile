TOFU ?= tofu
MODULES := management-cluster
PROVIDERS := dist/cache/providers
export TF_CLI_CONFIG_FILE := $(CURDIR)/$(PROVIDERS)/tofu.tfrc
IMAGE ?= ghcr.io/kubehenge/kubehenge
CAPMOX_IMAGE ?= ghcr.io/kubehenge/cluster-api-provider-proxmox
HELM_ADDON_IMAGE ?= ghcr.io/kubehenge/cluster-api-addon-provider-helm
PROXMOX_CSI_IMAGE ?= ghcr.io/kubehenge/proxmox-csi-controller
KO_FLAGS ?=
KO_DIR ?= $(subst \,/,$(shell go env GOPATH))/kubehenge-ko

OUTPUT_SYNC ?= target
MAKEFLAGS += --jobs=$(shell getconf _NPROCESSORS_ONLN) --output-sync=$(OUTPUT_SYNC)
LDFLAGS := -s -w -buildid=

.PHONY: build
build: web gateway-api
	CGO_ENABLED=0 go build -trimpath -ldflags='$(LDFLAGS)' -o dist/kubehenge ./cmd/kubehenge

# renovate: datasource=github-release-attachments depName=kubernetes-sigs/gateway-api
GATEWAY_API_TAG := v1.7.0
GATEWAY_API_SHA256 := 4e2602c4cbe1afbc394d86f4ac6522e1a5263b01133bba1e40a6d1a549e753a1
GATEWAY_API := pkg/provisioner/gatewayapi/standard-install-$(GATEWAY_API_TAG).yaml
$(GATEWAY_API):
	scripts/fetch.sh https://github.com/kubernetes-sigs/gateway-api/releases/download/$(GATEWAY_API_TAG)/standard-install.yaml $@.part
	echo '$(GATEWAY_API_SHA256)  $@.part' | sha256sum -c --quiet - || { rm -f $@.part; exit 1; }
	rm -f pkg/provisioner/gatewayapi/standard-install-*.yaml
	mv $@.part $@

.PHONY: gateway-api
gateway-api: $(GATEWAY_API)

CAPMOX_TAG := $(shell sed -n 's/^CAPMOX=//p' test/integration/assets.sh)
CAPMOX_SHA256 := $(shell sed -n 's/^CAPMOX_SHA256=//p' test/integration/assets.sh)
CAPMOX_CRDS := test/crds/capmox-$(CAPMOX_TAG).yaml
$(CAPMOX_CRDS):
	scripts/fetch.sh https://github.com/ionos-cloud/cluster-api-provider-proxmox/releases/download/$(CAPMOX_TAG)/infrastructure-components.yaml $@.part
	echo '$(CAPMOX_SHA256)  $@.part' | sha256sum -c --quiet - || { rm -f $@.part; exit 1; }
	rm -f test/crds/capmox-*.yaml
	mv $@.part $@

.PHONY: capmox-crds
capmox-crds: $(CAPMOX_CRDS)

CAPI_OPERATOR_TAG := $(shell sed -n 's/^ *chart *= *"\(v[^"@]*\)"$$/\1/p' management-cluster/versions.tf)
CAPI_OPERATOR_SHA256 := $(shell sed -n 's/^ *chart_sha256 *= *"\([0-9a-f]*\)"$$/\1/p' management-cluster/versions.tf)
CAPI_OPERATOR_CHART := management-cluster/charts/cluster-api-operator-$(CAPI_OPERATOR_TAG:v%=%).tgz
$(CAPI_OPERATOR_CHART):
	scripts/fetch.sh https://github.com/kubernetes-sigs/cluster-api-operator/releases/download/$(CAPI_OPERATOR_TAG)/$(notdir $@) $@.part
	echo '$(CAPI_OPERATOR_SHA256)  $@.part' | sha256sum -c --quiet - || { rm -f $@.part; exit 1; }
	rm -f management-cluster/charts/cluster-api-operator-*.tgz
	mv $@.part $@

.PHONY: capi-operator-chart
capi-operator-chart: $(CAPI_OPERATOR_CHART)

# OpenTofu's own install downloads providers from GitHub without a token, which fails while GitHub turns
# away anonymous requests.
$(PROVIDERS)/tofu.tfrc: management-cluster/.terraform.lock.hcl scripts/providers.sh
	TOFU=$(TOFU) scripts/providers.sh management-cluster/.terraform.lock.hcl $(PROVIDERS)

.PHONY: providers
providers: $(PROVIDERS)/tofu.tfrc

# The frontend's packages, installed again only when the lockfile changes. npm does not retry a
# registry connection that goes idle, so a second install covers one.
web/node_modules/.package-lock.json: web/package-lock.json
	cd web && (npm ci --no-fund --no-audit || npm ci --no-fund --no-audit)
	touch $@

# Vite empties the directory first, so nothing may compile pkg/ui meanwhile: every Go step waits for this one.
WEB_SOURCES := $(shell find web/src -type f) web/index.html web/package.json web/tsconfig.json web/vite.config.ts
pkg/ui/dist/index.html: web/node_modules/.package-lock.json $(WEB_SOURCES)
	cd web && npm run build
	touch pkg/ui/dist/.keep

.PHONY: web
web: pkg/ui/dist/index.html

.PHONY: website
website:
	cd website && npm ci --no-audit --no-fund && npm run build

.PHONY: rescan
rescan:
	sh test/e2e/ci/rescan.sh $(if $(filter command line,$(origin RUN)),$(RUN),$(error RUN is not set: make rescan RUN=123456789))

.PHONY: changelog
changelog:
	sh scripts/changelog.sh fold $(if $(filter command line,$(origin VERSION)),$(VERSION),$(error VERSION is not set: make changelog VERSION=0.4.3))

.PHONY: website-check
website-check: website
	cd website && npm exec --no -- playwright install chromium
	cd website && npm run layers
	set -e; cd website && rm -rf .vitepress/lighthouse; for form in mobile desktop; do \
		rm -rf .lighthouseci; \
		KUBEHENGE_LIGHTHOUSE=$$form npm exec --no -- lhci autorun --config=lighthouserc.cjs; \
	done

.PHONY: website-links
website-links:
	lychee --config website/lychee.toml --root-dir "$$PWD/website/.vitepress/dist" 'website/.vitepress/dist/**/*.html'

.PHONY: links
links: website
	lychee --config lychee.toml README.md docs website/index.md 'website/.vitepress/dist/**/*.html'

.PHONY: screenshots
screenshots: web gateway-api
	CGO_ENABLED=0 go build -trimpath -o dist/screenshots/kubehenge$(shell go env GOEXE) ./cmd/kubehenge
	cd web && npm exec --no -- playwright install --only-shell chromium
	cd web && node screenshots.ts ../dist/screenshots/kubehenge$(shell go env GOEXE) ../docs/images

.PHONY: ui-flows
ui-flows: web gateway-api
	CGO_ENABLED=0 go build -trimpath -o dist/ui-flows/kubehenge$(shell go env GOEXE) ./cmd/kubehenge
	cd web && npm exec --no -- playwright install --only-shell chromium
	cd web && KUBEHENGE_BIN=../dist/ui-flows/kubehenge$(shell go env GOEXE) npm exec --no -- playwright test $(FLOWS) $(if $(SHARD),--shard=$(SHARD))

VERSION ?= 0.1.0
RELEASE_PUBLIC_KEYS ?= $(shell tr -s '\r\n' ',' < pkg/release/release.pub 2>/dev/null)
RELEASE_LDFLAGS = $(LDFLAGS) -X github.com/kubehenge/kubehenge/pkg/release.Version=$(VERSION) -X github.com/kubehenge/kubehenge/pkg/release.publicKeys=$(RELEASE_PUBLIC_KEYS)
CONTROLLER_IMAGE ?=
# renovate: datasource=github-release-attachments depName=kubernetes-sigs/headlamp
HEADLAMP_TAG := v0.46.0
HEADLAMP_SHA256 := 1747c5de63963be925ded64dc2a5308144d260e43452855169bc771f03846434
HEADLAMP_VERSION := $(HEADLAMP_TAG:v%=%)
HEADLAMP_TARBALL := dist/cache/Headlamp-$(HEADLAMP_VERSION)-linux-x64.tar.gz
UNITS := kubehenge.service kubehenge-update.service kubehenge-update.path kubehenge-headlamp.service kubehenge-headlamp.socket kubehenge-headlamp-proxy.service kubehenge-headlamp-env.path kubehenge-headlamp-env.service
.PHONY: dist
dist: web gateway-api capi-operator-chart
	rm -rf dist/stage && mkdir -p dist/stage/bin dist/stage/share/kubehenge/appliance dist/stage/share/kubehenge/headlamp/plugins dist/cache
	CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -trimpath -ldflags='$(RELEASE_LDFLAGS)' \
		-o dist/stage/bin/kubehenge ./cmd/kubehenge
	tar -cf - --exclude=.terraform --exclude=tests --exclude=.tflint.hcl --exclude='*.tfstate*' --exclude='*.go' management-cluster charts | tar -xf - -C dist/stage/share/kubehenge
	scripts/providers.sh management-cluster/.terraform.lock.hcl $(PROVIDERS) linux_amd64 > /dev/null
	mkdir dist/stage/share/kubehenge/providers
	cd $(PROVIDERS) && find registry.opentofu.org -name '*_linux_amd64.zip' | tar -cf - -T - | tar -xf - -C $(CURDIR)/dist/stage/share/kubehenge/providers
	if [ -n '$(CONTROLLER_IMAGE)' ]; then \
		sed -i 's|^image: ""$$|image: "$(CONTROLLER_IMAGE)"|' dist/stage/share/kubehenge/charts/kubehenge/values.yaml && \
		grep -qxF 'image: "$(CONTROLLER_IMAGE)"' dist/stage/share/kubehenge/charts/kubehenge/values.yaml; \
	fi
	test -f $(HEADLAMP_TARBALL) || scripts/fetch.sh https://github.com/kubernetes-sigs/headlamp/releases/download/$(HEADLAMP_TAG)/Headlamp-$(HEADLAMP_VERSION)-linux-x64.tar.gz $(HEADLAMP_TARBALL)
	echo '$(HEADLAMP_SHA256)  $(HEADLAMP_TARBALL)' | sha256sum -c --quiet - || { rm -f $(HEADLAMP_TARBALL); exit 1; }
	tar -xzf $(HEADLAMP_TARBALL) -C dist/stage/share/kubehenge/headlamp --strip-components=2 \
		$(foreach f,headlamp-server frontend LICENSE NOTICE .plugins/app-catalog .plugins/prometheus,Headlamp-$(HEADLAMP_VERSION)-linux-x64/resources/$(f))
	mv dist/stage/share/kubehenge/headlamp/.plugins dist/stage/share/kubehenge/headlamp/static-plugins
	cp $(addprefix appliance/,$(UNITS)) dist/stage/share/kubehenge/appliance/
	mkdir -p dist/stage/share/kubehenge/pve-entry
	cp $(addprefix appliance/pve-entry/,install.sh kubehenge-entry.js README.md) dist/stage/share/kubehenge/pve-entry/
	cp LICENSE dist/stage/share/kubehenge/
	printf '%s\n' '$(VERSION)' > dist/stage/share/kubehenge/VERSION
	# Modes are set here, not taken from the build machine's file system, which may keep none.
	tar -cf dist/stage.tar --owner=0 --group=0 --sort=name --mode=u=rwX,go=rX \
		--exclude=./bin/kubehenge --exclude=./share/kubehenge/headlamp/headlamp-server -C dist/stage .
	tar -rf dist/stage.tar --owner=0 --group=0 --mode=0755 -C dist/stage ./bin/kubehenge ./share/kubehenge/headlamp/headlamp-server
	gzip -n -c dist/stage.tar > dist/kubehenge_$(VERSION)_linux_amd64.tar.gz && rm dist/stage.tar
	cd dist && sha256sum kubehenge_$(VERSION)_linux_amd64.tar.gz > kubehenge_$(VERSION)_SHA256SUMS
	rm -rf dist/stage
	sed -e 's/^KUBEHENGE_VERSION=.*/KUBEHENGE_VERSION=$(VERSION)/' \
		-e "s/^KUBEHENGE_SHA256=.*/KUBEHENGE_SHA256=$$(cut -d' ' -f1 dist/kubehenge_$(VERSION)_SHA256SUMS)/" \
		appliance/install.sh > dist/install.sh
	cd dist && sha256sum install.sh >> kubehenge_$(VERSION)_SHA256SUMS

.PHONY: release-pins
release-pins: web gateway-api
	go run ./cmd/kubehenge release pins pkg/provisioner/releasepins.txt

TOFU_VERSION = $(patsubst v%,%,$(shell sed -n 's/^TOFU_TAG=//p' appliance/install.sh))
TOFU_SHA256 = $(shell sed -n 's/^TOFU_SHA256=//p' appliance/install.sh)
.PHONY: index
index: gateway-api
	CGO_ENABLED=0 go build -trimpath -ldflags='$(RELEASE_LDFLAGS)' -o dist/kubehenge-release ./cmd/kubehenge
	dist/kubehenge-release release index $(if $(PREVIOUS),--previous $(PREVIOUS)) --version $(VERSION) \
		--url https://github.com/kubehenge/kubehenge/releases/download/v$(VERSION)/kubehenge_$(VERSION)_linux_amd64.tar.gz \
		--sha256 $$(sed -n 's/  kubehenge_$(VERSION)_linux_amd64.tar.gz$$//p' dist/kubehenge_$(VERSION)_SHA256SUMS) \
		--tofu-version $(TOFU_VERSION) \
		--tofu-url https://github.com/opentofu/opentofu/releases/download/v$(TOFU_VERSION)/tofu_$(TOFU_VERSION)_linux_amd64.tar.gz \
		--tofu-sha256 $(TOFU_SHA256) > dist/index.json

.PHONY: image
image: web gateway-api
	sh scripts/ko.sh $(KO_DIR)
	KO_DOCKER_REPO=$(IMAGE) KO_CONFIG_PATH=cmd/kubehenge $(KO_DIR)/ko build --bare --sbom=none $(KO_FLAGS) ./cmd/kubehenge

.PHONY: capmox-image
capmox-image:
	sh scripts/provider-image.sh $(KO_DIR) capmox $(CAPMOX_IMAGE) $(KO_FLAGS)

.PHONY: helm-addon-image
helm-addon-image:
	sh scripts/provider-image.sh $(KO_DIR) helm-addon $(HELM_ADDON_IMAGE) $(KO_FLAGS)

.PHONY: proxmox-csi-image
proxmox-csi-image:
	sh scripts/provider-image.sh $(KO_DIR) proxmox-csi $(PROXMOX_CSI_IMAGE) $(KO_FLAGS)

.PHONY: verify-providers
verify-providers:
	sh scripts/verify-providers.sh

.PHONY: verify-talos-pins
verify-talos-pins: web gateway-api
	sh scripts/verify-talos-pins.sh
	go run ./cmd/kubehenge release pins --check pkg/provisioner/releasepins.txt

.PHONY: lint
lint: lint-go lint-gopls lint-other

.PHONY: lint-other
lint-other: lint-web lint-tofu lint-helm lint-shell lint-actions lint-yaml lint-markdown lint-changelog lint-docker lint-typos lint-renovate

FILES = git ls-files --cached --others --exclude-standard
SHELL_SCRIPTS := test/e2e/*.sh test/e2e/ci/*.sh test/integration/*.sh test/unit/*.sh appliance/*.sh appliance/pve-entry/*.sh scripts/*.sh website/*.sh pkg/installer/*.sh pkg/provisioner/*.sh pkg/templates/*/*.sh charts/kubehenge/files/*.sh
SHFMT_FLAGS := -i 4 -ci -sr
YAMLLINT := uv run --locked --project scripts/lint yamllint
ZIZMOR := uv run --locked --project scripts/lint zizmor
MARKDOWNLINT := npm --prefix web exec --no -- markdownlint-cli2
GOVULNCHECK := go tool govulncheck

.PHONY: fmt
fmt: web/node_modules/.package-lock.json
	golangci-lint fmt ./...
	$(TOFU) fmt -recursive
	shfmt $(SHFMT_FLAGS) -w $(SHELL_SCRIPTS)
	cd web && npm run fmt
	npm --prefix web exec --no -- oxfmt -c web/.oxfmtrc.json appliance/pve-entry $(WEBSITE_CODE)

# govulncheck fails on a known vulnerability only where the code calls into it, for the system it runs on:
# GOOS would also build govulncheck itself for another one.
# golangci-lint gives up on its per-user lock at the first error from the lock file, even with
# --allow-serial-runners, and gates in several worktrees at once meet that error. Its cache is safe
# to share, so they lint side by side instead.
LINT_GO := CGO_ENABLED=0 GOMAXPROCS=4 GOMEMLIMIT=2GiB nice -n 10 golangci-lint run --allow-parallel-runners
LINT_GO_INPUTS := '*.go' go.mod go.sum .golangci.yml
LINT_GO_SYSTEMS = $(or $(LINT_GO_OS),linux windows)
.PHONY: lint-go
lint-go: web gateway-api
	go mod tidy -diff
	golangci-lint config verify
	key=$$({ git ls-files -s -- $(LINT_GO_INPUTS); git diff HEAD -- $(LINT_GO_INPUTS); \
		git ls-files -o --exclude-standard -z -- '*.go' | xargs -0 -r git hash-object; \
		golangci-lint version; echo $(LINT_GO_SYSTEMS); } | sha256sum | cut -c1-16); \
	if [ -f "dist/lint-go/$$key" ]; then echo "golangci-lint: these inputs passed before"; \
	else for os in $(LINT_GO_SYSTEMS); do GOOS=$$os $(LINT_GO) ./... || exit 1; done && \
		mkdir -p dist/lint-go && touch "dist/lint-go/$$key"; fi
	$(GOVULNCHECK) ./...

# gopls check exits 0 with findings, so any output fails the step.
GOPLS_MOD := scripts/gopls/go.mod
LINT_GOPLS_INPUTS := '*.go' go.mod go.sum $(GOPLS_MOD) scripts/gopls/go.sum
.PHONY: lint-gopls
lint-gopls: web gateway-api
	key=$$({ git ls-files -s -- $(LINT_GOPLS_INPUTS); git diff HEAD -- $(LINT_GOPLS_INPUTS); \
		git ls-files -o --exclude-standard -z -- '*.go' | xargs -0 -r git hash-object; } | sha256sum | cut -c1-16); \
	if [ -f "dist/lint-gopls/$$key" ]; then echo "gopls check: these inputs passed before"; exit 0; fi; \
	gopls=$$(go tool -modfile=$(GOPLS_MOD) -n gopls) && log=$$(mktemp) && \
	if git ls-files '*.go' | GOFLAGS=-tags=e2e,integration GOMAXPROCS=2 GOMEMLIMIT=2GiB xargs -n 400 nice -n 19 "$$gopls" check -severity=info >"$$log" 2>&1 \
		&& [ ! -s "$$log" ]; then rm -f "$$log"; mkdir -p dist/lint-gopls && touch "dist/lint-gopls/$$key"; \
	else cat "$$log"; rm -f "$$log"; echo "gopls check: findings above (or gopls failed)"; exit 1; fi

WEBSITE_CODE := website/prepare.js website/check-scripts.js website/check-layers.js website/.vitepress/config.mts website/.vitepress/theme website/lighthouserc.cjs
.PHONY: lint-web
lint-web: web/node_modules/.package-lock.json
	cd web && npm run lint
	npm --prefix web exec --no -- oxfmt --check -c web/.oxfmtrc.json appliance/pve-entry $(WEBSITE_CODE)
	npm --prefix web exec --no -- oxlint -c appliance/pve-entry/.oxlintrc.json --deny-warnings --report-unused-disable-directives appliance/pve-entry
	npm --prefix web exec --no -- stylelint --config web/stylelint.config.mjs --max-warnings 0 'web/src/**/*.css' 'website/.vitepress/theme/**/*.css'

.PHONY: lint-typos
lint-typos:
	typos

.PHONY: tofu-init
tofu-init: providers
	set -e; for m in $(MODULES); do $(TOFU) -chdir=$$m init -backend=false -input=false -lockfile=readonly >/dev/null; done

# fmt gets the configuration's directories: from the root it walks web/node_modules, which npm ci may be rebuilding beside it.
.PHONY: lint-tofu
lint-tofu: tofu-init
	$(TOFU) fmt -check -recursive -diff $(MODULES) test/e2e/ci
	set -e; for m in $(MODULES); do \
		$(TOFU) -chdir=$$m validate; \
		tflint --chdir=$$m --recursive --config=$(CURDIR)/management-cluster/.tflint.hcl; \
	done

LINT_IMAGE := ghcr.io/kubehenge/kubehenge@sha256:0000000000000000000000000000000000000000000000000000000000000000
.PHONY: lint-helm
lint-helm:
	helm lint --strict charts/kubehenge --values pkg/provisioner/testdata/integration-values.yaml
	helm lint --strict management-cluster/charts/cluster-api-providers --set image=$(LINT_IMAGE)

.PHONY: lint-shell
lint-shell:
	@# SC2312 is off: from ShellCheck 0.12 it reads sh as having pipefail, which the runners' dash lacks.
	shellcheck -x -P SCRIPTDIR -o all -e SC2312 -S style $(SHELL_SCRIPTS)
	shfmt $(SHFMT_FLAGS) -d $(SHELL_SCRIPTS)
	@# A checkout on a file system without modes records none, and the workflows run scripts directly.
	@git ls-files -s '*.sh' | awk '$$1 != "100755" { print $$4 ": not executable in git; git update-index --chmod=+x " $$4; bad = 1 } END { exit bad }'

# zizmor runs its online audits too when GH_TOKEN is set; ZIZMOR_FLAGS=--format=github has CI
ZIZMOR_FLAGS ?=
.PHONY: lint-actions
lint-actions:
	actionlint .github/workflows/*.yml
	$(ZIZMOR) --persona=auditor $(ZIZMOR_FLAGS) .github/workflows/

.PHONY: advisories
advisories: web gateway-api
	$(GOVULNCHECK) ./...
	$(ZIZMOR) --persona=auditor $(ZIZMOR_FLAGS) .github/workflows/

.PHONY: lint-yaml
lint-yaml:
	$(YAMLLINT) --strict $$($(FILES) '*.yml' '*.yaml' ':!:*/templates/*')

.PHONY: lint-markdown
lint-markdown: web/node_modules/.package-lock.json
	$(MARKDOWNLINT) $$($(FILES) '*.md')

# re2, the regex engine Renovate runs, needs its install script (allowScripts); without it regexes follow
# JavaScript's rules.
scripts/lint/node_modules/.package-lock.json: scripts/lint/package-lock.json
	npm --prefix scripts/lint ci --no-fund --no-audit --strict-allow-scripts
	touch $@

.PHONY: lint-renovate
lint-renovate: scripts/lint/node_modules/.package-lock.json
	npm --prefix scripts/lint exec --no -- renovate-config-validator --strict --no-global renovate.json

.PHONY: lint-changelog
lint-changelog:
	sh scripts/changelog.sh check

.PHONY: lint-docker
lint-docker:
	hadolint --failure-threshold style test/e2e/pve/Dockerfile pkg/templates/el/*Containerfile

.PHONY: unit
unit: unit-go unit-web unit-tofu unit-shell

.PHONY: unit-go
unit-go: web gateway-api capmox-crds
	KUBEHENGE_REQUIRE_ALLOY=1 go test -race ./...

.PHONY: unit-web
unit-web: web/node_modules/.package-lock.json
	cd web && npm test

# tofu test starts each of the three providers' plugins about 140 times, one process per run block
# phase, and Go's plugin client gives each a minute to answer. Beside the race tests of every package
# the starts queue for a core, so in a whole run it waits for them.
ifneq ($(filter test unit,$(MAKECMDGOALS)),)
unit-tofu: | unit-go
endif

.PHONY: unit-tofu
unit-tofu: tofu-init capi-operator-chart
	set -e; for m in $(MODULES); do $(TOFU) -chdir=$$m test; done
	$(MAKE) unit-talos-config

TALOS_PLANS := $(or $(TMPDIR),/tmp)/kubehenge-talos-plans.json
.PHONY: unit-talos-config
unit-talos-config:
	$(TOFU) -chdir=management-cluster test -test-directory=tests/talos -json -verbose > $(TALOS_PLANS)
	KUBEHENGE_TALOS_PLANS=$(TALOS_PLANS) go test -count=1 ./management-cluster/tests/talos

UNIT_SHELL := $(patsubst test/unit/%.sh,unit-shell-%,$(wildcard test/unit/*.sh))
.PHONY: unit-shell
unit-shell: $(UNIT_SHELL)

.PHONY: $(UNIT_SHELL)
$(UNIT_SHELL): unit-shell-%: test/unit/%.sh
	sh $<

.PHONY: test
test: lint unit

INTEGRATION_ASSETS ?= $(subst \,/,$(shell go env GOPATH))/kubehenge-integration
.PHONY: integration
integration: web gateway-api
	test/integration/assets.sh $(INTEGRATION_ASSETS)
	KUBEBUILDER_ASSETS=$(INTEGRATION_ASSETS)/bin KUBEHENGE_INTEGRATION_CRDS=$(INTEGRATION_ASSETS)/crds \
		go test -tags integration -count=1 -run '^TestIntegration' ./pkg/...

.PHONY: ci-integration
ci-integration: integration verify-providers verify-talos-pins

.PHONY: e2e-management-cluster
e2e-management-cluster: capi-operator-chart providers
	TOFU=$(TOFU) test/e2e/management-cluster.sh $(DIR)

.PHONY: e2e-management-cluster-upgrade
e2e-management-cluster-upgrade: capi-operator-chart providers
	TOFU=$(TOFU) test/e2e/management-cluster-upgrade.sh $(DIR)

.PHONY: e2e-workload-cluster
e2e-workload-cluster:
	test/e2e/workload-cluster.sh $(CLASS) $(VERSION) $(UPGRADE)

.PHONY: e2e-rancher
e2e-rancher:
	test/e2e/rancher.sh

.PHONY: e2e-cluster-mesh
e2e-cluster-mesh:
	test/e2e/cluster-mesh.sh

.PHONY: e2e-node-image-refresh
e2e-node-image-refresh:
	test/e2e/node-image-refresh.sh

.PHONY: e2e-autoscaler
e2e-autoscaler:
	test/e2e/autoscaler.sh

.PHONY: e2e-control-plane-ha
e2e-control-plane-ha:
	test/e2e/control-plane-ha.sh

.PHONY: e2e-change-mix
e2e-change-mix:
	test/e2e/change-mix.sh

.PHONY: e2e-two-nodes
e2e-two-nodes:
	test/e2e/two-nodes.sh

.PHONY: e2e-templates
e2e-templates:
	go test -tags e2e -timeout 3h -count=1 -v -run TestTemplatesEndToEnd ./pkg/templates/

.PHONY: e2e-interface
e2e-interface:
	go test -tags e2e -timeout 10m -count=1 -v -run TestInterfaceKubeconfigEndToEnd ./pkg/appliance/

.PHONY: e2e-appliance
e2e-appliance:
	test/e2e/appliance.sh $(RELEASE) $(NEWER) $(NEWEST) $(SETTINGS)

.PHONY: e2e-appliance-upgrade
e2e-appliance-upgrade:
	test/e2e/appliance-upgrade.sh $(PUBLISHED_INSTALL) $(PUBLISHED) $(RELEASE) $(SETTINGS)

.PHONY: e2e-management-grow
e2e-management-grow: capi-operator-chart providers
	TOFU=$(TOFU) test/e2e/management-grow.sh $(DIR)

.PHONY: e2e-volumes
e2e-volumes:
	go test -tags e2e -timeout 30m -count=1 -v -run TestVolumesEndToEnd ./pkg/provisioner/
