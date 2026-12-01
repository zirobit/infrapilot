# InfraPilot — developer and CI entry points.
# Every target is reproducible on a clean machine after `make bootstrap`.
SHELL := /usr/bin/env bash
.SHELLFLAGS := -eu -o pipefail -c
.DEFAULT_GOAL := help
MAKEFLAGS += --no-builtin-rules --no-print-directory

ROOT := $(abspath $(dir $(lastword $(MAKEFILE_LIST))))
GO ?= go
# Go-based tools are pinned as `tool` directives in tools/go.mod and run through `go tool`.
GOTOOL := $(GO) tool
GO_TOOLS := golangci-lint buf protoc-gen-go protoc-gen-go-grpc sqlc goose oapi-codegen kubeconform govulncheck gitleaks kind yq
# Go modules that contain code we lint and test (tools/ holds only tool directives): top-level modules
# (pkg, gen, tests) and one module per service under services/ (ADR-0001).
GO_MODULES := $(filter-out tools,$(patsubst %/go.mod,%,$(wildcard */go.mod services/*/go.mod)))

PROFILE ?= core
comma := ,
COMPOSE_PROFILES := $(subst $(comma), ,$(PROFILE))
# "all" selects every profile; otherwise one --profile flag per requested profile.
PROFILE_FLAGS := $(if $(filter all,$(COMPOSE_PROFILES)),--profile '*',$(foreach p,$(COMPOSE_PROFILES),--profile $(p)))
COMPOSE := docker compose --project-name infrapilot --env-file $(ROOT)/.env -f $(ROOT)/deploy/compose/docker-compose.yml
KIND_CLUSTER ?= infrapilot
KUBE_CONTEXT := kind-$(KIND_CLUSTER)
# Unique tag per revision so `make deploy` always rolls the pods (a fixed tag + IfNotPresent would not).
# Dirty trees get a hash of the diff so two different uncommitted builds never share a tag.
GIT_REV := $(shell git rev-parse --short HEAD 2>/dev/null || echo dev)$(shell git diff --quiet HEAD 2>/dev/null || echo -dirty-$$(git diff HEAD | shasum | cut -c1-8))
CONFORMANCE_IMAGE ?= infrapilot/conformance:$(GIT_REV)
# OTLP endpoint the conformance pods push to (host compose stack). Linux CI uses the docker bridge gateway.
OTLP_ENDPOINT ?= host.docker.internal:4317
# NetworkPolicy egress for OTLP: the collector host's exact address as seen from the kind node.
OTLP_EGRESS_CIDR ?= $(shell docker exec $(KIND_CLUSTER)-control-plane getent ahostsv4 $(firstword $(subst :, ,$(OTLP_ENDPOINT))) 2>/dev/null | awk 'NR==1{print $$1"/32"}')
HELM_RELEASE ?= conformance
HELM_NAMESPACE ?= infrapilot-test

.PHONY: kind-platform kind-deps images deploy-services deploy-services-only undeploy-services e2e-services e2e-m03 load-m03 chaos-m03 load-smoke
.PHONY: help bootstrap gen fmt fmt-check lint lint-go lint-proto lint-helm lint-obs lint-docker vuln db-provision deploy-only undeploy \
        test test-integration verify secrets up down ps logs cluster cluster-down image deploy e2e clean

help: ## List targets
	@grep -E '^[a-zA-Z_-]+:.*?## ' $(MAKEFILE_LIST) | awk 'BEGIN {FS = ":.*?## "}; {printf "  \033[36m%-18s\033[0m %s\n", $$1, $$2}'

bootstrap: ## Install pinned toolchain (brew packages + Go tools) and git hooks
	@command -v docker >/dev/null || { echo "docker is required (Docker Desktop with >= 8 GB RAM)"; exit 1; }
	@command -v kubectl >/dev/null || { echo "kubectl is required"; exit 1; }
	@if command -v brew >/dev/null; then brew bundle --file=$(ROOT)/Brewfile --no-upgrade; \
	 else echo "homebrew not found: install the packages listed in Brewfile manually"; fi
	@for t in $(GO_TOOLS); do printf '%-20s' "$$t"; case $$t in kubeconform) flag=-v;; sqlc|gitleaks|kind) flag=version;; *) flag=--version;; esac; \
	  v="$$($(GOTOOL) $$t $$flag 2>/dev/null | head -1)"; echo "$${v:-built}"; done
	@if [[ -d .git ]]; then pre-commit install --install-hooks >/dev/null && echo "pre-commit hooks installed"; fi

gen: ## Generate code from contracts (protobuf via buf, OpenAPI via oapi-codegen) and SQL (sqlc)
	@cd $(ROOT)/contracts && $(GOTOOL) buf generate
	@cd $(ROOT)/contracts/openapi && $(GOTOOL) oapi-codegen -config oapi-codegen.yaml public.yaml
	@gofmt -w $(ROOT)/gen/go
	@cd $(ROOT)/gen && $(GO) mod tidy
	@for c in $(wildcard $(ROOT)/services/*/sqlc.yaml); do (cd $$(dirname $$c) && $(GOTOOL) sqlc generate) || exit 1; done
	@for c in $(wildcard $(ROOT)/services/*/oapi-codegen.yaml); do (cd $$(dirname $$c) && $(GOTOOL) oapi-codegen -config oapi-codegen.yaml $(ROOT)/contracts/openapi/public.yaml) || exit 1; done

fmt: ## Format Go and protobuf sources
	@gofmt -l -w $(addprefix $(ROOT)/,$(GO_MODULES))
	@cd $(ROOT)/contracts && $(GOTOOL) buf format -w

fmt-check:
	@out="$$(gofmt -l $(addprefix $(ROOT)/,$(GO_MODULES)))"; if [[ -n "$$out" ]]; then echo "gofmt needed:"; echo "$$out"; exit 1; fi
	@cd $(ROOT)/contracts && $(GOTOOL) buf format --diff --exit-code

lint: fmt-check lint-go lint-proto lint-helm lint-obs lint-docker ## All linters

lint-go:
	@for m in $(GO_MODULES); do echo "golangci-lint: $$m"; (cd $(ROOT)/$$m && $(GOTOOL) golangci-lint run ./...) || exit 1; done

lint-proto:
	@cd $(ROOT)/contracts && $(GOTOOL) buf lint
	@$(ROOT)/scripts/buf-breaking.sh

lint-helm:
	@$(ROOT)/scripts/helm-check.sh

lint-obs:
	@$(ROOT)/scripts/obs-check.sh

lint-docker:
	@if command -v hadolint >/dev/null; then find $(ROOT)/deploy $(ROOT)/services $(ROOT)/tests -name Dockerfile -print0 | xargs -0 -r hadolint; else echo "hadolint not installed, skipping"; fi

vuln: ## govulncheck over all Go modules and the pinned tools (`tool` pattern)
	@for m in $(GO_MODULES); do echo "govulncheck: $$m"; (cd $(ROOT)/$$m && $(GOTOOL) govulncheck ./...) || exit 1; done
	@# One tool at a time: a single scan of every tool peaks near 6 GB and is OOM-killed on CI runners
	@# (measured: largest single tool, sqlc, peaks at 3.6 GB).
	@cd $(ROOT)/tools && for p in $$($(GO) list tool); do echo "govulncheck: $$p"; $(GOTOOL) govulncheck "$$p" || exit 1; done

test: ## Unit tests with the race detector
	@python3 tests/security/test_dependency_scan.py
	@for m in $(GO_MODULES); do echo "go test: $$m"; (cd $(ROOT)/$$m && $(GO) test -race -count=1 -timeout 10m ./...) || exit 1; done

.PHONY: audit-dependencies dependency-images test-dependency-images
audit-dependencies: ## Scan all dependency images on amd64 and arm64 for release
	@scripts/audit-dependency-images.sh

dependency-images: ## Build the maintained runtime dependency images for local use
	@scripts/build-dependency-images.sh postgres timescaledb redis kafka keycloak grafana tempo

test-dependency-images: ## Build the dependencies used by testcontainers
	@scripts/build-dependency-images.sh postgres timescaledb redis kafka keycloak

test-integration: test-dependency-images ## Integration tests against real dependencies (testcontainers; needs Docker)
	@for m in $(GO_MODULES); do echo "go test (integration): $$m"; (cd $(ROOT)/$$m && $(GO) test -race -count=1 -p 1 -timeout 20m -tags integration ./...) || exit 1; done

verify: lint test test-integration ## Everything CI runs; must stay green

secrets: ## Create .env with random local secrets, or add keys missing from an existing one
	@$(ROOT)/scripts/gen-env.sh

.env:
	@$(ROOT)/scripts/gen-env.sh

up: .env ## Start compose profiles, e.g. make up PROFILE=core,obs
	@install -d -m 0755 $(ROOT)/.local-state/prometheus
	@$(COMPOSE) $(PROFILE_FLAGS) up $(if $(filter 1,$(PREBUILT_DEPENDENCY_IMAGES)),--no-build,) -d --wait --wait-timeout 180
	@if [[ -n "$(filter stream all,$(COMPOSE_PROFILES))" ]]; then \
	  $(COMPOSE) --profile stream exec -T --user postgres timescaledb bash -s < $(ROOT)/scripts/upgrade-timescaledb.sh; fi
	@if [[ -n "$(filter obs all,$(COMPOSE_PROFILES))" ]]; then \
	  for target in 'tempo 3200 /ready' 'loki 3100 /ready' 'otel-collector 13133 /'; do \
	    read -r svc port path <<< "$$target"; address=$$($(COMPOSE) --profile obs port "$$svc" "$$port"); \
	    curl --fail --silent --show-error --retry 30 --retry-all-errors --retry-delay 2 --max-time 3 \
	      "http://$$address$$path" --output /dev/null || exit 1; \
	  done; fi
	@if $(COMPOSE) --profile '*' ps --status running --services | grep -qx postgres; then $(MAKE) db-provision; fi
	@$(COMPOSE) --profile '*' ps

db-provision: .env ## (Re)apply Postgres roles and databases for INFRAPILOT_SERVICES (idempotent, ADR-0018)
	@$(COMPOSE) --profile core exec -T --user postgres postgres bash /docker-entrypoint-initdb.d/01-roles.sh

down: .env ## Stop every InfraPilot compose service (VOLUMES=1 also deletes data)
	@$(COMPOSE) --profile '*' down --remove-orphans $(if $(VOLUMES),--volumes,)

ps: .env
	@$(COMPOSE) --profile '*' ps

logs: .env
	@$(COMPOSE) --profile '*' logs -f --tail=100

.PHONY: update-inventory
update-inventory:
	@scripts/telemetry-inventory.sh "$(INVENTORY_ACTION)" "$(KIND_CLUSTER)" "$(INVENTORY_NAMESPACE)" "$(INVENTORY_RELEASE)" "$(INVENTORY_SERVICE)"
	@if $(COMPOSE) --profile obs ps --status running --services | grep -qx prometheus; then \
	  $(COMPOSE) --profile obs kill -s HUP prometheus; fi

cluster: ## Create the local kind cluster (idempotent)
	@if $(GOTOOL) kind get clusters 2>/dev/null | grep -qx $(KIND_CLUSTER); then echo "kind cluster $(KIND_CLUSTER) exists"; \
	 else $(GOTOOL) kind create cluster --name $(KIND_CLUSTER) --config $(ROOT)/deploy/kind/cluster.yaml --wait 120s; fi
	@kubectl --context $(KUBE_CONTEXT) get nodes

cluster-down: ## Delete the local kind cluster
	@$(GOTOOL) kind delete cluster --name $(KIND_CLUSTER)
	@$(MAKE) update-inventory INVENTORY_ACTION=remove-cluster

image: ## Build the conformance image used to exercise the Helm library chart
	@docker build -f $(ROOT)/tests/platform/conformance/Dockerfile -t $(CONFORMANCE_IMAGE) $(ROOT)

deploy: image ## Build the conformance image, install the chart (built on infrapilot-lib) into kind, run helm test
	@$(MAKE) deploy-only

deploy-only: ## Install an already built CONFORMANCE_IMAGE (CI deploys the image it scanned) and run helm test
	@scripts/load-kind-dependencies.sh "$(KIND_CLUSTER)" postgres
	@$(GOTOOL) kind load docker-image $(CONFORMANCE_IMAGE) --name $(KIND_CLUSTER)
	@kubectl --context $(KUBE_CONTEXT) create namespace $(HELM_NAMESPACE) --dry-run=client -o yaml | kubectl --context $(KUBE_CONTEXT) apply -f - >/dev/null
	@kubectl --context $(KUBE_CONTEXT) label namespace $(HELM_NAMESPACE) --overwrite \
	    pod-security.kubernetes.io/enforce=restricted pod-security.kubernetes.io/warn=restricted >/dev/null
	@helm dependency update $(ROOT)/tests/helm/conformance >/dev/null
	@$(MAKE) update-inventory INVENTORY_ACTION=add INVENTORY_NAMESPACE="$(HELM_NAMESPACE)" INVENTORY_RELEASE="$(HELM_RELEASE)" INVENTORY_SERVICE=conformance
	@helm --kube-context $(KUBE_CONTEXT) upgrade --install $(HELM_RELEASE) $(ROOT)/tests/helm/conformance \
	    --namespace $(HELM_NAMESPACE) --wait --timeout 180s \
	    --set image.repository=$(firstword $(subst :, ,$(CONFORMANCE_IMAGE))) --set image.tag=$(lastword $(subst :, ,$(CONFORMANCE_IMAGE))) \
	    --set otlp.endpoint=$(OTLP_ENDPOINT) \
	    $(if $(OTLP_EGRESS_CIDR),--set otlp.egressCIDR=$(OTLP_EGRESS_CIDR) --set 'otlp.egressExcept=null',)
	@helm --kube-context $(KUBE_CONTEXT) test $(HELM_RELEASE) --namespace $(HELM_NAMESPACE) --logs

undeploy: ## Remove the conformance release and its namespace (including the kept test database)
	@helm --kube-context $(KUBE_CONTEXT) uninstall $(HELM_RELEASE) --namespace $(HELM_NAMESPACE) --ignore-not-found
	@kubectl --context $(KUBE_CONTEXT) delete namespace $(HELM_NAMESPACE) --ignore-not-found --wait
	@$(MAKE) update-inventory INVENTORY_ACTION=remove INVENTORY_NAMESPACE="$(HELM_NAMESPACE)" INVENTORY_RELEASE="$(HELM_RELEASE)"

e2e: ## Verify the deployed conformance service reports traces/metrics to the obs profile (needs make up PROFILE=obs)
	@cd $(ROOT)/tests && KUBE_CONTEXT=$(KUBE_CONTEXT) HELM_NAMESPACE=$(HELM_NAMESPACE) HELM_RELEASE=$(HELM_RELEASE) \
	    $(GO) test -count=1 -timeout 10m -tags e2e -run '^TestE2E_ConformanceRelease$$' ./e2e/...

# ---------------------------------------------------------------- services on kind (M02+)
CERT_MANAGER_VERSION ?= v1.19.1
SERVICES_NAMESPACE ?= infrapilot
DEPS_NAMESPACE ?= infrapilot-deps
SERVICES ?= control-plane stream-processor check-runner query-service telemetry-ingestion incident-engine notification-service api-gateway
SERVICE_TAG ?= $(GIT_REV)

kind-platform: ## Install cert-manager and the internal CA issuer into kind (idempotent)
	@helm --kube-context $(KUBE_CONTEXT) upgrade --install cert-manager oci://quay.io/jetstack/charts/cert-manager \
	    --version $(CERT_MANAGER_VERSION) --namespace cert-manager --create-namespace --set crds.enabled=true --wait --timeout 300s
	@kubectl --context $(KUBE_CONTEXT) apply -f $(ROOT)/deploy/kind/cert-manager/issuers.yaml
	@kubectl --context $(KUBE_CONTEXT) wait --for=condition=Ready clusterissuer/infrapilot-internal-ca --timeout=120s

kind-deps: ## Install the database, identity and messaging dependencies into kind
	@scripts/load-kind-dependencies.sh "$(KIND_CLUSTER)" postgres timescaledb redis kafka keycloak
	@kubectl --context $(KUBE_CONTEXT) create namespace $(SERVICES_NAMESPACE) --dry-run=client -o yaml | kubectl --context $(KUBE_CONTEXT) apply -f - >/dev/null
	@kubectl --context $(KUBE_CONTEXT) label namespace $(SERVICES_NAMESPACE) --overwrite \
	    pod-security.kubernetes.io/enforce=restricted pod-security.kubernetes.io/warn=restricted >/dev/null
	@kubectl --context $(KUBE_CONTEXT) create namespace $(DEPS_NAMESPACE) --dry-run=client -o yaml | kubectl --context $(KUBE_CONTEXT) apply -f - >/dev/null
	@kubectl --context $(KUBE_CONTEXT) label namespace $(DEPS_NAMESPACE) --overwrite pod-security.kubernetes.io/enforce=baseline >/dev/null
	@strategy=$$(kubectl --context $(KUBE_CONTEXT) -n $(DEPS_NAMESPACE) get deployment keycloak --ignore-not-found -o jsonpath='{.spec.strategy.type}') || exit 1; \
	  if [[ "$$strategy" == RollingUpdate ]]; then \
	    kubectl --context $(KUBE_CONTEXT) -n $(DEPS_NAMESPACE) patch deployment keycloak --type=merge \
	      -p '{"spec":{"strategy":{"type":"Recreate","rollingUpdate":null}}}'; fi
	@helm --kube-context $(KUBE_CONTEXT) upgrade --install infrapilot-deps $(ROOT)/deploy/kind/deps --namespace $(DEPS_NAMESPACE) \
	    --set servicesNamespace=$(SERVICES_NAMESPACE) --set otlp.endpoint=$(OTLP_ENDPOINT) --wait --timeout 600s
	@for server in postgres timescaledb; do \
	  kubectl --context $(KUBE_CONTEXT) -n $(DEPS_NAMESPACE) exec -i statefulset/$$server -- \
	    bash -s < $(ROOT)/deploy/kind/deps/files/01-roles.sh >/dev/null || exit 1; \
	done
	@kubectl --context $(KUBE_CONTEXT) -n $(DEPS_NAMESPACE) exec -i statefulset/timescaledb -- \
	    bash -s < $(ROOT)/deploy/kind/deps/files/02-streamprocessor.sh >/dev/null
	@kubectl --context $(KUBE_CONTEXT) -n $(DEPS_NAMESPACE) exec -i statefulset/timescaledb -- \
	    bash -s -- streamprocessor < $(ROOT)/scripts/upgrade-timescaledb.sh
	@scripts/refresh-kind-db-clients.sh "$(KUBE_CONTEXT)" "$(SERVICES_NAMESPACE)"

images: ## Build the service images (tag: git revision)
	@for s in $(SERVICES); do docker build -q -f $(ROOT)/services/$$s/Dockerfile --build-arg REVISION=$(GIT_REV) \
	    -t infrapilot/$$s:$(SERVICE_TAG) $(ROOT) >/dev/null || exit 1; echo "built infrapilot/$$s:$(SERVICE_TAG)"; done

deploy-services: images ## Build, load and install the services into kind, then run their helm tests (needs kind-platform kind-deps)
	@$(MAKE) deploy-services-only

deploy-services-only: ## Load already built infrapilot/<service>:SERVICE_TAG images (CI deploys the images it scanned) and install them
	@$(if $(OTLP_EGRESS_CIDR),,$(error cannot resolve $(OTLP_ENDPOINT) from the kind node: services would lose telemetry egress))
	@for s in $(SERVICES); do \
	  $(GOTOOL) kind load docker-image infrapilot/$$s:$(SERVICE_TAG) --name $(KIND_CLUSTER) >/dev/null && \
	  helm dependency update $(ROOT)/deploy/helm/$$s >/dev/null && \
	  $(MAKE) update-inventory INVENTORY_ACTION=add INVENTORY_NAMESPACE="$(SERVICES_NAMESPACE)" INVENTORY_RELEASE="$$s" INVENTORY_SERVICE="$$s" && \
	  helm --kube-context $(KUBE_CONTEXT) upgrade --install $$s $(ROOT)/deploy/helm/$$s --namespace $(SERVICES_NAMESPACE) \
	    -f $(ROOT)/deploy/kind/values/$$s.yaml --set image.tag=$(SERVICE_TAG) \
	    --set 'networkPolicy.egress.extraRules[0].to[0].ipBlock.cidr=$(OTLP_EGRESS_CIDR)' --set 'networkPolicy.egress.extraRules[0].ports[0].port=4317' \
	    --wait --timeout 300s && \
	  kubectl --context $(KUBE_CONTEXT) -n $(SERVICES_NAMESPACE) rollout status deployment/$$s --timeout=300s && \
	  helm --kube-context $(KUBE_CONTEXT) test $$s --namespace $(SERVICES_NAMESPACE) --logs || exit 1; \
	done

e2e-services: ## End-to-end checks of the deployed services: API, cross-service traces, metrics, retention job (needs make up PROFILE=obs)
	@cd $(ROOT)/tests && KUBE_CONTEXT=$(KUBE_CONTEXT) SERVICES_NAMESPACE=$(SERVICES_NAMESPACE) DEPS_NAMESPACE=$(DEPS_NAMESPACE) \
	    $(GO) test -count=1 -timeout 10m -tags e2e -run 'TestE2E_Services' ./e2e/...

e2e-m03: ## End-to-end check from public API through Kafka, TimescaleDB and the result API
	@cd $(ROOT)/tests && KUBE_CONTEXT=$(KUBE_CONTEXT) SERVICES_NAMESPACE=$(SERVICES_NAMESPACE) DEPS_NAMESPACE=$(DEPS_NAMESPACE) \
	    $(GO) test -count=1 -timeout 5m -tags e2e -run '^TestE2E_M03$$' ./e2e/...

load-m03: ## Verify 10k-check scheduling drift and F07 backpressure on kind
	@KUBE_CONTEXT=$(KUBE_CONTEXT) SERVICES_NAMESPACE=$(SERVICES_NAMESPACE) DEPS_NAMESPACE=$(DEPS_NAMESPACE) \
	    $(ROOT)/tests/load/m03-acceptance.sh

chaos-m03: ## Verify F05 lease recovery after a check-runner pod is killed
	@KUBE_CONTEXT=$(KUBE_CONTEXT) SERVICES_NAMESPACE=$(SERVICES_NAMESPACE) DEPS_NAMESPACE=$(DEPS_NAMESPACE) \
	    $(ROOT)/tests/chaos/m03-f05.sh

LOAD_EVIDENCE ?= $(ROOT)/.local-evidence/M02

load-smoke: ## k6 smoke test against the services on kind: p99 < 300 ms at 200 rps (writes a summary to LOAD_EVIDENCE)
	@mkdir -p $(LOAD_EVIDENCE)
	@KC_ADMIN_PASSWORD="$$(kubectl --context $(KUBE_CONTEXT) -n $(DEPS_NAMESPACE) get secret deps-credentials -o jsonpath='{.data.keycloak-admin-password}' | base64 -d)" \
	  k6 run --summary-export $(LOAD_EVIDENCE)/k6-smoke-summary.json $(ROOT)/tests/load/smoke.js

undeploy-services: ## Remove the services and their dependencies from kind
	@for s in $(SERVICES); do helm --kube-context $(KUBE_CONTEXT) uninstall $$s --namespace $(SERVICES_NAMESPACE) --ignore-not-found && \
	  $(MAKE) update-inventory INVENTORY_ACTION=remove INVENTORY_NAMESPACE="$(SERVICES_NAMESPACE)" INVENTORY_RELEASE="$$s" || exit 1; done
	@helm --kube-context $(KUBE_CONTEXT) uninstall infrapilot-deps --namespace $(DEPS_NAMESPACE) --ignore-not-found

clean: ## Remove build artefacts
	@rm -rf $(ROOT)/bin $(ROOT)/coverage.*

.PHONY: e2e-m04
e2e-m04: ## Verify incident detection, recovery, confirmed mail delivery and latency on kind
	@kubectl --context $(KUBE_CONTEXT) -n $(DEPS_NAMESPACE) apply -f $(ROOT)/tests/e2e/fixtures/m04-mail.yaml
	@kubectl --context $(KUBE_CONTEXT) -n $(DEPS_NAMESPACE) rollout status deployment/m04-mail --timeout=120s
	@cd $(ROOT)/tests && KUBE_CONTEXT=$(KUBE_CONTEXT) SERVICES_NAMESPACE=$(SERVICES_NAMESPACE) DEPS_NAMESPACE=$(DEPS_NAMESPACE) \
	    $(GO) test -v -count=1 -timeout 8m -tags e2e -run '^TestE2E_M04$$' ./e2e/...
