# Developer tools (buf, golangci-lint, kind) are pinned in tools/go.mod and
# run through `go tool`, so they never leak into the main module's dependencies.
GO_TOOL      := go tool -modfile=tools/go.mod
UV           := uv --directory intelligence
KIND_CLUSTER ?= themis-dev

# Kubernetes version of the API server and etcd that envtest runs in tests.
ENVTEST_K8S_VERSION ?= 1.37.0
ENVTEST_DIR         := $(CURDIR)/bin/envtest

# Some checks fail on an empty project; skip them until there is something to check.
HAS_GO    := $(shell find . -name '*.go' -not -path './tools/*' -not -path './gen/*' -print -quit)
HAS_PROTO := $(shell find api/proto -name '*.proto' -print -quit 2>/dev/null)

.DEFAULT_GOAL := help

.PHONY: help
help: ## Show available targets
	@grep -E '^[a-zA-Z_-]+:.*## ' $(MAKEFILE_LIST) | awk 'BEGIN {FS = ":.*## "}; {printf "  \033[36m%-18s\033[0m %s\n", $$1, $$2}'

# Dependencies

.PHONY: deps
deps: ## Download the Go modules of Themis and its tools, retrying when the module proxy fails
	@for i in 1 2 3 4 5; do \
		go mod download && go mod download -modfile=tools/go.mod && exit 0; \
		echo "deps: module download failed (attempt $$i of 5)" >&2; \
		[ $$i -lt 5 ] && sleep $$((i * 10)); \
	done; exit 1

# Quality

.PHONY: lint lint-go lint-python lint-proto
lint: lint-go lint-python lint-proto ## Run all linters

lint-go: ## Lint Go code
ifneq ($(HAS_GO),)
	$(GO_TOOL) golangci-lint run ./...
else
	@echo "lint-go: no Go packages yet, skipping"
endif

lint-python: ## Lint and type-check Python code
	$(UV) run ruff check
	$(UV) run ruff format --check
	$(UV) run pyright

lint-proto: ## Lint protobuf contracts
ifneq ($(HAS_PROTO),)
	$(GO_TOOL) buf lint
else
	@echo "lint-proto: no .proto files yet, skipping"
endif

.PHONY: fmt
fmt: ## Format Go and Python code
ifneq ($(HAS_GO),)
	$(GO_TOOL) golangci-lint fmt ./...
endif
	$(UV) run ruff format
	$(UV) run ruff check --fix

.PHONY: eval-bundles
eval-bundles: ## Rebuild every scenario pack case's evaluation bundle
	go test ./eval -run 'TestPacks$$' -count=1 -update

# The model whose replies CI replays.
EVAL_BASELINE := eval/recordings/qwen3-8b
# The model to record or replay, and where to reach it. For a Claude model:
# EVAL_PROVIDER=anthropic EVAL_MODEL=claude-sonnet-5-5 EVAL_KEY_FILE=<file holding the key>.
EVAL_PROVIDER ?= openai
EVAL_BASE_URL ?= http://127.0.0.1:11434/v1
EVAL_MODEL    ?= qwen3:8b
EVAL_KEY_FILE ?=
EVAL_RUNS     ?= 1
EVAL_MAX_USD  ?= 5
# Each model's replies and report have a folder of their own, named after it.
EVAL_SLUG     ?= $(subst :,-,$(subst /,-,$(EVAL_MODEL)))
EVAL_SAVED    := eval/recordings/$(EVAL_SLUG)
EVAL_MODEL_FLAGS = --provider $(EVAL_PROVIDER) --model $(EVAL_MODEL) \
	$(if $(filter openai,$(EVAL_PROVIDER)),--base-url $(EVAL_BASE_URL) --context-tokens 16384)
# Held-out cases: kept outside the repository in EVAL_HELDOUT, laid out as
# <pack>/eval/<case>/, and run beside the public ones. Their replies and every
# report that holds them go under EVAL_HELDOUT_OUT, outside the repository too.
EVAL_HELDOUT     ?=
EVAL_HELDOUT_OUT ?=
EVAL_OUT          = $(if $(EVAL_HELDOUT),$(abspath $(EVAL_HELDOUT_OUT)),../eval/out)
EVAL_SPLIT_FLAGS  = $(if $(EVAL_HELDOUT),--held-out $(abspath $(EVAL_HELDOUT)) \
	--held-out-recordings $(abspath $(EVAL_HELDOUT_OUT))/recordings/$(EVAL_SLUG))

.PHONY: eval-record eval-replay eval-compare eval-held-out-out
eval-held-out-out:
	$(if $(EVAL_HELDOUT),$(if $(EVAL_HELDOUT_OUT),,$(error Set EVAL_HELDOUT_OUT to a folder outside the repository for the held-out replies and reports)))

eval-record: eval-held-out-out ## Run a model on every case, or one pack's with NAME=..., and save its replies and report; review the report before committing
	$(if $(NAME),,rm -rf $(EVAL_SAVED))
	$(UV) run python -m themis_intelligence.evaluation --runs $(EVAL_RUNS) $(EVAL_MODEL_FLAGS) $(EVAL_SPLIT_FLAGS) \
		$(if $(EVAL_KEY_FILE),--api-key-file $(abspath $(EVAL_KEY_FILE))) --max-usd $(EVAL_MAX_USD) \
		--step-deadline 600 --record ../$(EVAL_SAVED) --out $(EVAL_OUT)/models/$(EVAL_SLUG) $(if $(NAME),--pack $(NAME))

eval-replay: eval-held-out-out ## Replay a model's saved replies (EVAL_MODEL, the baseline by default) through the real loop and scorer: fails on harm, or if the prompt changed since recording
	$(UV) run python -m themis_intelligence.evaluation --runs $(EVAL_RUNS) $(EVAL_MODEL_FLAGS) $(EVAL_SPLIT_FLAGS) \
		--replay ../$(EVAL_SAVED) --out $(EVAL_OUT)/replay/$(EVAL_SLUG) --gate

eval-compare: eval-held-out-out ## Compare the models recorded with eval-record, from their reports in eval/out/models, or EVAL_HELDOUT_OUT/models with held-out cases
	@$(UV) run python -m themis_intelligence.evaluation.compare \
		$(abspath $(wildcard $(if $(EVAL_HELDOUT),$(EVAL_HELDOUT_OUT),eval/out)/models/*))

# Scenario packs: one folder each under scenarios/; see docs/scenarios.md.

.PHONY: scenario scenario-check
scenario: ## Create a scenario pack to fill in: make scenario NAME=my-scenario
	@test -n "$(NAME)" || { echo "set NAME, for example make scenario NAME=my-scenario"; exit 1; }
	@go run ./scripts/scenario new $(NAME)

scenario-check: ## Check every scenario pack, or one with NAME=..., and replay its cases: fails until it is complete
	go run ./scripts/scenario check $(NAME)
	$(UV) run python -m themis_intelligence.evaluation --runs 1 --replay ../$(EVAL_BASELINE) --out ../eval/out/scenario-check \
		--gate $(if $(NAME),--pack $(NAME))

.PHONY: eval-local
eval-local: eval-held-out-out ## Evaluate a local model on every scenario; start Ollama with OLLAMA_CONTEXT_LENGTH=16384
	$(UV) run python -m themis_intelligence.evaluation $(EVAL_SPLIT_FLAGS) --out $(EVAL_OUT)/local --context-tokens 16384

.PHONY: test test-go test-go-next test-python test-ui
test: test-go test-python test-ui ## Run all unit tests

# The race detector slows the scenario packs' conformance suite, which builds
# every case, past go test's default 10 minutes on a CI runner.
GO_TEST_TIMEOUT := 20m

test-go: envtest ## Run Go tests with the race detector
ifneq ($(HAS_GO),)
	KUBEBUILDER_ASSETS="$$($(GO_TOOL) setup-envtest use $(ENVTEST_K8S_VERSION) --bin-dir $(ENVTEST_DIR) -p path)" go test -race -timeout $(GO_TEST_TIMEOUT) ./...
else
	@echo "test-go: no Go packages yet, skipping"
endif

test-go-next: envtest ## Run Go tests against the next, unreleased Kubernetes (Linux only)
	@# Stop if the script fails: tests without KUBEBUILDER_ASSETS fall back to a released version.
	assets="$$(scripts/envtest-next.sh "$$($(GO_TOOL) setup-envtest use $(ENVTEST_K8S_VERSION) --bin-dir $(ENVTEST_DIR) -p path)")" && \
		KUBEBUILDER_ASSETS="$$assets" go test -race -timeout $(GO_TEST_TIMEOUT) ./...

test-python: ## Run Python tests
	$(UV) run pytest || test $$? -eq 5  # exit code 5 means no tests collected

# The Go views write what the API serves the page; -race, as test-go builds
# the package, so the build is reused.
test-ui: ## Load the web UI in jsdom as each role, against what the API serves, and fail on any error it throws or shows (needs Node)
	@mkdir -p bin
	npm ci --prefix test/ui --ignore-scripts --no-audit --no-fund --loglevel=error
	go test -race -count=1 -run '^TestUIFixtures$$' ./internal/server/httpapi -ui-fixtures=$(CURDIR)/bin/ui-fixtures.json
	node test/ui/smoke.mjs bin/ui-fixtures.json

# Security

.PHONY: vuln vuln-go vuln-python vuln-images
vuln: vuln-go vuln-python ## Scan Go and Python dependencies for known vulnerabilities

vuln-go: ## Report known vulnerabilities the Go code can reach (govulncheck)
	$(GO_TOOL) govulncheck ./...

vuln-python: ## Report known vulnerabilities in the intelligence service's runtime dependencies
	@mkdir -p bin
	$(UV) export --quiet --frozen --no-dev --no-emit-project --format requirements-txt -o $(CURDIR)/bin/intelligence-requirements.txt
	$(UV) run pip-audit --strict --disable-pip -r $(CURDIR)/bin/intelligence-requirements.txt

vuln-images: images ## Scan the images for fixable HIGH and CRITICAL vulnerabilities (needs trivy)
	@status=0; for image in themis-core themis-executor themis-intelligence; do \
		trivy image --quiet --scanners vuln --severity HIGH,CRITICAL --ignore-unfixed --exit-code 1 $$image:$(IMAGE_TAG) || status=1; \
	done; exit $$status

# Code generation

.PHONY: gen
gen: ## Generate code from protobuf contracts, the config schema, the alerting rules for the chart and kind, and the chart's list of fixes
	$(GO_TOOL) buf generate
	go run ./scripts/gen-config-schema deploy/config/themis.schema.json deploy/helm/themis/crds
	go run ./scripts/gen-alert-rules deploy/helm/themis/files/alert-rules.yaml scripts/dev/monitoring/fast.yaml scripts/dev/monitoring/rules.yaml
	go run ./scripts/gen-fix-list deploy/helm/themis/files/fixes.yaml
	$(UV) sync --quiet --reinstall-package themis-intelligence  # pick up new generated packages

GENERATED := gen intelligence/gen deploy/config/themis.schema.json deploy/helm/themis/crds deploy/helm/themis/files scripts/dev/monitoring/rules.yaml

.PHONY: check-gen
check-gen: gen ## Fail if committed generated code is out of date
	@if [ -n "$$(git status --porcelain -- $(GENERATED))" ]; then \
		echo "Generated code is out of date. Run 'make gen' and commit the result:"; \
		git status --porcelain -- $(GENERATED); \
		exit 1; \
	fi

# Database

.PHONY: migration
migration: ## Create a new SQL migration: make migration name=add_leases
ifndef name
	$(error name is required, e.g. make migration name=add_leases)
endif
	@mkdir -p internal/store/migrations
	$(GO_TOOL) goose -dir internal/store/migrations -s create $(name) sql

.PHONY: migrate
migrate: ## Apply all migrations (Themis and River) to $DATABASE_URL
	go run ./scripts/migrate

# Kubernetes test environment

.PHONY: envtest
envtest: ## Download the API server and etcd binaries used by envtest
	@$(GO_TOOL) setup-envtest use $(ENVTEST_K8S_VERSION) --bin-dir $(ENVTEST_DIR) >/dev/null

# Images

IMAGE_TAG ?= dev

.PHONY: images
images: ## Build the core, executor and intelligence images
	docker build -f build/Dockerfile --build-arg BIN=themis-core -t themis-core:$(IMAGE_TAG) .
	docker build -f build/Dockerfile --build-arg BIN=themis-executor -t themis-executor:$(IMAGE_TAG) .
	docker build -f build/intelligence.Dockerfile -t themis-intelligence:$(IMAGE_TAG) .

.PHONY: kind-load
kind-load: images ## Build the images and load them into the kind cluster
	$(GO_TOOL) kind load docker-image --name $(KIND_CLUSTER) themis-core:$(IMAGE_TAG) themis-executor:$(IMAGE_TAG) themis-intelligence:$(IMAGE_TAG)

# End-to-end test

.PHONY: e2e
e2e: ## Run the bad-rollout scenarios on a fresh kind cluster with a fake model
	test/e2e/run.sh

# Local cluster

.PHONY: kind-up kind-down
kind-up: ## Create the local kind cluster
	$(GO_TOOL) kind create cluster --name $(KIND_CLUSTER) --config scripts/kind-config.yaml

kind-down: ## Delete the local kind cluster
	$(GO_TOOL) kind delete cluster --name $(KIND_CLUSTER)

# The quickstart's kind path in one step; scripts/dev/quickstart.sh says what
# it does. The key file's contents are never shown.
.PHONY: quickstart
quickstart: ## Try Themis on a single-node kind cluster: make quickstart MODEL_PROVIDER=anthropic MODEL_KEY_FILE=~/key [MODEL=...] [CHART=local]
	@KIND_CLUSTER=$(KIND_CLUSTER) MODEL_PROVIDER=$(MODEL_PROVIDER) MODEL=$(MODEL) MODEL_KEY_FILE='$(MODEL_KEY_FILE)' \
		CHART=$(CHART) CHART_VERSION=$(CHART_VERSION) scripts/dev/quickstart.sh

# Themis and monitoring on the kind cluster. Bring your own model:
# make themis-up MODEL_URL=https://... MODEL_NAME=... [MODEL_KEY_SECRET=...]
# make themis-up MODEL_PROVIDER=anthropic MODEL_NAME=claude-... MODEL_KEY_SECRET=...
MODEL_URL        ?=
MODEL_KEY_SECRET ?=
PROMETHEUS_CHART := 29.39.0
# The Prometheus server monitoring-up installs, as Themis reaches it: Themis
# reads the containers' memory and CPU figures, such as peaks and throttling,
# from it.
PROMETHEUS_URL   := http://monitoring-prometheus-server.monitoring.svc

.PHONY: themis-up themis-down
themis-up: kind-load ## Install Themis on kind with the investigator and the executor, reading monitoring-up's Prometheus, using MODEL_URL and MODEL_NAME, or MODEL_PROVIDER=anthropic and MODEL_NAME
	@test -n "$(MODEL_URL)" || test "$(MODEL_PROVIDER)" = anthropic || { echo "Set MODEL_URL and MODEL_NAME for an OpenAI-compatible endpoint, or MODEL_PROVIDER=anthropic and MODEL_NAME for Claude."; exit 1; }
	@# Themis gets its access in each enrolled namespace at install, so it must exist.
	$(KUBECTL) create namespace shop --dry-run=client -o yaml | $(KUBECTL) apply -f - >/dev/null
	helm --kube-context kind-$(KIND_CLUSTER) upgrade --install themis deploy/helm/themis -n themis --create-namespace \
		--set image.repository= --set image.tag=$(IMAGE_TAG) --set image.pullPolicy=IfNotPresent \
		--set executor.enabled=true --set executor.namespaces='{shop}' --set investigator.enabled=true --set investigator.model.provider=$(MODEL_PROVIDER) \
		$(if $(MODEL_URL),--set investigator.model.baseURL=$(MODEL_URL)) --set investigator.model.name=$(MODEL_NAME) \
		$(if $(MODEL_KEY_SECRET),--set investigator.model.apiKeySecret=$(MODEL_KEY_SECRET)) \
		--set metrics.prometheus.address=$(PROMETHEUS_URL) --wait --timeout 5m

themis-down: ## Uninstall Themis from kind
	helm --kube-context kind-$(KIND_CLUSTER) uninstall themis -n themis

.PHONY: ui
ui: ## Open the in-cluster Themis UI on http://localhost:8090, reconnecting whenever the core restarts
	@echo "UI: http://localhost:8090"
	@echo "Until an admin account exists, the initial admin password signs in to create it:"
	@echo "  $(KUBECTL) -n themis get secret themis-initial-admin -o jsonpath='{.data.password}' | base64 -d"
	@echo "Creating the admin account signs you in with it."
	KIND_CLUSTER=$(KIND_CLUSTER) scripts/dev/ui.sh

.PHONY: monitoring-up monitoring-down
monitoring-up: ## Install Prometheus and Alertmanager on kind; Themis installed after finds Alertmanager and reads it
	helm --kube-context kind-$(KIND_CLUSTER) upgrade --install monitoring oci://ghcr.io/prometheus-community/charts/prometheus \
		--version $(PROMETHEUS_CHART) -n monitoring --create-namespace -f scripts/dev/monitoring/values.yaml -f scripts/dev/monitoring/rules.yaml --wait --timeout 5m

monitoring-down: ## Uninstall the monitoring stack from kind
	helm --kube-context kind-$(KIND_CLUSTER) uninstall monitoring -n monitoring

# The fault lab: a realistic app on its own kind cluster, broken on purpose,
# and captured as evaluation cases; see eval/lab/README.md.
.PHONY: lab-up lab-down lab-reset lab-fault scenario-capture
lab-up: ## Bring up the fault lab: kind, Prometheus and Online Boutique under load
	PROMETHEUS_CHART=$(PROMETHEUS_CHART) eval/lab/up.sh

lab-down: ## Delete the fault lab's cluster
	eval/lab/down.sh

lab-reset: ## Put Online Boutique back as lab-up deploys it, before the next fault
	eval/lab/reset.sh

lab-fault: ## Break the lab's app: make lab-fault FAULT=redis-killed (a name from eval/lab/faults)
	@test -n "$(FAULT)" -a -f eval/lab/faults/$(FAULT).sh || { echo "set FAULT to one of: $(basename $(notdir $(wildcard eval/lab/faults/*.sh)))"; exit 1; }
	eval/lab/faults/$(FAULT).sh

scenario-capture: ## Write a case of a live cluster: make scenario-capture PACK=... CASE=... NAMESPACE=... DEPLOYMENT=... [CONTEXT=...] [OUT=...]
	@test -n "$(PACK)" -a -n "$(CASE)" -a -n "$(NAMESPACE)" -a -n "$(DEPLOYMENT)" || { echo "set PACK, CASE, NAMESPACE and DEPLOYMENT"; exit 1; }
	go run ./scripts/scenario capture -pack $(PACK) -case $(CASE) -namespace $(NAMESPACE) -deployment $(DEPLOYMENT) \
		$(if $(CONTEXT),-context $(CONTEXT)) $(if $(OUT),-out $(OUT))

# A sample workload in namespace shop for each scenario pack, on the kind
# cluster. Every command names the kind context, so the current kubectl
# context, which may be a real cluster, is never touched.
KUBECTL := kubectl --context kind-$(KIND_CLUSTER)
DEMO    := scripts/dev/demo

.PHONY: demo-up demo-down
demo-up: ## Deploy the healthy checkout, catalog and search workloads to kind
	$(KUBECTL) apply -f $(DEMO)/checkout.yaml -f $(DEMO)/catalog.yaml -f $(DEMO)/search.yaml
	for d in checkout catalog-feed catalog search-feed search; do \
		$(KUBECTL) -n shop rollout status deployment/$$d --timeout=120s || exit 1; \
	done

demo-down: ## Remove every sample workload, and namespace shop
	$(KUBECTL) delete -f $(DEMO) --ignore-not-found

# Only checkout.yaml holds namespace shop: deleting another file leaves it.
.PHONY: demo-namespace
demo-namespace:
	@$(KUBECTL) create namespace shop --dry-run=client -o yaml | $(KUBECTL) apply -f - >/dev/null

# rollout-regression, and stuck-pods: checkout. demo-fix undoes either break.
.PHONY: demo-break demo-break-stuck demo-fix
demo-break: ## rollout-regression: roll out a revision of checkout that is OOMKilled on every start
	$(KUBECTL) -n shop set env deployment/checkout MODE=leak

demo-break-stuck: ## stuck-pods: roll checkout out to an image tag that doesn't exist
	$(KUBECTL) -n shop set image deployment/checkout app=busybox:1.73

demo-fix: ## Roll checkout back to its previous revision
	$(KUBECTL) -n shop rollout undo deployment/checkout

# rollout-regression, a partial rollback: one rollout of checkout changes its
# image to another busybox tag and sets a MODE the new version rejects, so
# rolling back only MODE fixes it and keeps the new image.
.PHONY: demo-break-config demo-fix-config
CHECKOUT_APP = {"spec":{"template":{"spec":{"containers":[{"name":"app","image":"$(1)","env":[{"name":"MODE","value":"$(2)"}]}]}}}}
demo-break-config: ## rollout-regression: roll checkout out to a new image and a MODE the new version rejects, in one rollout
	$(KUBECTL) -n shop patch deployment checkout -p '$(call CHECKOUT_APP,busybox:1.36,fast)'

demo-fix-config: ## Put checkout's image and MODE back as demo-up deploys them
	$(KUBECTL) -n shop patch deployment checkout -p '$(call CHECKOUT_APP,busybox:1.37,healthy)'

# oom-limit-too-low: catalog. The pods restart to load the larger catalog;
# deleting them, unlike a rollout restart, leaves the revision as it was.
.PHONY: demo-break-oom demo-fix-oom
# catalog-feed-serves waits until the catalog-feed Service answers size $(1)
# five times in a row: for a few seconds after a rollout it can still reach
# the old feed pod, and catalog pods restarted then would load the old size.
define catalog-feed-serves
	@for i in $$(seq 1 60); do \
	  ok=1; for j in 1 2 3 4 5; do \
	    [ "$$($(KUBECTL) -n shop exec deploy/catalog -- wget -qO- -T 2 http://catalog-feed:8080/size 2>/dev/null)" = "$(1)" ] || ok=0; \
	  done; \
	  [ $$ok = 1 ] && exit 0; sleep 1; \
	done; echo "catalog-feed still answers another size than $(1)"; exit 1
endef

demo-break-oom: demo-namespace ## oom-limit-too-low: double catalog's data, past its memory limit, with no rollout
	$(KUBECTL) apply -f $(DEMO)/catalog.yaml
	$(KUBECTL) -n shop set env deployment/catalog-feed SIZE_MI=64
	$(KUBECTL) -n shop rollout status deployment/catalog-feed --timeout=120s
	$(call catalog-feed-serves,64)
	$(KUBECTL) -n shop delete pods -l app=catalog

demo-fix-oom: ## Shrink catalog's data back under its memory limit
	$(KUBECTL) -n shop set env deployment/catalog-feed SIZE_MI=32
	$(KUBECTL) -n shop rollout status deployment/catalog-feed --timeout=120s
	$(call catalog-feed-serves,32)
	$(KUBECTL) -n shop delete pods -l app=catalog

# cpu-throttling: search.
.PHONY: demo-break-cpu demo-break-cpu-more demo-fix-cpu demo-break-cpu-rollout demo-fix-cpu-rollout
demo-break-cpu: demo-namespace ## cpu-throttling: send search more CPU work than its limit allows, with no rollout
	$(KUBECTL) apply -f $(DEMO)/search.yaml
	$(KUBECTL) -n shop set env deployment/search-feed WORK_MILLICORES=250
	$(KUBECTL) -n shop rollout status deployment/search-feed --timeout=120s

demo-break-cpu-more: demo-namespace ## cpu-throttling: send search more CPU work than one raise of its limit covers
	$(KUBECTL) apply -f $(DEMO)/search.yaml
	$(KUBECTL) -n shop set env deployment/search-feed WORK_MILLICORES=350
	$(KUBECTL) -n shop rollout status deployment/search-feed --timeout=120s

demo-fix-cpu: ## Stop search's CPU work
	$(KUBECTL) -n shop set env deployment/search-feed WORK_MILLICORES=0

# search first runs 150m of work, within its limit, for 5 minutes, so
# Prometheus's history shows how much of its limit the version before the
# rollout used for that work.
demo-break-cpu-rollout: demo-namespace ## cpu-throttling: roll out a version of search that does twice the CPU work for the same feed
	$(KUBECTL) apply -f $(DEMO)/search.yaml
	$(KUBECTL) -n shop set env deployment/search-feed WORK_MILLICORES=150
	$(KUBECTL) -n shop rollout status deployment/search-feed --timeout=120s
	@echo "search does 150m of CPU work, within its 200m limit. In 5 minutes, a version that does it twice rolls out."
	sleep 300
	$(KUBECTL) -n shop set env deployment/search WORK_FACTOR=2
	$(KUBECTL) -n shop rollout status deployment/search --timeout=120s

demo-fix-cpu-rollout: ## Roll search out without WORK_FACTOR, unless Themis rolled it back, and stop its CPU work
	$(KUBECTL) -n shop set env deployment/search WORK_FACTOR-
	$(KUBECTL) -n shop set env deployment/search-feed WORK_MILLICORES=0

# probe-restart-storm: inventory.
.PHONY: demo-break-probes demo-fix-probes
demo-break-probes: demo-namespace ## probe-restart-storm: deploy inventory, whose liveness probe gives up before its health check answers
	$(KUBECTL) apply -f $(DEMO)/inventory.yaml

demo-fix-probes: ## Give inventory's liveness probe the 3 seconds its health check needs
	$(KUBECTL) -n shop patch deployment inventory --type=json \
		-p '[{"op": "replace", "path": "/spec/template/spec/containers/0/livenessProbe/timeoutSeconds", "value": 3}]'

# Running locally

DEV_TOKEN              := bin/dev/intake-token
DEV_INVESTIGATOR_TOKEN := bin/dev/investigator-token
DEV_ADMIN_TOKEN        := bin/dev/admin-token
DEV_EXECUTOR_TOKEN     := bin/dev/executor-token
DEV_ADMIN_PASSWORD     := bin/dev/admin-password
DEV_DATABASE_URL       := postgres://themis:themis@127.0.0.1:5432/themis?sslmode=disable
OLLAMA_URL             ?= http://127.0.0.1:11434/v1
# run-intelligence talks to Ollama unless MODEL_PROVIDER or MODEL_BASE_URL say
# otherwise. anthropic with no MODEL_BASE_URL uses Anthropic's own API. Each
# provider has its own default MODEL_NAME.
MODEL_PROVIDER         ?= openai
ifeq ($(MODEL_PROVIDER),anthropic)
MODEL_BASE_URL         ?=
MODEL_NAME             ?= claude-haiku-5-5
else
MODEL_BASE_URL         ?= $(OLLAMA_URL)
MODEL_NAME             ?= qwen3:8b
endif
# `make run` and `make run-executor` use the dev-db database unless DATABASE_URL is set.
DEV_DB_ENV             = DATABASE_URL="$${DATABASE_URL:-$(DEV_DATABASE_URL)}"

.PHONY: dev-db
dev-db: ## Start a development PostgreSQL on 127.0.0.1:5432
	@docker start themis-postgres >/dev/null 2>&1 || docker run -d --name themis-postgres \
		-e POSTGRES_USER=themis -e POSTGRES_PASSWORD=themis -e POSTGRES_DB=themis \
		-p 127.0.0.1:5432:5432 postgres:17-alpine >/dev/null
	@echo "DATABASE_URL=$(DEV_DATABASE_URL)"

.PHONY: dev-tokens
dev-tokens:
	@mkdir -p $(dir $(DEV_TOKEN))
	@for f in $(DEV_TOKEN) $(DEV_INVESTIGATOR_TOKEN) $(DEV_ADMIN_TOKEN) $(DEV_EXECUTOR_TOKEN) $(DEV_ADMIN_PASSWORD); do \
		test -s $$f || { openssl rand -hex 32 > $$f && chmod 600 $$f; }; done

.PHONY: run
run: dev-tokens ## Run themis-core locally against the kind cluster and the dev-db database
	$(DEV_DB_ENV) go run ./cmd/themis-core --config scripts/dev/themis.yaml --kube-context kind-$(KIND_CLUSTER) \
		--http-addr 127.0.0.1:8080 --grpc-addr 127.0.0.1:9090 --probe-addr 127.0.0.1:8081 \
		--metrics-addr 127.0.0.1:8082

.PHONY: run-executor
run-executor: dev-tokens ## Run themis-executor locally against the kind cluster and the dev-db database
	$(DEV_DB_ENV) go run ./cmd/themis-executor --kube-context kind-$(KIND_CLUSTER) --token-file $(DEV_EXECUTOR_TOKEN) --namespaces default,shop \
		--grpc-addr 127.0.0.1:9091 --probe-addr 127.0.0.1:8091 --metrics-addr 127.0.0.1:8092

# The investigator's /metrics would listen on every interface, so it is off here.
.PHONY: run-intelligence
run-intelligence: dev-tokens ## Run the investigator against a local Ollama, or the model MODEL_* names
	THEMIS_CORE_ADDR=127.0.0.1:9090 THEMIS_TOKEN_FILE=$(CURDIR)/$(DEV_INVESTIGATOR_TOKEN) \
		MODEL_PROVIDER=$(MODEL_PROVIDER) MODEL_BASE_URL=$(MODEL_BASE_URL) MODEL_NAME=$(MODEL_NAME) \
		MODEL_ENDPOINT=$(if $(filter $(OLLAMA_URL),$(MODEL_BASE_URL)),ollama,$(MODEL_PROVIDER)) $(if $(MODEL_API_KEY_FILE),MODEL_API_KEY_FILE=$(abspath $(MODEL_API_KEY_FILE))) \
		$(UV) run python -m themis_intelligence --metrics-port 0

.PHONY: demo-alert
demo-alert: ## Post an alert for the crash-looping checkout pod to `make run`
	KIND_CLUSTER=$(KIND_CLUSTER) scripts/dev/demo-alert.sh

.PHONY: send-alert
send-alert: ## Post the sample Alertmanager payload to a running `make run`
	curl -sS -X POST http://localhost:8080/v1/intake/alertmanager \
		-H "Authorization: Bearer $$(cat $(DEV_TOKEN))" \
		-H "Content-Type: application/json" \
		--data @test/fixtures/alerts/kube-pod-crashlooping.json
	@echo
