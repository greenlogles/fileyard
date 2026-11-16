VERSION ?= dev
COMMIT  ?= $(shell git rev-parse --short HEAD 2>/dev/null || echo unknown)
LDFLAGS := -s -w -X main.version=$(VERSION) -X main.commit=$(COMMIT)
PLATFORMS := linux/amd64 linux/arm64 darwin/amd64 darwin/arm64 windows/amd64

# The desktop client's targets, and deliberately not a copy of PLATFORMS above.
# darwin is missing because the tray needs cgo there, so it cannot be
# cross-compiled from a Linux runner and needs a macOS machine of its own.
CLIENT_PLATFORMS := linux/amd64 linux/arm64 windows/amd64 windows/arm64

# The settings window is Fyne, which needs cgo, so a client target builds with
# cgo when it has a C compiler here and without it otherwise. Without cgo the
# client is complete but opens its settings in the browser. The defaults suit
# an amd64 Linux runner with mingw-w64 and the X11/OpenGL headers installed
# (see the CI clients job); the arm64 targets have no default and build
# without cgo. Override any of them, e.g. CLIENT_CC_windows_arm64=...
# A target that names a compiler which is missing fails rather than quietly
# shipping a build without its settings window.
CLIENT_CC_linux_amd64   ?= gcc
CLIENT_CC_windows_amd64 ?= x86_64-w64-mingw32-gcc
CLIENT_CC_linux_arm64   ?=
CLIENT_CC_windows_arm64 ?=
export CLIENT_CC_linux_amd64 CLIENT_CC_windows_amd64 CLIENT_CC_linux_arm64 CLIENT_CC_windows_arm64

.PHONY: help web build run test tidy fmt vet clean release release-clients docker

help:
	@grep -E '^[a-z-]+:.*?## ' $(MAKEFILE_LIST) | awk 'BEGIN{FS=":.*?## "}{printf "  %-12s %s\n", $$1, $$2}'

web: ## build the React UI into the embed directory
	cd web && npm install && npm run build
	# The Go binary embeds internal/webui/dist; vite writes web/dist.
	rm -rf internal/webui/dist
	cp -r web/dist internal/webui/dist

build: web ## build the local binary with the UI embedded
	CGO_ENABLED=0 go build -trimpath -ldflags="$(LDFLAGS)" -o bin/fileyard ./cmd/fileyard

run: ## run against ./data without embedding a production UI build
	go run ./cmd/fileyard --data ./data

test: ## run the Go test suite
	go test ./... -count=1

tidy: ## sync go.mod/go.sum
	go mod tidy

fmt: ## gofmt the tree
	gofmt -w $(shell find . -name '*.go' -not -path './web/*')

vet: ## go vet
	go vet ./...

clean: ## remove build output
	rm -rf bin dist web/dist internal/webui/dist

release: web ## cross-compile static binaries for all platforms into dist/
	@mkdir -p dist
	@for p in $(PLATFORMS); do \
		os=$${p%/*}; arch=$${p#*/}; ext=""; \
		[ "$$os" = "windows" ] && ext=".exe"; \
		echo "  building dist/fileyard-$$os-$$arch$$ext"; \
		CGO_ENABLED=0 GOOS=$$os GOARCH=$$arch go build -trimpath \
			-ldflags="$(LDFLAGS)" -o dist/fileyard-$$os-$$arch$$ext ./cmd/fileyard || exit 1; \
	done
	@echo "done:" && ls -lh dist/

# -H windowsgui on Windows, so launching it does not open a console window
# behind the tray icon. That also removes stderr entirely, which is why the
# client logs to a file and opens its native settings window itself on a first run --
# with no console, a printed address reaches nobody.
release-clients: ## cross-compile the desktop sync client into dist/
	@mkdir -p dist
	@for p in $(CLIENT_PLATFORMS); do \
		os=$${p%/*}; arch=$${p#*/}; ext=""; \
		[ "$$os" = "windows" ] && ext=".exe"; \
		flags="$(LDFLAGS)"; \
		if [ "$$os" = "windows" ]; then flags="$$flags -H windowsgui"; fi; \
		cc=$$(printenv CLIENT_CC_$${os}_$${arch}); cgo=0; \
		if [ -n "$$cc" ]; then cgo=1; \
			command -v "$$cc" >/dev/null || { echo "$$cc not found: install it or set CLIENT_CC_$${os}_$${arch}="; exit 1; }; \
		fi; \
		echo "  building dist/fileyard-sync-$$os-$$arch$$ext (cgo=$$cgo)"; \
		( cd clients && CGO_ENABLED=$$cgo CC="$$cc" GOOS=$$os GOARCH=$$arch go build -trimpath \
			-ldflags="$$flags" -o ../dist/fileyard-sync-$$os-$$arch$$ext ./cmd/fileyard-sync ) || exit 1; \
	done
	@# The cgo build links libGL, X11 and Wayland, and a headless server has
	@# none of them, so the daemon could not even start there. Same client,
	@# settings in the browser, no system libraries.
	@echo "  building dist/fileyard-sync-linux-amd64-headless (cgo=0)"
	@cd clients && CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -trimpath \
		-ldflags="$(LDFLAGS)" -o ../dist/fileyard-sync-linux-amd64-headless ./cmd/fileyard-sync
	@echo "done:" && ls -lh dist/fileyard-sync-*
	@for p in $(PLATFORMS); do \
		os=$${p%/*}; arch=$${p#*/}; ext=""; \
		[ "$$os" = "windows" ] && ext=".exe"; \
		echo "  building dist/fileyard-cli-$$os-$$arch$$ext"; \
		( cd clients && CGO_ENABLED=0 GOOS=$$os GOARCH=$$arch go build -trimpath \
			-ldflags="$(LDFLAGS)" -o ../dist/fileyard-cli-$$os-$$arch$$ext ./cmd/fileyard-cli ) || exit 1; \
	done

docker: ## build the runtime image
	docker build --build-arg VERSION=$(VERSION) --build-arg COMMIT=$(COMMIT) -t fileyard:$(VERSION) .
