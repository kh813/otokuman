VERSION ?= v0.1.0-dev
COMMIT  ?= $(shell git rev-parse --short HEAD 2>/dev/null || echo "dev")
BUILD_TIME ?= $(shell date -u +"%Y-%m-%dT%H:%M:%SZ")
UPDATE_REPO ?= kh813/otokuman
UPDATE_PUBKEY ?=

LDFLAGS := -s -w \
	-X otokuman/internal/version.Version=$(VERSION) \
	-X otokuman/internal/version.Commit=$(COMMIT) \
	-X otokuman/internal/version.BuildTime=$(BUILD_TIME) \
	-X otokuman/internal/version.UpdateRepo=$(UPDATE_REPO) \
	-X otokuman/internal/version.UpdatePubKey=$(UPDATE_PUBKEY)

.PHONY: all build cross-build test test-race lint verify clean

all: build

build:
	mkdir -p bin
	CGO_ENABLED=0 go build -ldflags "$(LDFLAGS)" -o bin/otokuman ./cmd/otokuman
	CGO_ENABLED=0 go build -ldflags "$(LDFLAGS)" -o bin/updater ./cmd/updater

cross-build:
	mkdir -p dist
	CGO_ENABLED=0 GOOS=windows GOARCH=amd64 go build -ldflags "$(LDFLAGS)" -o dist/otokuman-win-x64.exe ./cmd/otokuman
	CGO_ENABLED=0 GOOS=windows GOARCH=amd64 go build -ldflags "$(LDFLAGS)" -o dist/updater-win-x64.exe ./cmd/updater
	CGO_ENABLED=0 GOOS=windows GOARCH=amd64 go build -ldflags "$(LDFLAGS) -H=windowsgui" -o dist/otokuman-tray-win-x64.exe ./cmd/otokuman-tray
	CGO_ENABLED=0 GOOS=darwin  GOARCH=arm64 go build -ldflags "$(LDFLAGS)" -o dist/otokuman-mac-arm64 ./cmd/otokuman
	CGO_ENABLED=0 GOOS=darwin  GOARCH=arm64 go build -ldflags "$(LDFLAGS)" -o dist/updater-mac-arm64 ./cmd/updater
	CGO_ENABLED=0 GOOS=linux   GOARCH=amd64 go build -ldflags "$(LDFLAGS)" -o dist/otokuman-linux-x64 ./cmd/otokuman
	CGO_ENABLED=0 GOOS=linux   GOARCH=amd64 go build -ldflags "$(LDFLAGS)" -o dist/updater-linux-x64 ./cmd/updater

lint:
	@echo "==> gofmt check"
	@unformatted=$$(gofmt -l .); if [ -n "$$unformatted" ]; then echo "Unformatted files:"; echo "$$unformatted"; exit 1; fi
	@echo "==> go vet"
	go vet ./...
	@echo "==> staticcheck"
	@if command -v staticcheck >/dev/null 2>&1; then staticcheck ./...; else echo "staticcheck not installed (skip)"; fi
	@echo "==> govulncheck"
	@if command -v govulncheck >/dev/null 2>&1; then govulncheck ./...; else echo "govulncheck not installed (skip)"; fi
	@echo "==> gitleaks"
	@if command -v gitleaks >/dev/null 2>&1; then gitleaks detect --no-git --source .; else echo "gitleaks not installed (skip)"; fi

test:
	go test -count=1 ./...

test-race:
	go test -race -count=1 ./...

verify: lint test-race cross-build
	@echo "==> Checking built native binary version & selftest"
	CGO_ENABLED=0 go build -ldflags "$(LDFLAGS)" -o bin/otokuman ./cmd/otokuman
	./bin/otokuman version
	./bin/otokuman selftest
	@echo "==> make verify: ALL CHECKS PASSED!"

clean:
	rm -rf bin dist
