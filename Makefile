VERSION ?= dev
PKG := github.com/alekzonder/onedeploy
LDFLAGS := -s -w -X $(PKG)/internal/version.Version=$(VERSION)
MODULES := $(patsubst cmd/onedeploy-%,%,$(wildcard cmd/onedeploy-*))
PLATFORMS ?= linux/amd64 linux/arm64 darwin/amd64 darwin/arm64
GOLANGCI_VERSION := v2.15.0
GOLANGCI := $(CURDIR)/bin/golangci-lint

export CGO_ENABLED ?= 0

.PHONY: help build test fmt fmt-check vet lint check release-assets e2e demo docs-build docs clean

help: ## Show this help
	@grep -E '^[a-z0-9-]+:.*## ' $(MAKEFILE_LIST) | awk -F':.*## ' '{printf "  %-16s %s\n", $$1, $$2}'

build: ## Build onedeploy and bundled modules into dist/
	go build -ldflags '$(LDFLAGS)' -o dist/onedeploy ./cmd/onedeploy
	@for m in $(MODULES); do \
		echo "go build onedeploy-$$m"; \
		go build -ldflags '$(LDFLAGS)' -o dist/modules/onedeploy-$$m ./cmd/onedeploy-$$m || exit 1; \
	done

test: ## Run tests with the race detector
	CGO_ENABLED=1 go test -race ./...

fmt: ## Format the code
	gofmt -w .

fmt-check: ## Fail if any file is not gofmt-formatted
	@out=$$(gofmt -l .); if [ -n "$$out" ]; then echo "not formatted:"; echo "$$out"; exit 1; fi

vet: ## Run go vet (also on the e2e tests, which it compiles but does not run)
	go vet ./...
	go vet -tags e2e ./cmd/onedeploy-docker/

$(GOLANGCI):
	GOBIN=$(CURDIR)/bin CGO_ENABLED=1 go install github.com/golangci/golangci-lint/v2/cmd/golangci-lint@$(GOLANGCI_VERSION)

lint: $(GOLANGCI) ## Run golangci-lint (includes cyclomatic complexity <= 25)
	$(GOLANGCI) run ./...

check: fmt-check vet lint test ## Run every check; must pass before finishing work

release-assets: ## Cross-build release assets and checksums into dist/release/
	@rm -rf dist/release && mkdir -p dist/release
	@for p in $(PLATFORMS); do \
		os=$${p%/*}; arch=$${p#*/}; \
		echo "build $$os/$$arch"; \
		GOOS=$$os GOARCH=$$arch go build -ldflags '$(LDFLAGS)' -o dist/release/onedeploy_$${os}_$${arch} ./cmd/onedeploy || exit 1; \
		for m in $(MODULES); do \
			GOOS=$$os GOARCH=$$arch go build -ldflags '$(LDFLAGS)' -o dist/release/onedeploy-$${m}_$${os}_$${arch} ./cmd/onedeploy-$$m || exit 1; \
		done; \
	done
	@cd dist/release && sha256sum onedeploy* > checksums.txt

e2e: ## Rollout test on a real docker: TestE2ERollout (/rolling, /unhealthy), TestE2EResume, TestE2ERecreate, TestE2EPorts, TestE2ECrashLoop, TestE2ESlots
	go test -tags e2e -count=1 ./cmd/onedeploy-docker/ -run E2E -v

demo: ## A master, an agent and the docker module on the local docker (objects onedeploy-demo* only)
	@if command -v shellcheck >/dev/null; then shellcheck scripts/local-demo.sh; else echo "shellcheck not found: not checked"; fi
	scripts/local-demo.sh

docs-build: ## Check links and build the documentation site into docs/dist/
	scripts/docs-check-links-test.sh
	scripts/docs-check-links.sh
	@if [ ! -d docs/node_modules ]; then cd docs && npm ci; fi
	cd docs && npm run doctor && npm run build

docs: ## Build the documentation site and publish it to branch docs
	scripts/publish-docs.sh

clean: ## Remove build output
	rm -rf dist
