.DEFAULT_GOAL := help

DIST_DIR ?= bin
GO_PKGS ?= ./...
TEST_COUNT ?= 1
TEST_TIMEOUT ?= 10m
TEST_ARGS ?= -race -count=$(TEST_COUNT) -timeout=$(TEST_TIMEOUT) -cover

# All cmd/* binaries plus the CLI from client/
CMDS ?= $(notdir $(wildcard cmd/*))

.PHONY: help
help: #@makehelp Show this help
	@grep -E '^[a-zA-Z_-]+:.*#@makehelp' $(MAKEFILE_LIST) | \
		awk -F ':.*#@makehelp ' '{printf "  \033[36m%-16s\033[0m %s\n", $$1, $$2}'
	@printf "  \033[36m%-16s\033[0m %s\n" "docker-<target>" "Run any target in the toolchain image, e.g. make docker-check"

.PHONY: check-deps
check-deps: #@makehelp Check that required tools are installed
	@for t in go golangci-lint buf protoc-gen-go protoc-gen-go-grpc protoc-gen-doc mockery jq; do \
		command -v $$t >/dev/null 2>&1 || { echo "$$t is required but not installed"; exit 1; }; \
	done

.PHONY: gomod
gomod: #@makehelp Tidy and download go module dependencies
	@echo "⇒ Tidy requirements"
	@go mod tidy
	@echo "⇒ OK"

.PHONY: fmts
fmts: #@makehelp Format .go files
	@echo "⇒ Format code"
	golangci-lint fmt $(GO_PKGS)
	@echo "⇒ OK"

.PHONY: lint
lint: #@makehelp Run golangci-lint, buf lint and shellcheck
	@echo "⇒ Run golangci-lint"
	golangci-lint run $(GO_PKGS)
	@for m in api/proto app_config/proto; do echo "⇒ Run buf lint $$m"; (cd $$m && buf lint) || exit 1; done
	@if command -v shellcheck >/dev/null 2>&1 && ls .claude/hooks/*.sh >/dev/null 2>&1; then echo "⇒ Run shellcheck"; shellcheck .claude/hooks/*.sh; fi
	@echo "⇒ OK"

.PHONY: test
test: #@makehelp Run unit tests in $(GO_PKGS). Example GO_PKGS=./internal/storage/...
	@echo "⇒ Run go test"
	go test $(TEST_ARGS) $(GO_PKGS)
	@echo "⇒ OK"

.PHONY: test-integration
test-integration: #@makehelp Run unit and integration tests: real daemon, sockets, fsnotify
	@echo "⇒ Run go test -tags integration"
	go test -tags integration $(TEST_ARGS) $(GO_PKGS)
	@echo "⇒ OK"

.PHONY: cover
cover: #@makehelp Run tests and produce coverage.html
	@echo "⇒ Run go test with coverage output"
	go test -race -count=$(TEST_COUNT) -coverpkg=./... -coverprofile=coverage.txt $(GO_PKGS)
	@go tool cover -html=coverage.txt -o coverage.html
	@echo "⇒ See detailed report in coverage.html"

.PHONY: gogen
gogen: #@makehelp Run go generate (buf: Go code and docs/gen, mockery)
	@echo "⇒ Generate code"
	go generate $(GO_PKGS)
	@echo "⇒ OK"

.PHONY: gogen-check
gogen-check: gogen #@makehelp Fail if generated code and docs are not committed/staged
	@echo "⇒ Check generated code"
	@git diff --exit-code -- gen/ docs/gen/ '*mock_*_test.go' || { echo "generated code is out of date, run 'make gogen'"; exit 1; }
	@test -z "$$(git ls-files --others --exclude-standard -- gen/ docs/gen/)" || { echo "new generated files are not staged, run 'git add gen docs/gen'"; exit 1; }
	@echo "⇒ OK"

.PHONY: clean-gen
clean-gen: #@makehelp Delete all generated files
	rm -rf gen docs/gen

.PHONY: build
build: $(CMDS) dnsctl #@makehelp Build binaries

.PHONY: $(CMDS)
$(CMDS):
	@echo "⇒ Building $@"
	go build -o $(DIST_DIR)/$@ ./cmd/$@
	@echo "⇒ OK"

.PHONY: dnsctl
dnsctl:
	@echo "⇒ Building $@"
	go build -o $(DIST_DIR)/$@ ./client
	@echo "⇒ OK"

.PHONY: check-fast
check-fast: lint test #@makehelp Lint and test (used by the Claude Code Stop hook)

.PHONY: check
check: gogen-check lint test build #@makehelp Run everything before a commit

PLANTUML_IMAGE ?= plantuml/plantuml:1.2026.10

.PHONY: diagrams
diagrams: #@makehelp Render docs/c4 and spec diagrams to SVG
	@if command -v plantuml >/dev/null 2>&1; then \
		plantuml -tsvg docs/c4/*.puml docs/specs/*/diagrams/*.puml; \
	else \
		docker run --rm -u $$(id -u):$$(id -g) -v $(CURDIR):/data -w /data $(PLANTUML_IMAGE) \
			-tsvg docs/c4/*.puml docs/specs/*/diagrams/*.puml; \
	fi

.PHONY: clean
clean: #@makehelp Clean build artifacts
	rm -rf $(DIST_DIR) coverage.txt coverage.html .local

DOCKER_IMAGE ?= dnsmgr-build
DOCKER_CACHE_VOLUME ?= dnsmgr-cache

DOCKER_RUN = docker run --rm -t \
	-u $(shell id -u):$(shell id -g) \
	-v $(CURDIR):/src \
	-v $(DOCKER_CACHE_VOLUME):/cache \
	$(DOCKER_IMAGE)

.PHONY: docker-image
docker-image: #@makehelp Build the toolchain image (build/Dockerfile)
	@echo "⇒ Build $(DOCKER_IMAGE)"
	docker build -t $(DOCKER_IMAGE) -f build/Dockerfile build
	@echo "⇒ OK"

.PHONY: docker-clean
docker-clean: #@makehelp Remove the toolchain image and its cache volume
	-docker volume rm $(DOCKER_CACHE_VOLUME)
	-docker image rm $(DOCKER_IMAGE)

# make docker-<target> runs `make <target>` inside the toolchain image,
# e.g. make docker-check, make docker-build, make docker-test GO_PKGS=./internal/storage/...
# The image is refreshed quietly: the build log is shown only when it fails.
docker-%:
	@out=$$(docker build -q -t $(DOCKER_IMAGE) -f build/Dockerfile build 2>&1) \
		|| { printf '%s\n' "$$out"; exit 1; }
	@echo "⇒ make $* in $(DOCKER_IMAGE)"
	@$(DOCKER_RUN) make $* $(if $(filter command line environment,$(origin GO_PKGS)),GO_PKGS=$(GO_PKGS))

DEMO_COMPOSE = docker compose -f deploy/compose/compose.yaml

.PHONY: demo-up
demo-up: #@makehelp Start the two-node cluster demo in docker compose (Dockerfile, deploy/compose)
	$(DEMO_COMPOSE) up -d --build

.PHONY: demo-down
demo-down: #@makehelp Stop the cluster demo and remove its volumes
	$(DEMO_COMPOSE) down -v
