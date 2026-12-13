# agent-fleet build, check and release commands (V0.6).
#
#   make            list the commands
#   make check      what CI and every commit must pass (gofmt, vet, tests)
#   make dist       cross-compile all platforms into dist/ with archives + SHA256SUMS
#   make release VERSION=v0.6.0
#                   tag the current commit and push the tag; GitHub Actions
#                   (.github/workflows/release.yml) builds and publishes the
#                   GitHub Release that users download from
#
# Needs: Go (version in go.mod), git, tar, zip, sha256sum or shasum.
# On Windows run it from Git Bash with GNU make installed.

SHELL      := /bin/sh
.DEFAULT_GOAL := help

REPO       ?= hwhkit/hwh-agent-fleet
VERSION    ?= $(shell git describe --tags --always --dirty 2>/dev/null || echo dev)
LDFLAGS    := -s -w -X main.version=$(VERSION)
GOFLAGS    := -trimpath
CMDS       := fleet-hub fleet-daemon
PLATFORMS  := linux/amd64 linux/arm64 darwin/amd64 darwin/arm64 windows/amd64 windows/arm64
DIST       := dist
STAGE      := $(DIST)/stage
BIN        := bin
EXE        := $(shell go env GOEXE)
SHA256     := $(shell command -v sha256sum >/dev/null 2>&1 && echo sha256sum || echo shasum -a 256)

# Files shipped next to the binaries in every archive.
PKG_FILES  := README.md CHANGELOG.md deploy/README.md deploy/hub deploy/windows deploy/install.sh deploy/install.ps1

export CGO_ENABLED := 0

# Removals below use these as ./relative paths; never let them be empty.
ifeq ($(strip $(BIN)),)
$(error BIN must not be empty)
endif
ifeq ($(strip $(DIST)),)
$(error DIST must not be empty)
endif

.PHONY: help
help: ## list the commands
	@awk 'BEGIN{FS=":.*## "} /^[a-zA-Z_-]+:.*## /{printf "  \033[36m%-14s\033[0m %s\n", $$1, $$2}' $(MAKEFILE_LIST)

# ---------------------------------------------------------------- develop

.PHONY: build
build: ## build fleet-hub and fleet-daemon for this machine into bin/
	@mkdir -p $(BIN)
	go build $(GOFLAGS) -ldflags "$(LDFLAGS)" -o $(BIN)/ ./cmd/fleet-hub ./cmd/fleet-daemon
	@echo "built $(BIN)/fleet-hub$(EXE) $(BIN)/fleet-daemon$(EXE) ($(VERSION))"

.PHONY: fmt
fmt: ## gofmt every Go file in place
	gofmt -w $$(git ls-files '*.go')

.PHONY: fmt-check
fmt-check: ## fail if any Go file is not gofmt-clean
	@out=$$(gofmt -l $$(git ls-files '*.go')); if [ -n "$$out" ]; then echo "not gofmt-clean:"; echo "$$out"; exit 1; fi

.PHONY: vet
vet: ## go vet ./...
	go vet ./...

.PHONY: test
test: ## go test ./... (e2e included; the test binary plays the runner)
	go test ./...

.PHONY: check
check: fmt-check vet test ## everything CLAUDE.md requires before a commit

.PHONY: fsmdoc
fsmdoc: ## regenerate state-machine diagrams after editing proto/states.go
	go run ./cmd/fsmdoc

.PHONY: run-hub
run-hub: build ## run a local hub on :8080 with ./fleet-hub.db (create an account first: bin/fleet-hub user -name admin)
	$(BIN)/fleet-hub$(EXE) -listen 127.0.0.1:8080 -public-url http://127.0.0.1:8080 -db fleet-hub.db

# ---------------------------------------------------------------- package

.PHONY: dist
dist: clean-dist ## cross-compile every platform, archive each one, write SHA256SUMS
	@set -e; for target in $(PLATFORMS); do \
		os=$${target%/*}; arch=$${target#*/}; ext=""; [ "$$os" = windows ] && ext=.exe; \
		name=agent-fleet_$(VERSION)_$${os}_$${arch}; dir=$(STAGE)/$$name; \
		mkdir -p $$dir; \
		for cmd in $(CMDS); do \
			GOOS=$$os GOARCH=$$arch go build $(GOFLAGS) -ldflags "$(LDFLAGS)" -o $$dir/$$cmd$$ext ./cmd/$$cmd; \
		done; \
		for f in $(PKG_FILES); do mkdir -p $$dir/$$(dirname $$f); cp -R $$f $$dir/$$f; done; \
		if [ "$$os" = windows ]; then (cd $(STAGE) && zip -qr ../$$name.zip $$name); \
		else tar -C $(STAGE) -czf $(DIST)/$$name.tar.gz $$name; fi; \
		echo "packed $$name"; \
	done
	@rm -rf ./$(STAGE)
	@cd $(DIST) && $(SHA256) agent-fleet_* > SHA256SUMS && cat SHA256SUMS

.PHONY: clean-dist
clean-dist:
	@rm -rf ./$(DIST)

.PHONY: clean
clean: clean-dist ## remove bin/ and dist/
	@rm -rf ./$(BIN)

# ---------------------------------------------------------------- release

.PHONY: release
release: ## tag VERSION (e.g. make release VERSION=v0.6.0) and push it; CI publishes the GitHub Release
	@case "$(VERSION)" in v[0-9]*.[0-9]*.[0-9]*) ;; *) echo "usage: make release VERSION=vX.Y.Z[-dev|-test]"; exit 1;; esac
	@if [ -n "$$(git status --porcelain)" ]; then echo "working tree is not clean"; exit 1; fi
	@if git rev-parse -q --verify "refs/tags/$(VERSION)" >/dev/null; then echo "tag $(VERSION) already exists"; exit 1; fi
	@branch=$$(git rev-parse --abbrev-ref HEAD); case "$(VERSION)" in \
		*-*) ;; \
		*) case "$$branch" in release/*) ;; *) echo "final tags are cut on release/vX.Y (docs/README.md §2), not $$branch"; exit 1;; esac;; \
	esac
	$(MAKE) check
	git tag -a $(VERSION) -m "release $(VERSION)"
	git push origin $(VERSION)
	@echo "pushed $(VERSION): https://github.com/$(REPO)/actions — the release appears at https://github.com/$(REPO)/releases/tag/$(VERSION)"

.PHONY: publish
publish: dist ## upload dist/ to the GitHub Release for VERSION with the gh CLI (fallback when CI is unavailable)
	@command -v gh >/dev/null || { echo "gh CLI not found"; exit 1; }
	@pre=""; case "$(VERSION)" in *-*) pre=--prerelease;; esac; \
	gh release view $(VERSION) --repo $(REPO) >/dev/null 2>&1 \
		&& gh release upload $(VERSION) $(DIST)/agent-fleet_* $(DIST)/SHA256SUMS --clobber --repo $(REPO) \
		|| gh release create $(VERSION) $(DIST)/agent-fleet_* $(DIST)/SHA256SUMS --verify-tag $$pre --generate-notes --title "agent-fleet $(VERSION)" --repo $(REPO)
