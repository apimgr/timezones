# PROJECT_NAME and PROJECT_ORG: IDEA.md project variables first, then the git remote, then the directory path.
PROJECT_NAME := $(shell sed -n 's/^project_name:[[:space:]]*//p' IDEA.md 2>/dev/null | head -n1 | tr -d '[:space:]')
ifeq ($(PROJECT_NAME),)
PROJECT_NAME := $(shell git remote get-url origin 2>/dev/null | sed -E 's|.*/([^/]+)$$|\1|; s|\.git$$||' || basename "$$(pwd)")
endif
PROJECT_ORG := $(shell sed -n 's/^project_org:[[:space:]]*//p' IDEA.md 2>/dev/null | head -n1 | tr -d '[:space:]')
ifeq ($(PROJECT_ORG),)
PROJECT_ORG := $(shell git remote get-url origin 2>/dev/null | sed -E 's|.*/([^/]+)/[^/]+(\.git)?$$|\1|' || basename "$$(dirname "$$(pwd)")")
endif

# INTERNAL_NAME is the frozen identity from IDEA.md.
INTERNAL_NAME := $(shell sed -n 's/^internal_name:[[:space:]]*//p' IDEA.md 2>/dev/null | head -n1 | tr -d '[:space:]')
ifeq ($(INTERNAL_NAME),)
INTERNAL_NAME := $(PROJECT_NAME)
endif

# VERSION env is a user override; otherwise use release.txt or the devel commit id.
VERSION ?= $(shell v=; [ -r release.txt ] && v=$$(tr -d '[:space:]' < release.txt); if [ -n "$$v" ]; then printf '%s' "$$v"; else git rev-parse --short=7 HEAD 2>/dev/null || printf devel; fi)
COMMIT_ID := $(shell git rev-parse --short=7 HEAD 2>/dev/null || printf N/A)
BUILD_EPOCH := $(shell date -u +%s)
BUILD_DATE := $(shell date -u -d @$(BUILD_EPOCH) +%Y-%m-%dT%H:%M:%SZ)

# Official site source order: site.txt, OFFICIAL_SITE environment variable, then empty.
OFFICIAL_SITE := $(shell if [ -f site.txt ]; then cat site.txt; else printf '%s' "$${OFFICIAL_SITE:-}"; fi)

TMP_ROOT ?= $(if $(TMPDIR),$(TMPDIR),$(HOME)/.local/tmp)
PROJECT_TMP_DIR ?= $(TMP_ROOT)/$(PROJECT_ORG)/$(INTERNAL_NAME)
export PROJECT_TMP_DIR
BINDIR ?= $(PROJECT_TMP_DIR)/go/bin
RELDIR ?= $(PROJECT_TMP_DIR)/go/release
PLATFORMS ?= linux/amd64,linux/arm64,darwin/amd64,darwin/arm64,windows/amd64,windows/arm64,freebsd/amd64,freebsd/arm64
REGISTRY ?= ghcr.io/$(PROJECT_ORG)/$(PROJECT_NAME)
PLATFORM_REPO_URL := $(shell git remote get-url origin 2>/dev/null | sed -E 's/\.git$$//')
PROJECT_DESCRIPTION := Timezones provides a comprehensive reference dataset of world timezones through a versioned REST API, GraphQL endpoint, and web interface.
MAINTAINER_NAME ?= $(PROJECT_ORG)
MAINTAINER_EMAIL ?=
GO_CACHE ?= $(PROJECT_TMP_DIR)/go/mod
GO_BUILD ?= $(PROJECT_TMP_DIR)/go/build
DOCKER_MEM ?= 8g
DOCKER_CPUS ?= 2
DOCKER_CPU_SHARES ?= 256
DOCKER_TIMEOUT ?= 3600

LDFLAGS := -s -w -X 'main.Version=$(VERSION)' -X 'main.CommitID=$(COMMIT_ID)' -X 'main.BuildEpoch=$(BUILD_EPOCH)' -X 'main.OfficialSite=$(OFFICIAL_SITE)'
DEBUG_LDFLAGS := -X 'main.Version=$(VERSION)' -X 'main.CommitID=$(COMMIT_ID)' -X 'main.BuildEpoch=$(BUILD_EPOCH)' -X 'main.OfficialSite=$(OFFICIAL_SITE)'
DEBUG_GCFLAGS := all=-N -l
GO_DOCKER_RUN := timeout -k 30 $(DOCKER_TIMEOUT) docker run --rm --no-healthcheck \
	--name $(PROJECT_NAME)-$$(od -An -N4 -tx1 /dev/urandom | tr -d ' \n') \
	--memory=$(DOCKER_MEM) --cpus=$(DOCKER_CPUS) --cpu-shares=$(DOCKER_CPU_SHARES) \
	-v "$(PWD):/app" \
	-v "$(PROJECT_TMP_DIR):$(PROJECT_TMP_DIR)" \
	-v "$(GO_CACHE):/usr/local/share/go/pkg/mod" \
	-v "$(GO_BUILD):/usr/local/share/go/cache" \
	-w /app -e PROJECT_TMP_DIR="$(PROJECT_TMP_DIR)" \
	-e GOMODCACHE=/usr/local/share/go/pkg/mod -e GOCACHE=/usr/local/share/go/cache \
	-e CGO_ENABLED=0 -e GOFLAGS=-buildvcs=false
GO_DOCKER := $(GO_DOCKER_RUN) casjaysdev/go:latest

.DEFAULT_GOAL := help
.PHONY: build test release docker clean help

build: clean
	@mkdir -p "$(BINDIR)" "$(GO_CACHE)" "$(GO_BUILD)"
	@echo "Building debug binaries, version $(VERSION)..."
	@$(GO_DOCKER_RUN) -v "$(abspath $(BINDIR)):/build-out" -e BUILD_LDFLAGS="$(DEBUG_LDFLAGS)" -e BUILD_GCFLAGS="$(DEBUG_GCFLAGS)" casjaysdev/go:latest sh -c ' \
		set -e; \
		go mod tidy; \
		go mod download; \
		echo "Building $(PROJECT_NAME) (local platform)..."; \
		GOOS=$$(go env GOOS) GOARCH=$$(go env GOARCH) go build -buildvcs=false -gcflags "$$BUILD_GCFLAGS" -ldflags "$$BUILD_LDFLAGS" -o /build-out/$(PROJECT_NAME) ./src; \
		if [ -d src/client ]; then \
			echo "Building $(PROJECT_NAME)-cli (local platform)..."; \
			GOOS=$$(go env GOOS) GOARCH=$$(go env GOARCH) go build -buildvcs=false -gcflags "$$BUILD_GCFLAGS" -ldflags "$$BUILD_LDFLAGS" -o /build-out/$(PROJECT_NAME)-cli ./src/client; \
		fi; \
		for platform in $$(echo "$(PLATFORMS)" | tr "," " "); do \
			OS=$${platform%/*}; ARCH=$${platform#*/}; EXT=""; \
			if [ "$$OS" = windows ]; then EXT=.exe; fi; \
			echo "Building server $$OS/$$ARCH..."; \
			GOOS=$$OS GOARCH=$$ARCH go build -buildvcs=false -gcflags "$$BUILD_GCFLAGS" -ldflags "$$BUILD_LDFLAGS" -o /build-out/$(PROJECT_NAME)-$$OS-$$ARCH$$EXT ./src; \
			if [ -d src/client ]; then \
				echo "Building CLI $$OS/$$ARCH..."; \
				GOOS=$$OS GOARCH=$$ARCH go build -buildvcs=false -gcflags "$$BUILD_GCFLAGS" -ldflags "$$BUILD_LDFLAGS" -o /build-out/$(PROJECT_NAME)-cli-$$OS-$$ARCH$$EXT ./src/client; \
				case "$$OS" in linux|darwin|windows) \
					echo "Building optional GUI CLI $$OS/$$ARCH..."; \
					GOOS=$$OS GOARCH=$$ARCH go build -buildvcs=false -gcflags "$$BUILD_GCFLAGS" -tags gui -ldflags "$$BUILD_LDFLAGS" -o /build-out/$(PROJECT_NAME)-cli-gui-$$OS-$$ARCH$$EXT ./src/client ;; \
				esac; \
			fi; \
		done'
	@echo "Build complete: $(BINDIR)/"

release:
	@mkdir -p "$(RELDIR)" "$(GO_CACHE)" "$(GO_BUILD)"
	@find "$(RELDIR)" -mindepth 1 -maxdepth 1 -exec rm -rf -- {} +
	@echo "Building production binaries, version $(VERSION)..."
	@$(GO_DOCKER_RUN) -v "$(abspath $(RELDIR)):/release-out" -e BUILD_LDFLAGS="$(LDFLAGS)" casjaysdev/go:latest sh -c ' \
		set -e; \
		go mod tidy; \
		go mod download; \
		for platform in $$(echo "$(PLATFORMS)" | tr "," " "); do \
			OS=$${platform%/*}; ARCH=$${platform#*/}; EXT=""; \
			if [ "$$OS" = windows ]; then EXT=.exe; fi; \
			echo "Building server $$OS/$$ARCH..."; \
			GOOS=$$OS GOARCH=$$ARCH go build -buildvcs=false -trimpath -ldflags "$$BUILD_LDFLAGS" -o /release-out/$(PROJECT_NAME)-$$OS-$$ARCH$$EXT ./src; \
			if [ -d src/client ]; then \
				echo "Building CLI $$OS/$$ARCH..."; \
				GOOS=$$OS GOARCH=$$ARCH go build -buildvcs=false -trimpath -ldflags "$$BUILD_LDFLAGS" -o /release-out/$(PROJECT_NAME)-cli-$$OS-$$ARCH$$EXT ./src/client; \
			fi; \
		done'
	@printf '%s\n' "$(VERSION)" > "$(RELDIR)/version.txt"
	@tar --exclude='.git' --exclude='.github' --exclude='.gitea' --exclude='binaries' --exclude='releases' --exclude='*.tar.gz' -czf "$(RELDIR)/$(PROJECT_NAME)-$(VERSION)-source.tar.gz" .
	@cd "$(RELDIR)" && FILES="$$(ls)" && sha256sum $$FILES > sha256.txt && sha512sum $$FILES > sha512.txt
	@echo "Release build complete: $(RELDIR)/"

docker:
	@echo "Building Docker image $(VERSION)..."
	@docker buildx version >/dev/null 2>&1 || { echo "docker buildx required" >&2; exit 1; }
	@docker buildx create --name multiarch-builder --use 2>/dev/null || docker buildx use multiarch-builder
	@docker buildx build -f docker/Dockerfile --load \
		--build-arg VERSION="$(VERSION)" --build-arg BUILD_DATE="$(BUILD_DATE)" \
		--build-arg BUILD_EPOCH="$(BUILD_EPOCH)" --build-arg COMMIT_ID="$(COMMIT_ID)" \
		--build-arg OFFICIAL_SITE="$(OFFICIAL_SITE)" \
		--label "maintainer=$(MAINTAINER_NAME)$(if $(MAINTAINER_EMAIL), <$(MAINTAINER_EMAIL)>)" \
		--label "org.opencontainers.image.vendor=$(PROJECT_ORG)" \
		--label "org.opencontainers.image.authors=$(PROJECT_ORG)" \
		--label "org.opencontainers.image.title=$(PROJECT_NAME)" \
		--label "org.opencontainers.image.base.name=$(PROJECT_NAME)" \
		--label "org.opencontainers.image.description=$(PROJECT_NAME) - $(PROJECT_DESCRIPTION)" \
		--label "org.opencontainers.image.licenses=MIT" \
		--label "org.opencontainers.image.created=$(BUILD_DATE)" \
		--label "org.opencontainers.image.version=$(VERSION)" \
		--label "org.opencontainers.image.schema-version=$(VERSION)" \
		--label "org.opencontainers.image.revision=$(COMMIT_ID)" \
		--label "org.opencontainers.image.url=$(PLATFORM_REPO_URL)" \
		--label "org.opencontainers.image.source=$(PLATFORM_REPO_URL)" \
		--label "org.opencontainers.image.documentation=$(PLATFORM_REPO_URL)" \
		--label "org.opencontainers.image.vcs-type=Git" \
		--label "com.github.containers.toolbox=false" \
		-t "$(REGISTRY):$(VERSION)" -t "$(REGISTRY):latest" .
	@IMAGE="$(REGISTRY):$(VERSION)" ./tests/image.sh
	@echo "Docker build complete: $(REGISTRY):$(VERSION)"

test:
	@mkdir -p "$(GO_CACHE)" "$(GO_BUILD)"
	@echo "Running tests with coverage..."
	@mkdir -p "$(PROJECT_TMP_DIR)/runs"
	@$(GO_DOCKER) sh -c 'set -eu; RUN_DIR=$$(mktemp -d "$(PROJECT_TMP_DIR)/runs/$(INTERNAL_NAME)-XXXXXX"); trap "rm -r -- \"$$RUN_DIR\"" EXIT; export TMPDIR="$$RUN_DIR"; COVDIR="$$RUN_DIR/coverage"; mkdir -p "$$COVDIR/data"; go mod download; go vet ./...; staticcheck ./...; govulncheck ./...; if ls tests/*.sh >/dev/null 2>&1; then shellcheck tests/*.sh; shfmt -d -i 2 -ci tests/*.sh; fi; go test -v -cover ./... -args -test.gocoverdir="$$COVDIR/data"; go tool covdata textfmt -i="$$COVDIR/data" -o="$$COVDIR/coverage.out"; COVERAGE=$$(go tool cover -func="$$COVDIR/coverage.out" | awk "\$$1 == \"total:\" {gsub(\"%\", \"\", \$$3); print \$$3}"); echo "Coverage: $$COVERAGE%"; awk -v coverage="$$COVERAGE" "BEGIN { exit !(coverage >= 60) }"'
	@echo "Running the binary checks (start, --help, --version, CLI)..."
	@./tests/run_tests.sh

clean:
	@rm -rf -- "$(BINDIR)" "$(RELDIR)"

help:
	@echo "Targets:"
	@echo "  build    Debug binaries for all platforms to $(BINDIR)/"
	@echo "  test     Lint, vulnerability scan, unit tests, then binary checks"
	@echo "  release  Production binaries, source archive and checksums to $(RELDIR)/"
	@echo "  docker   Build the host-platform image locally (no push)"
	@echo "  clean    Remove $(BINDIR)/ and $(RELDIR)/"
	@echo "  help     This list"
