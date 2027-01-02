# Build, test and lint myLab. Run "make" to list the targets.
#
# Keep this file working with GNU Make 3.81, the version macOS ships.

MODULE := github.com/analitika-tech/mylab

# The build information stamped into the binaries. It's computed once per make
# run, so every binary of a build gets the same values. Override it on the
# command line, as the image build does: make build VERSION=1.2.3. The version
# is SemVer, computed from the release tags in the commit's history.
VERSION := $(shell build/version.sh || echo 0.0.0-dev)
COMMIT := $(shell git rev-parse --verify --quiet HEAD 2>/dev/null || echo unknown)
BUILT_AT := $(shell date -u +%Y-%m-%dT%H:%M:%SZ)

BUILDINFO := $(MODULE)/internal/platform/buildinfo
LDFLAGS := -X $(BUILDINFO).version=$(VERSION) -X $(BUILDINFO).commit=$(COMMIT) -X $(BUILDINFO).builtAt=$(BUILT_AT)
GO_BUILD := CGO_ENABLED=0 go build -trimpath -ldflags '$(LDFLAGS)'

BINARIES := bin/mylab-master bin/mylab-worker bin/labctl

# The worker runs on the managed servers. "make worker-binaries" builds it for
# each of these platforms; WRK-02 and WRK-05 rely on the layout of its output.
WORKER_PLATFORMS := linux/amd64 linux/arm64
WORKER_DIST := dist/worker

# labctl runs on people's machines. "make cli-binaries" builds it for each of
# these platforms, in the layout of the worker's.
CLI_PLATFORMS := linux/amd64 linux/arm64 darwin/amd64 darwin/arm64 windows/amd64 windows/arm64
CLI_DIST := dist/cli
# $(call cli_binary,OS/ARCH) is the path of a platform's binary in CLI_DIST.
cli_binary = $(1)/labctl$(if $(filter windows/%,$(1)),.exe)

# The docs of the earlier releases, which the platform image carries beside
# its own (REL-04): "make docs-versions" writes the newest patch of each
# earlier minor line's into it, from the release tags.
DOCS_DIST := dist/docs

# The Debian image that "make unit-check" verifies the worker's systemd unit
# in: the platform image's base (build/master.Dockerfile).
DEBIAN_IMAGE := debian:trixie-slim@sha256:8aa5a7bf5a1955bddbe7d74fcdd0b91ab30e74362a8b73af672b0481b35b44a0
WORKER_UNIT := packaging/systemd/mylab-worker.service

# Linux has sha256sum; macOS may only have shasum. Both print the same format.
SHA256SUM = $(shell command -v sha256sum >/dev/null 2>&1 && echo sha256sum || echo 'shasum -a 256')

# Tools are installed into bin/ under a versioned name, so that changing a pin
# installs the new version. CI reads the same pin.
GOLANGCI_LINT_VERSION := $(shell cat .golangci-lint-version)
GOLANGCI_LINT := bin/golangci-lint-$(GOLANGCI_LINT_VERSION)
GOVULNCHECK_VERSION := v1.10.0
GOVULNCHECK := bin/govulncheck-$(GOVULNCHECK_VERSION)
# actionlint checks the GitHub Actions workflows, whose mistakes otherwise
# show only when they run: on main's pushes, release tags and the nightly
# run. .github/actionlint.yaml names the self-hosted runners' label.
ACTIONLINT_VERSION := v1.7.7
ACTIONLINT := bin/actionlint-$(ACTIONLINT_VERSION)
SQLC_VERSION := v1.31.1
SQLC := bin/sqlc-$(SQLC_VERSION)
# templ compiles the web UI's templates (DESIGN §13) into Go. Its version is
# the one go.mod requires, since the code it generates calls the module's
# runtime library.
TEMPL_VERSION := $(shell awk '$$1 == "github.com/a-h/templ" { print $$2 }' go.mod)
TEMPL := bin/templ-$(TEMPL_VERSION)
# go-licenses tells the licences of the Go modules that the binaries link,
# which NOTICE lists (REL-09, build/notice.sh).
GO_LICENSES_VERSION := v2.0.1
GO_LICENSES := bin/go-licenses-$(GO_LICENSES_VERSION)

# "go install pkg@version" ignores the toolchain line in go.mod, and a linter
# built with an older Go can't load this module. So tools are built with the
# toolchain go.mod selects.
GO_TOOLCHAIN = $(shell go env GOVERSION)
GO_INSTALL = GOBIN='$(CURDIR)/bin' GOTOOLCHAIN=$(GO_TOOLCHAIN) go install

# The dev lab (dev/README.md): the shared tree's, which git's common directory
# names, so that every worktree drives the one lab, with its secrets, and
# make lab-use points it at the worktree (DEV-01), or the tree that git's
# setting mylab.labhome names, a lab that another checkout runs. LAB_HOME=.
# drives this tree's, to work on the lab itself. LABSH is its script, which
# runs the tests of this tree.
LAB_HOME ?= $(shell git config --get mylab.labhome 2>/dev/null || { d="$$(git rev-parse --path-format=absolute --git-common-dir 2>/dev/null)" && dirname "$$d"; } || pwd)
LAB := docker compose -f $(LAB_HOME)/dev/compose.yaml
LABSH := REPO='$(CURDIR)' $(LAB_HOME)/dev/scripts/lab.sh

# A heavy job runs under the machine's heavy lock, so that one runs at a
# time, at a lower priority and with GOFLAGS=-p=6, and on the runners just
# runs (DEV-01, dev/scripts/heavy.sh): tests, lint, image builds and the
# end-to-end suite. The whole unit suite, the authorization matrix and the
# whole end-to-end suite run on the runners only; locally, make check runs
# the tests of the changed packages.
HEAVY := dev/scripts/heavy.sh

# The branch that make vet-changed, lint-changed and test-changed compare
# with (dev/scripts/changed.sh).
BASE ?= origin/main

# The VM that "make lab-ssh" connects to: 1 to 4, or 5 to 7 of lab-bare and
# lab-k8s.
N ?= 1

.DEFAULT_GOAL := help

.PHONY: help build test authz fuzz vet lint fmt generate generate-check compose-check vuln actionlint notice notice-check public-check check check-steps ci worker-image \
	vet-changed lint-changed test-changed \
	worker-binaries cli-binaries docs-versions unit-check image smoke test-isolation require-commit print-buildinfo clean $(BINARIES) web-vendor web-watch \
	lab-secrets lab-up lab-stop lab-down lab-reset lab-restore lab-logs lab-ssh lab-seed lab-bare lab-k8s lab-ext-k8s \
	lab-use lab-status lab-seed-data lab-snapshot lab-test \
	installer installer-check installer-smoke \
	e2e e2e-steps e2e-image e2e-up e2e-up-steps e2e-start e2e-restore e2e-snapshot e2e-drop-snapshot e2e-run e2e-down e2e-affected e2e-coverage

help: ## List the targets
	@echo 'Usage: make <target>'
	@echo
	@awk 'BEGIN { FS = ":.*## " } /^[a-z][a-z-]*:.*## / { printf "  %-16s %s\n", $$1, $$2 }' $(MAKEFILE_LIST)

build: $(BINARIES) ## Build the binaries into bin/, stamped with the build information

# Phony: go build decides what's out of date.
$(BINARIES): bin/%:
	$(GO_BUILD) -o $@ ./cmd/$*

# Every test but the authorization matrix, which make authz runs: under the
# race detector, which instruments every access of the pure-Go SQLite, the
# matrix took most of the time of all the tests together (REL-06). It's the
# runners' (DEV-01): locally, make test-changed.
test: ## Run every test with the race detector, except the authorization matrix: on the runners (locally, test-changed)
	$(HEAVY) go test -race -count=1 -timeout 45m -skip '^TestAuthorizationMatrix$$' ./...

# The authorization matrix, without the race detector: it checks each call's
# outcome, not concurrency, which the handlers' own packages test under
# make test's -race (REL-06, DESIGN §12).
authz: ## Run the authorization matrix, without the race detector: on the runners
	$(HEAVY) go test -count=1 -timeout 45m -run '^TestAuthorizationMatrix$$' ./cmd/mylab-master

FUZZTIME ?= 60s

fuzz: ## Fuzz the decoding of the protocol's frames for FUZZTIME (60s)
	$(HEAVY) go test -run '^$$' -fuzz '^FuzzDecode$$' -fuzztime $(FUZZTIME) ./protocol

vet: ## Run go vet
	go vet ./...

lint: $(GOLANGCI_LINT) ## Run golangci-lint on everything: on the runners (locally, lint-changed)
	$(HEAVY) $(GOLANGCI_LINT) run

# The checks of the packages that the branch changes against BASE, which
# make check runs (DEV-01).
vet-changed: ## Run go vet on the packages that the branch changes against BASE (origin/main)
	@BASE='$(BASE)' dev/scripts/changed.sh vet

lint-changed: $(GOLANGCI_LINT) ## Run golangci-lint on the packages that the branch changes against BASE
	@BASE='$(BASE)' LINT='$(GOLANGCI_LINT)' $(HEAVY) dev/scripts/changed.sh lint

test-changed: ## Run the tests of the packages that the branch changes against BASE, without -race or the authorization matrix
	@BASE='$(BASE)' $(HEAVY) dev/scripts/changed.sh test

fmt: $(GOLANGCI_LINT) $(TEMPL) ## Format the code and the web UI's templates
	$(GOLANGCI_LINT) fmt
	$(TEMPL) fmt internal/web

# The templates come before go generate, which builds the master.
generate: $(SQLC) $(TEMPL) ## Regenerate the generated files: the query code (sqlc.yaml), the web UI's templates, then go generate (api/openapi.json)
	$(SQLC) generate
	$(TEMPL) generate -path internal/web
	go generate ./...

generate-check: generate ## Fail if generated files are stale (stage your changes first)
	@git --no-pager diff --exit-code || { \
		echo >&2 'generate-check: the files above differ from the index. Either "make generate" changed them, or your changes are unstaged.'; \
		exit 1; \
	}
	@untracked="$$(git ls-files --others --exclude-standard)"; \
	if [ -n "$$untracked" ]; then \
		printf >&2 'generate-check: untracked files. Either "make generate" created them, or they are unstaged:\n%s\n' "$$untracked"; \
		exit 1; \
	fi

compose-check: ## Validate the compose files: dev/'s, and deploy/'s with .env.example and each override
	@status=0; \
	for f in $$(find dev -name 'compose*.yaml' | sort); do \
		echo "docker compose -f $$f config -q"; \
		docker compose -f "$$f" config -q || status=1; \
	done; \
	deploy/check.sh || status=1; \
	exit $$status

# govulncheck gets the Go version from the go command with modules off, so a go
# older than go.mod's toolchain line reports its own version, and the newer
# standard library fails to type-check (go.dev/issue/68495). So the toolchain
# go.mod selects comes first on PATH.
vuln: $(GOVULNCHECK) ## Check the code and its dependencies for known vulnerabilities
	PATH="$$(go env GOROOT)/bin:$$PATH" $(GOVULNCHECK) ./...

actionlint: $(ACTIONLINT) ## Check the GitHub Actions workflows with actionlint
	$(ACTIONLINT) -config-file .github/actionlint.yaml .github/workflows/*.yml

notice: $(GO_LICENSES) ## Write NOTICE: the Go modules that the binaries link, with their licences
	GO_LICENSES=$(GO_LICENSES) build/notice.sh

notice-check: $(GO_LICENSES) ## Fail if NOTICE is stale, or a module's licence isn't one that AGPL-3.0 code may link
	GO_LICENSES=$(GO_LICENSES) build/notice.sh --check

# Not in check while the code of conduct's contact address is a placeholder,
# which fails it on purpose until a maintainer fills it in: CI's public job
# runs it, for a pull request and for a release.
public-check: ## Fail if a tracked file names an internal host, address, VPN or account, or holds a placeholder (build/check-public.sh)
	build/check-public.sh

# install.sh and update.sh, which each release has (packaging/install/,
# build/installer.sh): their checks in containers of Debian, Ubuntu and Rocky
# Linux, with a stand-in for docker, and a real install of the platform's
# image, and update to it, with Docker Engine in the dev lab's VM. CI runs the first, and release.yml the second, on the
# candidate, before it publishes.
installer: ## Write install.sh, update.sh and their archive, as a release has them, to dist/installer/
	build/installer.sh '$(VERSION)' dist/installer

installer-check: ## Check install.sh and update.sh: shellcheck, and their tests on Debian, Ubuntu and Rocky Linux with a stand-in for docker (RUN=<regexp> for some)
	$(HEAVY) test/installer/check.sh $(if $(RUN),'$(RUN)')

installer-smoke: docs-versions ## Build the platform image as mylab-platform:installer, install it with install.sh, and update the previous release to it, in a VM with Docker Engine
	$(HEAVY) docker buildx build --load -f build/master.Dockerfile -t mylab-platform:installer \
		--build-arg VERSION=$(VERSION) --build-arg COMMIT=$(COMMIT) --build-arg BUILT_AT=$(BUILT_AT) .
	$(HEAVY) test/installer/smoke.sh mylab-platform:installer '$(VERSION)'

# The local checks of the definition of done (DEV-01), under one heavy lock:
# the whole unit suite, the authorization matrix and lint of everything run
# on the runners, for a pull request.
check: ## Run the local checks: build, and vet, lint and tests of the changed packages; generated code, NOTICE, compose files, workflows, e2e list, installer
	@$(HEAVY) $(MAKE) --no-print-directory check-steps

check-steps: build vet-changed lint-changed test-changed generate-check notice-check compose-check actionlint e2e-coverage public-check installer-check

# The runners' checks, all of them: on the runners, not the laptop.
ci: ## Run the checks of CI's lint, test, authz and generate jobs: the full suites
	@$(HEAVY) $(MAKE) --no-print-directory lint test authz generate-check

worker-binaries: ## Build the worker for each platform into dist/worker/, with SHA256SUMS and VERSION
	rm -rf $(WORKER_DIST)
	@set -e; for p in $(WORKER_PLATFORMS); do \
		echo "GOOS=$${p%/*} GOARCH=$${p#*/} $(GO_BUILD) -o $(WORKER_DIST)/$$p/mylab-worker ./cmd/mylab-worker"; \
		GOOS=$${p%/*} GOARCH=$${p#*/} $(GO_BUILD) -o $(WORKER_DIST)/$$p/mylab-worker ./cmd/mylab-worker; \
	done
	cd $(WORKER_DIST) && $(SHA256SUM) $(addsuffix /mylab-worker,$(WORKER_PLATFORMS)) > SHA256SUMS
	echo '$(VERSION)' > $(WORKER_DIST)/VERSION

# It writes the same files each time, over the last build's.
cli-binaries: ## Build labctl for each platform into dist/cli/, with SHA256SUMS and VERSION
	@set -e; for f in $(foreach p,$(CLI_PLATFORMS),$(call cli_binary,$(p))); do \
		arch=$${f%/*}; os=$${arch%/*}; arch=$${arch#*/}; \
		echo "GOOS=$$os GOARCH=$$arch $(GO_BUILD) -o $(CLI_DIST)/$$f ./cmd/labctl"; \
		GOOS=$$os GOARCH=$$arch $(GO_BUILD) -o $(CLI_DIST)/$$f ./cmd/labctl; \
	done
	cd $(CLI_DIST) && $(SHA256SUM) $(foreach p,$(CLI_PLATFORMS),$(call cli_binary,$(p))) > SHA256SUMS
	echo '$(VERSION)' > $(CLI_DIST)/VERSION

# The image's build context has no .git, so the image builds run it first,
# and copy what it writes (build/master.Dockerfile).
docs-versions: ## Write the docs of the newest patch of each earlier minor release into dist/docs/, from the release tags, for the image
	build/docs-versions.sh '$(VERSION)' $(DOCS_DIST)

# systemd-analyze checks that ExecStart's binary exists and is executable,
# not that it runs: the amd64 build serves on any host. It only warns of an
# unknown key or a bad value, so any output fails the check. docker cp puts
# the files in rather than bind mounts, which an engine that doesn't see this
# directory can't make, such as a remote one's.
unit-check: ## Verify the worker's systemd unit with systemd-analyze, in Debian; needs make worker-binaries
	id="$$(docker create --pull missing -e DEBIAN_FRONTEND=noninteractive $(DEBIAN_IMAGE) sh -euc '\
			apt-get update -qq; \
			apt-get install -qq -y --no-install-recommends systemd >/dev/null; \
			out=$$(systemd-analyze verify /etc/systemd/system/mylab-worker.service 2>&1) || { echo "$$out"; exit 1; }; \
			if [ -n "$$out" ]; then echo "$$out"; exit 1; fi; \
			echo "systemd-analyze verify: ok"')" \
		&& trap 'docker rm -f "$$id" >/dev/null' EXIT \
		&& docker cp '$(CURDIR)/$(WORKER_UNIT)' "$$id:/etc/systemd/system/mylab-worker.service" \
		&& docker cp '$(CURDIR)/$(WORKER_DIST)/linux/amd64/mylab-worker' "$$id:/usr/local/bin/mylab-worker" \
		&& docker start --attach "$$id"

image: docs-versions ## Build the platform image, tagged mylab-platform:dev
	$(HEAVY) docker buildx build --load -f build/master.Dockerfile -t mylab-platform:dev \
		--build-arg VERSION=$(VERSION) --build-arg COMMIT=$(COMMIT) --build-arg BUILT_AT=$(BUILT_AT) .

worker-image: ## Build the worker's image for a connected Kubernetes cluster, tagged mylab-worker:<version> (K8S-11)
	$(HEAVY) docker buildx build --load -f build/master.Dockerfile --target worker -t mylab-worker:$(VERSION) \
		--build-arg VERSION=$(VERSION) --build-arg COMMIT=$(COMMIT) --build-arg BUILT_AT=$(BUILT_AT) .

# The production deployment's smoke test (REL-01): deploy/compose.yaml with
# Caddy, on this image, then the runs that must fail: the master without a
# capability, and with no-new-privileges. No workflow runs it: run it before
# pushing and merging, and before a release tag.
smoke: docs-versions ## Build the platform image as mylab-platform:smoke, and run the production deployment's smoke test on it, and the runs that must fail
	$(HEAVY) docker buildx build --load -f build/master.Dockerfile -t mylab-platform:smoke \
		--build-arg VERSION=$(VERSION) --build-arg COMMIT=$(COMMIT) --build-arg BUILT_AT=$(BUILT_AT) .
	SMOKE_VERSION=$(VERSION) $(HEAVY) deploy/smoke/run.sh mylab-platform:smoke
	$(HEAVY) deploy/smoke/fails.sh mylab-platform:smoke

# The runner's isolation test (DESIGN §6.7) runs in the platform image as the
# master does: as uid 10001, in a container with the four capabilities that
# production gives the master's, and no others. CI's isolation job runs the
# same.
test-isolation: ## Run the playbook runner's isolation test in the platform image
	$(HEAVY) docker buildx build --load --target isolation-test -t mylab-platform:isolation-test -f build/master.Dockerfile .
	$(HEAVY) docker run --rm --init --user 10001:10001 --cap-drop ALL --cap-add CHOWN --cap-add KILL \
		--cap-add SETGID --cap-add SETUID mylab-platform:isolation-test

# The end-to-end suite (E2E-03, test/e2e/): a fresh deployment of the platform
# image, as production runs it, with a mail server, a registry and four VMs,
# which a Go suite drives through labctl. make e2e builds the image, and runs
# the suite on a new environment, which it removes afterwards, unless
# E2E_KEEP=1. make e2e-up, e2e-run and e2e-down are its parts, for working on
# one area: make e2e-run E2E_RUN=09 runs area 9. dev/README.md has the rest.
#
# E2E_IMAGE names another image, which isn't built then, and E2E_VERSION the
# version that its /version must report. E2E_WORKER_IMAGE is the worker's
# image of that version, which areas 27 and 40 run in the customer's cluster
# (K8S-11): built with E2E_IMAGE, and given with it. E2E_WORKER_IMAGE=none
# goes without it, and without those areas.
E2E_IMAGE ?= mylab-platform:e2e
E2E_VERSION ?= $(VERSION)
E2E_WORKER_IMAGE ?= mylab-worker:$(E2E_VERSION)
E2E := E2E_IMAGE='$(E2E_IMAGE)' E2E_VERSION='$(E2E_VERSION)' E2E_WORKER_IMAGE='$(E2E_WORKER_IMAGE)' test/e2e/env.sh

# The image's build and the suite run under one heavy lock.
e2e: ## Build the platform image as mylab-platform:e2e, and run the end-to-end suite on a new environment: on the runners
	@$(HEAVY) $(MAKE) --no-print-directory e2e-steps

e2e-steps: e2e-image
	$(E2E) all

e2e-image:
ifeq ($(origin E2E_IMAGE),file)
	build/docs-versions.sh '$(VERSION)' $(DOCS_DIST)
	$(HEAVY) docker buildx build --load -f build/master.Dockerfile -t $(E2E_IMAGE) \
		--build-arg VERSION=$(VERSION) --build-arg COMMIT=$(COMMIT) --build-arg BUILT_AT=$(BUILT_AT) .
ifneq ($(E2E_WORKER_IMAGE),none)
	$(HEAVY) docker buildx build --load -f build/master.Dockerfile --target worker -t $(E2E_WORKER_IMAGE) \
		--build-arg VERSION=$(VERSION) --build-arg COMMIT=$(COMMIT) --build-arg BUILT_AT=$(BUILT_AT) .
endif
endif

e2e-up: ## Start the end-to-end suite's environment, and wait until it's healthy
	@$(HEAVY) $(MAKE) --no-print-directory e2e-up-steps

e2e-up-steps: e2e-image
	$(E2E) up

# The same on images that are built already, as ci.yml's e2e job has them.
e2e-start:
	@$(HEAVY) env $(E2E) up

# The environment from the runner's snapshot of it after the setup areas, and
# taking one (test/e2e/snapshot.sh): ci.yml's e2e job's. KEY is what
# dev/tools/e2e-areas --key prints. e2e-restore fails when there's no such
# snapshot.
e2e-restore:
	@$(HEAVY) env $(E2E) restore '$(KEY)'

e2e-snapshot:
	@$(HEAVY) env $(E2E) snapshot '$(KEY)'

e2e-drop-snapshot: ## Delete the machine's snapshot of the end-to-end suite's environment
	@test/e2e/env.sh drop-snapshot

# They use the image and the version that e2e-up started the environment
# with.
e2e-run: ## Run the end-to-end suite against the running environment: E2E_RUN=<regexp> picks the areas
	E2E_RUN='$(E2E_RUN)' $(HEAVY) test/e2e/env.sh run

e2e-down: ## Remove the end-to-end suite's environment, volumes included
	test/e2e/env.sh down

# test/e2e/areas.yaml maps the files to the areas. ci.yml's jobs areas and
# e2e choose with the same tool.
e2e-affected: ## Print the end-to-end areas that a pull request of your branch would run, and why: BASE=<ref> compares with another base
	@{ git diff -z --no-renames --name-only "$$(git merge-base '$(or $(BASE),origin/main)' HEAD)"; \
		git ls-files -z --others --exclude-standard; } | go run ./dev/tools/e2e-areas

# The list half of the suite's coverage step, without the environment.
e2e-coverage: bin/labctl ## Check that test/e2e/coverage.yaml lists every labctl command and API operation
	E2E_LABCTL=bin/labctl go test -tags e2e -count=1 -run '^(TestCoverageList|TestCoverageMatcher|TestCoverageCommandOf)$$' ./test/e2e/

# CI runs it before print-buildinfo: what it builds is always a commit's.
require-commit: ## Fail if the version isn't a commit's: with uncommitted changes, or without git's history
	@case '$(VERSION)' in \
	*.dirty) \
		echo >&2 'require-commit: the tree has uncommitted changes, so its version is $(VERSION):'; \
		git status --short --untracked-files=no >&2; \
		exit 1 ;; \
	0.0.0-dev) \
		echo >&2 "require-commit: the commit's version isn't known: the tree has no git history, or a shallow one"; \
		exit 1 ;; \
	esac

print-buildinfo: ## Print the build information as NAME=value lines
	@echo VERSION=$(VERSION)
	@echo COMMIT=$(COMMIT)
	@echo BUILT_AT=$(BUILT_AT)

clean: ## Remove the build output
	rm -rf dist $(BINARIES)

web-vendor: ## Download the web UI's vendored files and icons, check them against their pins, and copy them into internal/web
	@internal/web/vendor.sh

web-watch: $(TEMPL) ## Regenerate the web UI's templates whenever one changes; run "make generate" before committing
	$(TEMPL) generate -path internal/web -watch

lab-secrets: ## Create the dev lab's secrets in dev/.secrets/, if they're missing
	@$(LAB_HOME)/dev/scripts/lab-secrets.sh

# BuildKit's default attestations change with every build, and so would the
# images' IDs. Without them, rebuilding an unchanged image gives the same ID,
# so lab-up doesn't recreate the VMs, which would lose their identities.
# The master's build lands the worker and labctl that it serves, and that the
# VMs and the client run, whenever their source changes (DEV-01).
lab-up: lab-secrets ## Build and start the dev lab, and wait until the master is ready
	BUILDX_NO_DEFAULT_ATTESTATIONS=1 $(LAB) up -d --build --wait --wait-timeout 600
	curl -fsS http://localhost:8080/readyz

# The live lab (DEV-01): a worktree, seeded data, a snapshot, and the tests
# of interest. dev/scripts/lab.sh says what each does.
lab-use: ## Point the lab at a worktree, DIR=<path>, taking its lock, or back at the shared tree without DIR, freeing it; it restores the snapshot (NO_RESET=1 doesn't)
	@$(LABSH) use '$(DIR)'

lab-status: ## Say which directory the lab follows, who holds its lock, its snapshot, and its services
	@$(LABSH) status

lab-seed-data: ## Seed the lab with what the end-to-end suite's setup areas leave: users, projects, servers, workers and swarm (K8S=1: and e2e-k8s)
	@$(LABSH) seed

lab-snapshot: ## Keep the lab's state, for lab-reset: one snapshot, which lab-down deletes
	@$(LABSH) snapshot

lab-reset: ## Restore the lab's snapshot: the database, the VMs, the swarm and the workers
	@$(LABSH) reset

lab-restore: lab-reset ## The same as lab-reset

lab-test: ## Run the end-to-end areas AREAS='(41|42)' against the lab, from the snapshot (NO_RESET=1: as it is)
	@$(LABSH) test '$(AREAS)'

# vm-5 and vm-6 have no container runtime (WRK-08): new servers, as they are
# before worker-install.
lab-bare: lab-secrets ## Start the dev lab's VMs without a container runtime, vm-5 and vm-6
	BUILDX_NO_DEFAULT_ATTESTATIONS=1 $(LAB) --profile bare up -d --build --wait --wait-timeout 300 vm-5 vm-6

# The dev lab's Kubernetes project, kube, with k3s on vm-5 and vm-6, or vm-5 to
# vm-7 as its control plane with K8S_HA=1 (K8S-02): through the lab's master,
# which must be up, or LAB_URL's.
lab-k8s: lab-secrets bin/labctl ## Form the dev lab's Kubernetes project, kube, with k3s on vm-5 and vm-6 (K8S_HA=1: three control-plane nodes)
	@$(LAB_HOME)/dev/scripts/lab-k8s.sh

# A customer's existing Kubernetes cluster, ext-k8s, which the lab doesn't
# form (K8S-11): dev/README.md connects it to a project.
lab-ext-k8s: ## Start ext-k8s, an existing Kubernetes cluster, with the worker's image, for a connected project
	@$(LAB_HOME)/dev/scripts/lab-ext-k8s.sh

lab-stop: ## Stop the dev lab, keeping its state and its snapshot for the next lab-up
	$(LAB) --profile bare --profile k8s-ha --profile ext-k8s stop

lab-down: ## Delete the dev lab: its containers and volumes, and the snapshot; dev/.secrets/ stays
	@$(LABSH) down

lab-logs: ## Follow the dev lab's logs
	$(LAB) logs -f --tail 100

lab-ssh: ## Open a root shell on a lab VM: make lab-ssh N=2 (N is 1 by default)
	@case '$(N)' in 1|2|3|4|5|6|7) ;; *) echo >&2 'lab-ssh: N must be 1 to 7'; exit 2 ;; esac
	@ssh -i $(LAB_HOME)/dev/.secrets/lab_ed25519 -p 222$(N) -o IdentitiesOnly=yes -o StrictHostKeyChecking=no \
		-o UserKnownHostsFile=/dev/null -o LogLevel=ERROR root@127.0.0.1

lab-seed: ## Push traefik/whoami and busybox into the lab registry
	@$(LAB_HOME)/dev/scripts/lab-seed.sh

$(GOLANGCI_LINT):
	$(GO_INSTALL) github.com/golangci/golangci-lint/v2/cmd/golangci-lint@$(GOLANGCI_LINT_VERSION)
	mv bin/golangci-lint $@

$(GOVULNCHECK):
	$(GO_INSTALL) golang.org/x/vuln/cmd/govulncheck@$(GOVULNCHECK_VERSION)
	mv bin/govulncheck $@

$(ACTIONLINT):
	$(GO_INSTALL) github.com/rhysd/actionlint/cmd/actionlint@$(ACTIONLINT_VERSION)
	mv bin/actionlint $@

$(SQLC):
	$(GO_INSTALL) github.com/sqlc-dev/sqlc/cmd/sqlc@$(SQLC_VERSION)
	mv bin/sqlc $@

$(GO_LICENSES):
	$(GO_INSTALL) github.com/google/go-licenses/v2@$(GO_LICENSES_VERSION)
	mv bin/go-licenses $@

$(TEMPL):
	@[ -n '$(TEMPL_VERSION)' ] || { echo >&2 'templ: go.mod requires no version of github.com/a-h/templ'; exit 1; }
	$(GO_INSTALL) github.com/a-h/templ/cmd/templ@$(TEMPL_VERSION)
	mv bin/templ $@
