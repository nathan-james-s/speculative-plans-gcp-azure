include versions.env
export

OPENAPI := specs/001-speculative-plan-platform/contracts/plan-api.openapi.yaml
# The registry path `make images` tags the images with: set it to your own
# (make images REGISTRY=<registry>/<path> TAG=<tag>). The default, localhost/specplan,
# names no one's registry, so an image built without it can't be pushed anywhere
# by mistake.
REGISTRY ?= localhost/specplan
TAG ?= dev
# Every Terraform root: the deployment roots, and the sample estates' roots and
# units (each is planned or applied on its own).
TF_ROOTS := $(shell find deploy examples -name '*.tf' -not -path '*/.terraform/*' -exec dirname {} \; 2>/dev/null | sort -u)

.PHONY: build test lint vulncheck fmt generate images dev tf-validate

build:
	go build -o bin/ ./cmd/...

# The tests, with a provider mirror for the ones that plan with a real provider
# (the generate test needs hashicorp/random): built by images/runner/mirror.sh
# from the packages pinned in images/runner/providers.lock.hcl, under bin/, and
# downloaded only the first time. With SPECPLAN_REQUIRE_PROVIDER_MIRROR=1 a
# missing mirror fails that test instead of skipping it.
PROVIDER_MIRROR ?= $(CURDIR)/bin/provider-mirror
MIRROR_PROVIDERS := random
# null and time: tests/e2e/unmarked_test.go pins that OpenTofu does not mark what
# their data source and time_static copy from a sensitive argument.
MIRROR_PROVIDERS += null time
# The mirror also holds the test-only providers of images/runner/test-providers.hcl
# (never in the runner image): hashicorp/tfcoremock, with which the generate test
# imports a resource whose settable attribute is sensitive.
TEST_MIRROR_PROVIDERS := tfcoremock

test: provider-mirror
	SPECPLAN_PROVIDER_MIRROR=$(PROVIDER_MIRROR) SPECPLAN_REQUIRE_PROVIDER_MIRROR=1 go test ./...

.PHONY: provider-mirror
provider-mirror:
	sh images/runner/mirror.sh $(PROVIDER_MIRROR) $(MIRROR_PROVIDERS)
	PROVIDERS=$(CURDIR)/images/runner/test-providers.hcl sh images/runner/mirror.sh $(PROVIDER_MIRROR) $(TEST_MIRROR_PROVIDERS)

# Runs the tests of internal/runner that need root, in a root container (they
# skip anywhere else): the Go image from versions.env, the repository mounted
# read-only. They show that the runner, running as root as it does in its image,
# starts every tool (Terragrunt and OpenTofu, the secret scanner, conftest) as
# the tool user, never as root. It fails unless every test in ROOT_TESTS ran and
# passed. internal/runner's TestMakeTestRootRunsEveryRootOnlyTest fails when a
# root-only test of that package is missing from ROOT_TESTS.
ROOT_TESTS := TestUntrustedToolsNeverRunAsRoot TestScannerRunsAsToolUserAsRoot TestPolicyRunsAsToolUserAsRoot
.PHONY: test-root
test-root:
	@pattern="^($$(echo $(ROOT_TESTS) | tr ' ' '|'))\$$"; \
	out=$$(docker run --rm --user 0:0 -v "$(CURDIR):/src:ro" -w /src \
		-e GOCACHE=/tmp/go-build -e GOMODCACHE=/tmp/go-mod -e GOFLAGS=-mod=readonly -e SPECPLAN_REQUIRE_TOOLS=1 \
		$(RUNNER_GO_IMAGE) go test -count=1 -v -run "$$pattern" ./internal/runner/ 2>&1); \
	code=$$?; printf '%s\n' "$$out"; fail=0; \
	[ "$$code" -eq 0 ] || { echo "test-root: go test exited $$code" >&2; fail=1; }; \
	for t in $(ROOT_TESTS); do \
		printf '%s\n' "$$out" | grep -q -- "^--- PASS: $$t " || \
			{ echo "test-root: $$t did not run and pass as root" >&2; fail=1; }; \
	done; \
	exit $$fail

lint:
	go vet ./...
	go run github.com/golangci/golangci-lint/v2/cmd/golangci-lint@$(GOLANGCI_LINT_VERSION) run

vulncheck:
	go run golang.org/x/vuln/cmd/govulncheck@$(GOVULNCHECK_VERSION) ./...

# Formats what CI checks: every Go package (golangci-lint's gofmt runs on ./...,
# tests/ and examples/ included) and the HCL of deploy, modules, and examples
# (ci.yml's `tofu fmt -check -recursive deploy modules examples`).
fmt:
	gofmt -w cmd internal tests examples
	@if [ -n "$(TF_ROOTS)" ]; then tofu fmt -recursive deploy modules examples; fi

# Regenerates the API types from the frozen contract.
generate:
	go run github.com/oapi-codegen/oapi-codegen/v2/cmd/oapi-codegen@$(OAPI_CODEGEN_VERSION) \
		-config internal/api/gen/oapi-codegen.yaml $(OPENAPI)

# Infrastructure checks run on a throwaway copy of deploy/, modules/, and examples/ (one per
# tool, relative module paths preserved), so `init` never writes .terraform or a
# lock file into the repository's roots, where a real deployment may be running.
# Local state, *.tfvars, .terraform and lock files are left out of the copy, so a
# deployment's own variables never reach a test. Providers are downloaded once per
# run into the copy, or into TF_PLUGIN_CACHE_DIR when you set it.
TF_TOOLS := tofu terraform

# tf_each: run `<tool> $(1)` in each directory of $(2), with each tool.
define tf_each
	@set -e; \
	tmp=$$(mktemp -d "$${TMPDIR:-/tmp}/specplan-tf.XXXXXX"); \
	test -d "$$tmp"; \
	trap 'rm -rf -- "$$tmp"' EXIT INT TERM; \
	export TF_PLUGIN_CACHE_DIR="$${TF_PLUGIN_CACHE_DIR:-$$tmp/plugin-cache}"; \
	mkdir -p "$$TF_PLUGIN_CACHE_DIR"; \
	for tool in $(TF_TOOLS); do \
		mkdir -p "$$tmp/$$tool"; \
		COPYFILE_DISABLE=1 tar -cf - --exclude .terraform --exclude .terraform.lock.hcl \
			--exclude '*.tfstate' --exclude '*.tfstate.*' --exclude '*.tfvars' --exclude '*.tfvars.json' \
			deploy modules examples | tar -xf - -C "$$tmp/$$tool"; \
		for d in $(2); do \
			echo "== $$tool $(1) $$d"; \
			( cd "$$tmp/$$tool/$$d" && $$tool init -backend=false -input=false >/dev/null && $$tool $(1) ); \
		done; \
	done
endef

# Validates every Terraform root with both tools (Principle VI).
tf-validate:
	$(call tf_each,validate,$(TF_ROOTS))

# The runner image's build arguments, all from versions.env: tool versions and
# the SHA-256 of each tool download, which the build checks (images/runner/smoke.sh
# and the workflows pass the same list).
RUNNER_PINS := OPENTOFU_VERSION TERRAGRUNT_VERSION CONFTEST_VERSION GITLEAKS_VERSION \
	OPENTOFU_SHA256_LINUX_AMD64 TERRAGRUNT_SHA256_LINUX_AMD64 CONFTEST_SHA256_LINUX_AMD64 GITLEAKS_SHA256_LINUX_AMD64 \
	OPENTOFU_SHA256_LINUX_ARM64 TERRAGRUNT_SHA256_LINUX_ARM64 CONFTEST_SHA256_LINUX_ARM64 GITLEAKS_SHA256_LINUX_ARM64 \
	TERRAGRUNT_LICENSE_SHA256
RUNNER_BUILD_ARGS := --build-arg GO_IMAGE=$(RUNNER_GO_IMAGE) --build-arg BASE_IMAGE=$(RUNNER_BASE_IMAGE) \
	$(foreach v,$(RUNNER_PINS),--build-arg $(v)=$($(v)))

images: image-planapi
	docker build --platform linux/amd64 -f images/runner/Dockerfile -t $(REGISTRY)/runner:$(TAG) $(RUNNER_BUILD_ARGS) .

# Runs the Plan API on this machine with in-memory stores and no cloud.
dev:
	SPECPLAN_HOST=memory SPECPLAN_LISTEN=127.0.0.1:8080 go run ./cmd/planapi

# Builds the Plan API image with versions from versions.env.
.PHONY: image-planapi
image-planapi:
	docker build --platform linux/amd64 -f images/planapi/Dockerfile -t $(REGISTRY)/planapi:$(TAG) \
		--build-arg GO_IMAGE=$(RUNNER_GO_IMAGE) \
		--build-arg PLANAPI_BASE_IMAGE=$(PLANAPI_BASE_IMAGE) .

# Tests the starter plan policy.
.PHONY: policy-test
policy-test:
	conftest verify --policy policies/plan --no-color

# Builds a smoke variant of the runner image and plans a sample unit inside it
# with no network.
.PHONY: runner-smoke
runner-smoke:
	sh images/runner/smoke.sh

# Runs offline Terraform tests (tests/*.tftest.hcl, mocked providers) with both tools.
# Like tf-validate, it works on a throwaway copy and never writes into the repository.
TF_TEST_DIRS := $(shell find deploy modules -name '*.tftest.hcl' -path '*/tests/*' -not -path '*/.terraform/*' -exec dirname {} \; 2>/dev/null | xargs -n1 dirname 2>/dev/null | sort -u)

.PHONY: tf-test
tf-test:
	$(call tf_each,test,$(TF_TEST_DIRS))

# Runs the Plan API with the local sample estate: dispatched runs execute in
# process with the real runner pipeline and the tools on PATH. Sign in
# with IAC_TOKEN=entra:dev-alice; plan a copy of the estate in its own repository.
SAMPLE_LOCAL := examples/sample-estate/local
.PHONY: dev-sample
dev-sample:
	SPECPLAN_HOST=memory SPECPLAN_LISTEN=127.0.0.1:8080 \
	SPECPLAN_DEV_SEED=$(SAMPLE_LOCAL)/seed.json \
	SPECPLAN_DEV_STATE_DIR=$(SAMPLE_LOCAL)/state \
	SPECPLAN_DEV_SECRETS=$(SAMPLE_LOCAL)/secrets.json \
	go run ./cmd/planapi

# Deploys deploy/gcp into a real project with Terraform and with OpenTofu, runs a
# smoke plan, and destroys it. Needs SPECPLAN_E2E_GCP_PROJECT,
# SPECPLAN_E2E_GCP_IMAGES, GOOGLE_APPLICATION_CREDENTIALS, and CLOUDSDK_CONFIG;
# see tests/e2e/deploy_gcp_test.go.
.PHONY: e2e-gcp
e2e-gcp:
	SPECPLAN_E2E_GCP=1 SPECPLAN_REQUIRE_TOOLS=1 go test -count=1 -timeout 150m -run TestDeployGCP -v ./tests/e2e/...

# Runs the local end-to-end suite and fails if a tool it needs is missing.
.PHONY: e2e-local
e2e-local:
	SPECPLAN_REQUIRE_TOOLS=1 go test -race -count=1 ./tests/e2e/...

# MCP Inspector (docs/mcp.md). Each target needs Node.js for npx and the dev API
# with the sample estate (make dev-sample) running in another terminal. Every
# value is for the memory host: "entra:dev-alice" is a development token, and
# the Inspector keeps its own API token and binds 127.0.0.1 by default.
MCP_DEV_API := http://127.0.0.1:8080
MCP_DEV_TOKEN := entra:dev-alice
INSPECTOR := npx -y @modelcontextprotocol/inspector@$(MCP_INSPECTOR_VERSION)
NEED_NPX = @command -v npx >/dev/null 2>&1 || { echo "npx was not found: the MCP Inspector needs Node.js (^22.23.4, ^24.22.1, or >=26.12.1). Install it and run again." >&2; exit 1; }

# Opens the Inspector UI on the local MCP server (iac mcp on stdio).
.PHONY: mcp-inspect
mcp-inspect: build
	$(NEED_NPX)
	$(INSPECTOR) -e IAC_API_URL=$(MCP_DEV_API) -e IAC_TOKEN=$(MCP_DEV_TOKEN) -e IAC_CONFIG=bin/no-iac-config.toml bin/iac mcp

# Opens the Inspector UI on the dev API's remote /mcp endpoint (streamable HTTP).
.PHONY: mcp-inspect-remote
mcp-inspect-remote:
	$(NEED_NPX)
	$(INSPECTOR) --transport http --server-url $(MCP_DEV_API)/mcp --header "Authorization: Bearer $(MCP_DEV_TOKEN)"

# Checks both servers with the Inspector's CLI mode, without a browser.
.PHONY: mcp-check
mcp-check: build
	$(NEED_NPX)
	sh examples/mcp/check.sh

# Runs the conformance suite against a live Azure deployment. Needs the
# deployer's ARM_* variables and SPECPLAN_AZURE_DEPLOY_OUTPUTS and
# SPECPLAN_AZURE_ESTATE_OUTPUTS (see tests/conformance/azure.go).
.PHONY: conformance-azure
conformance-azure:
	SPECPLAN_CONFORMANCE_HOST=azure go test -count=1 -timeout 150m -v ./tests/conformance/

# Runs the conformance suite against a live GCP deployment (deploy/gcp with
# deploy_sample_estate = true). Needs GOOGLE_APPLICATION_CREDENTIALS (the
# deployer's service account key) and SPECPLAN_GCP_DEPLOY_OUTPUTS (see
# tests/conformance/gcp.go).
.PHONY: conformance-gcp
conformance-gcp:
	SPECPLAN_CONFORMANCE_HOST=gcp go test -count=1 -timeout 150m -v ./tests/conformance/

# Installs OpenTofu, Terragrunt, conftest, and gitleaks for CI (linux/amd64) at the
# versions in versions.env, each download checked against its SHA-256 there and the
# release's checksum file. Name a subset with CI_TOOLS, for example CI_TOOLS=conftest.
CI_TOOLS_DIR ?= $(if $(RUNNER_TEMP),$(RUNNER_TEMP)/specplan-tools,bin/tools)
CI_TOOLS ?=
.PHONY: ci-tools
ci-tools:
	sh .github/scripts/install-tools.sh $(CI_TOOLS_DIR) $(CI_TOOLS)

# Moves the OpenTofu and Terragrunt pins in versions.env to the newest patch
# release of the minor version each is pinned at, with the checksums published
# with the release. BUMP_FLAGS=--latest moves to the newest stable release of
# all; BUMP_FLAGS=--check only reports, and fails when a pin is behind. Run the
# tests afterwards: a tool release can change behaviour the guarantees rely on.
BUMP_FLAGS ?=
.PHONY: bump-tools
bump-tools:
	sh .github/scripts/bump-tools.sh $(BUMP_FLAGS)
