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
	@for m in api/proto config/proto; do echo "⇒ Run buf lint $$m"; (cd $$m && buf lint) || exit 1; done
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

.PHONY: diagrams
diagrams: #@makehelp Render docs/c4 and spec diagrams to SVG (needs plantuml; not part of check)
	@command -v plantuml >/dev/null 2>&1 || { echo "plantuml is required but not installed"; exit 1; }
	plantuml -tsvg docs/c4/*.puml docs/specs/*/diagrams/*.puml

.PHONY: run-local
run-local: build #@makehelp Run dnsmgrd with configs/local.yaml (everything under ./.local/)
	@mkdir -p .local/etc .local/state .local/backup .local/run
	@test -e .local/etc/resolv.conf || printf 'search example.com\nnameserver 192.0.2.53\n' > .local/etc/resolv.conf
	@echo "⇒ dnsctl: $(DIST_DIR)/dnsctl --socket .local/run/grpc.sock list"
	$(DIST_DIR)/dnsmgrd --config configs/local.yaml

.PHONY: clean
clean: #@makehelp Clean build artifacts
	rm -rf $(DIST_DIR) coverage.txt coverage.html .local
