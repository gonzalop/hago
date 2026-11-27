.PHONY: all full help fmt fix lint vuln frontend build test test-host coverage coverage-html \
        install-tools version clean image dist

GO       ?= go
BINARY   := hago
CMD      := ./cmd/hago
PKGS     := ./cmd/... ./internal/... ./tools/...
FMT_DIRS := cmd internal tools
DATE     ?= $(shell date +%FT%T%z)
VERSION  ?= $(shell git describe --tags --always --dirty --match=v* 2>/dev/null || cat .version 2>/dev/null || echo dev)
LDFLAGS  := -X main.Version=$(VERSION) -X main.BuildDate=$(DATE)

# Verbosity: V=0 (one status line per step, output on error), V=1 (tool summaries), V=2 (commands + -v)
VERBOSE  ?= 0
V        ?= $(VERBOSE)
ifeq ($(V),0)
Q        := @
TEST_V   :=
VULN_V   :=
RUN      = @out=$$($(1) 2>&1) || { printf '%s\n' "$$out" >&2; exit 1; }
else ifeq ($(V),1)
Q        := @
TEST_V   :=
VULN_V   :=
RUN      = @$(1)
else
Q        :=
TEST_V   := -v
VULN_V   := -show verbose
RUN      = $(1)
endif

# Tool discovery (PATH -> GOPATH/bin -> ~/go/bin)
GOBIN       := $(shell $(GO) env GOPATH)/bin
find_tool    = $(or $(shell command -v $(1) 2>/dev/null),$(wildcard $(GOBIN)/$(1)),$(wildcard $(HOME)/go/bin/$(1)))
REVIVE      := $(call find_tool,revive)
STATICCHECK := $(call find_tool,staticcheck)
GOVULNCHECK := $(call find_tool,govulncheck)

define require_tool
	@if [ -z "$(1)" ] || [ ! -x "$(1)" ]; then \
		echo "Error: $(2) not found (run 'make install-tools')" >&2; \
		exit 1; \
	fi
endef

all: fix fmt lint build test ## Format, fix, lint, build, and test

full: clean fix fmt lint vuln build test coverage ## Clean, full verification + vuln check + coverage

help: ## Show available targets
	@echo "Usage: make [target] [V=0|1|2]"
	@grep -hE '^[a-zA-Z0-9_-]+:.*?## .*$$' $(MAKEFILE_LIST) | \
		awk 'BEGIN {FS = ":.*?## "}; {printf "  %-18s %s\n", $$1, $$2}'

fmt: ## Format Go source files with gofmt
	@echo "Formatting..."
	$(call RUN,gofmt -w $(FMT_DIRS))

fix: ## Modernize Go code with go fix
	@echo "Fixing..."
	$(call RUN,$(GO) fix $(PKGS))

lint: ## Run go vet, revive, and staticcheck
	$(call require_tool,$(REVIVE),revive)
	$(call require_tool,$(STATICCHECK),staticcheck)
	@echo "Linting..."
	$(call RUN,$(GO) vet $(PKGS))
	$(call RUN,"$(REVIVE)" -config revive.toml -set_exit_status $(PKGS))
	$(call RUN,"$(STATICCHECK)" $(PKGS))

vuln: ## Check dependencies and stdlib with govulncheck
	$(call require_tool,$(GOVULNCHECK),govulncheck)
	@echo "Checking vulnerabilities..."
	$(call RUN,"$(GOVULNCHECK)" $(VULN_V) $(PKGS))

frontend: ## Fetch the pinned Home Assistant frontend into internal/frontend/dist (embedded by build)
	$(call RUN,$(GO) run ./tools/fetchfrontend)

build: ## Build binary
	@echo "Building..."
	$(call RUN,$(GO) build -ldflags "$(LDFLAGS)" -o $(BINARY) $(CMD))

test: ## Run unit tests with race detector
	@echo "Running tests..."
	$(call RUN,$(GO) test -race $(TEST_V) $(PKGS))

# Tests that need the host's MQTT broker (HAGO_MQTT_BROKER, default
# 127.0.0.1:1883); they skip without one, which test-host treats as a failure.
HOST_PKGS  := ./internal/bootstrap ./internal/components/mqtt
HOST_TESTS := ^(TestMQTTBroker|TestMQTTExitCheckHost|TestSubscribeOverlappingFilters|TestRetainedOncePerSubscriber|TestUnsubscribe|TestSubscribeBatches|TestReconnectResubscribes|TestBirthAndWill|TestWebsockets|TestTLS)$$

test-host: ## Run the MQTT broker tests (outside the sandbox, broker running)
	@echo "Running host tests..."
	@out=$$($(GO) test -race -count=1 -v -run '$(HOST_TESTS)' $(HOST_PKGS) 2>&1); st=$$?; \
	if [ $$st -ne 0 ] || [ "$(V)" != 0 ]; then printf '%s\n' "$$out"; fi; \
	if printf '%s\n' "$$out" | grep -q -- '--- SKIP'; then \
		printf '%s\n' "$$out" | grep -m1 -B1 -- '--- SKIP' >&2; \
		echo "Error: host tests skipped (is the MQTT broker running?)" >&2; exit 1; \
	fi; \
	exit $$st

coverage: ## Generate coverage.out and print summary
	@echo "Generating coverage..."
	$(call RUN,$(GO) test -coverprofile=coverage.out -covermode=atomic -coverpkg=$(PKGS) $(PKGS))
	@$(GO) tool cover -func=coverage.out | $(if $(filter 0,$(V)),tail -n 1,cat)

coverage-html: coverage ## Generate HTML coverage report (coverage.html)
	@echo "Generating coverage HTML..."
	@$(GO) tool cover -html=coverage.out -o coverage.html

install-tools: ## Install revive, staticcheck, and govulncheck
	@echo "Installing tools..."
	$(call RUN,$(GO) install github.com/mgechev/revive@latest)
	$(call RUN,$(GO) install honnef.co/go/tools/cmd/staticcheck@latest)
	$(call RUN,$(GO) install golang.org/x/vuln/cmd/govulncheck@latest)

IMAGE     ?= localhost/hago:latest
ENGINE    ?= $(or $(shell command -v podman 2>/dev/null),docker)
DIST_DIR  ?= dist
DIST_VERSION ?= $(patsubst v%,%,$(VERSION))
DIST_NAME := hago-$(DIST_VERSION)

image: ## Build the container image (fetches the frontend when missing)
	@test -f internal/frontend/dist/index.html || $(MAKE) frontend
	@echo "Building image $(IMAGE)..."
	$(call RUN,$(ENGINE) build --build-arg VERSION=$(VERSION) --build-arg BUILD_DATE=$(DATE) -t $(IMAGE) .)

dist: image ## Build release tarball (image + Quadlets + install.sh) in dist/
	@echo "Packaging $(DIST_DIR)/$(DIST_NAME).tar.gz..."
	@stage=$$(mktemp -d) && trap 'rm -rf "$$stage"' EXIT && \
		root="$$stage/$(DIST_NAME)" && \
		mkdir -p "$$root/quadlet" && \
		printf '%s\n' "$(VERSION)" > "$$root/VERSION" && \
		$(ENGINE) image inspect --format '{{.Id}}' "$(IMAGE)" | sed 's/^sha256://' > "$$root/IMAGE_ID" && \
		$(ENGINE) save -o "$$root/hago-image.tar" "$(IMAGE)" && \
		install -m 0755 deploy/install.sh "$$root/install.sh" && \
		install -m 0644 deploy/quadlet/*.container \
			deploy/quadlet/*.service deploy/quadlet/*.timer deploy/quadlet/README.md \
			"$$root/quadlet/" && \
		mkdir -p "$(DIST_DIR)" && \
		rm -f "$(DIST_DIR)"/hago-*.tar.gz && \
		tar -czf "$(DIST_DIR)/$(DIST_NAME).tar.gz" -C "$$stage" "$(DIST_NAME)"
	@ls -lh "$(DIST_DIR)/$(DIST_NAME).tar.gz"

version: ## Print build version
	@echo "$(VERSION)"

clean: ## Remove build and test artifacts
	@echo "Cleaning..."
	$Q rm -rf $(BINARY) coverage.out coverage.html coverage.txt *.test
	$Q rm -f "$(DIST_DIR)"/hago-*.tar.gz && rmdir "$(DIST_DIR)" 2>/dev/null || true
