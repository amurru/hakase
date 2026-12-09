# Hakase build pipeline
#
# Two build modes are supported via Go build tags (see internal/web/embed_*.go):
#
#   prod (default, !dev): the frontend assets are embedded into the binary
#       via //go:embed all:dist. The embedded files live in internal/web/dist,
#       which the frontend build mirrors from webui/dist (go:embed cannot
#       follow symlinks, so the mirror is a real directory copy).
#
#   dev:  the frontend is served live from ./webui/dist on disk (os.DirFS),
#       so frontend changes are visible without rebuilding the binary. Use
#       this with the Vite dev server for HMR-backed development.
#
# Targets:
#   build-frontend  Install webui deps, build the SPA, mirror it into
#                   internal/web/dist for embedding.
#   build           Full production build: frontend + Go binary (prod tag).
#   build-arm64     Cross-compile production binary for linux/arm64 (prod tag;
#                   requires the frontend mirror - run after build-frontend/build).
#   release         Same as build, but echoes the stamped version afterwards
#                   (run after tagging; see Release engineering below).
#   dev             Development mode. Runs two processes (see dev-frontend /
#                   dev-backend); this target prints the instructions.
#   dev-frontend    Start the Vite dev server (HMR) for the webui.
#   dev-backend     Build + run the Go web server with the dev tag (serves
#                   webui/dist from disk, API on :8080).
#   test            Run all Go tests.
#   clean           Remove frontend build output and the hakase binaries.
#
# The `web` subcommand (./hakase web) is wired in a later task; until then
# dev-backend falls back to `go run` so the build tags are still exercised.
#
# ---------------------------------------------------------------------------
# Release engineering
#
# Build metadata is injected via -ldflags into internal/cli so that
# `hakase version` reports exactly what was built:
#
#   VERSION  git describe output of the current checkout (latest tag,
#            e.g. "v0.1.0-alpha.1" or "v0.1.0-alpha.1-3-g69e922d");
#            "dev" outside a git repo. Override with `make VERSION=vX.Y.Z`.
#   COMMIT   short SHA of HEAD.
#   DATE     UTC build timestamp.

VERSION ?= $(shell git describe --tags --always --dirty 2>/dev/null || echo dev)
COMMIT  ?= $(shell git rev-parse --short HEAD 2>/dev/null || echo unknown)
DATE    ?= $(shell date -u +%Y-%m-%dT%H:%M:%SZ)
LDFLAGS := -s -w \
	-X amurru/hakase/internal/cli.Version=$(VERSION) \
	-X amurru/hakase/internal/cli.Commit=$(COMMIT) \
	-X amurru/hakase/internal/cli.Date=$(DATE)

.PHONY: build-frontend build build-arm64 release package-deb package-rpm package-linux build-windows dev dev-frontend dev-backend test clean wt

# ---------------------------------------------------------------------------
# Frontend
# ---------------------------------------------------------------------------

# Install deps and produce webui/dist, then mirror it into internal/web/dist
# where embed_prod.go picks it up (//go:embed all:dist, relative to the
# package directory). A fresh mirror is mandatory before any prod build.
build-frontend:
	cd webui && pnpm install && pnpm build
	rm -rf internal/web/dist
	mkdir -p internal/web/dist
	cp -r webui/dist/. internal/web/dist/

# ---------------------------------------------------------------------------
# Production build
# ---------------------------------------------------------------------------

# Full production binary: embedded SPA + Go server. No internet needed beyond
# pnpm install (Go deps come from the module cache). CGO_ENABLED=0 keeps the
# binary fully static so release artifacts run on any distro (AUR -bin pkg).
build: build-frontend
	CGO_ENABLED=0 go build -tags prod -ldflags "$(LDFLAGS)" -o hakase ./cmd/hakase/

# Cross-compiles the production binary for linux/arm64 (static, pure Go).
# Depends on build-frontend so a standalone `make build-arm64` works on a
# fresh clone (go:embed gotcha - see above); in the release workflow `make
# build` already built the frontend, so this rebuilds the SPA a second time.
build-arm64: build-frontend
	GOOS=linux GOARCH=arm64 CGO_ENABLED=0 go build -tags prod -ldflags "$(LDFLAGS)" -o hakase-arm64 ./cmd/hakase/

# Convenience wrapper around `build`: stamps nothing extra, just surfaces the
# version that went into the binary so release builds can be eyeballed.
release: build
	@echo "built hakase $(VERSION) ($(COMMIT), $(DATE))"

# ---------------------------------------------------------------------------
# Linux packages (deb/rpm) via nfpm
# ---------------------------------------------------------------------------

# Requires nfpm on PATH: https://nfpm.goreleaser.com/install/
# Version derivation (strip 'v', '-alpha' -> '~alpha') lives in
# packaging/build-packages.sh; see that file for details.
package-deb: build
	./packaging/build-packages.sh deb

package-rpm: build
	./packaging/build-packages.sh rpm

package-linux: build
	./packaging/build-packages.sh deb rpm

# ---------------------------------------------------------------------------
# Windows cross-compile (native port, v1 unsigned)
# ---------------------------------------------------------------------------

# Cross-compiles the production binary for windows/amd64 (CGO_ENABLED=0 stays;
# all deps are pure Go) and assembles the unsigned release zip
# dist/hakase-<version>-windows-amd64.zip with SHA256SUMS.txt. The frontend
# mirror is built first (go:embed gotcha - see build-frontend).
build-windows: build-frontend
	GOOS=windows GOARCH=amd64 CGO_ENABLED=0 go build -tags prod -ldflags "$(LDFLAGS)" -o hakase.exe ./cmd/hakase/
	bash packaging/build-windows-zip.sh "$(VERSION)"

# ---------------------------------------------------------------------------
# Development
# ---------------------------------------------------------------------------

# Development runs two long-lived processes in separate terminals:
#   Terminal 1: make dev-frontend   (Vite dev server, HMR, port 5173)
#   Terminal 2: make dev-backend    (Go server, dev tag, port 8080)
# Vite proxies /api to the Go server (see webui/vite.config.ts), so open
# http://localhost:5173 in the browser.
dev:
	@echo "Development mode runs two processes in separate terminals:"
	@echo "  Terminal 1: make dev-frontend"
	@echo "  Terminal 2: make dev-backend"
	@echo ""
	@echo "Then open http://localhost:5173 (Vite proxies /api -> :8080)."
	@echo "The backend serves webui/dist from disk (dev tag, no embedded assets)."

# Vite dev server with hot module replacement.
dev-frontend:
	cd webui && pnpm install && pnpm dev

# Go web server with the dev build tag: serves webui/dist live from disk.
# `web` subcommand lands in a later task; `go run` keeps the tags exercised.
dev-backend:
	go run -tags dev ./cmd/hakase/ web

# ---------------------------------------------------------------------------
# Quality
# ---------------------------------------------------------------------------

test:
	go test ./...

# ---------------------------------------------------------------------------
# Agent worktrees
# ---------------------------------------------------------------------------

# One isolated worktree per agent issue, on the ai/<tool>/<issue>-<slug>
# branch from origin/main (see AGENTS.md for the branch and overlap rules).
#   make wt ISSUE=198 TOOL=subq SLUG=make-wt
# Refuses an existing path or branch rather than forcing over it; clean up
# after merge with `git worktree remove ../hakase-wt/<issue>`.
wt:
ifndef ISSUE
	$(error Usage: make wt ISSUE=<issue> TOOL=<tool> [SLUG=<slug>])
endif
ifndef TOOL
	$(error Usage: make wt ISSUE=<issue> TOOL=<tool> [SLUG=<slug>])
endif
	@test ! -e ../hakase-wt/$(ISSUE) || { echo "worktree path already exists: ../hakase-wt/$(ISSUE)"; exit 1; }
	git fetch origin
	git worktree add ../hakase-wt/$(ISSUE) -b ai/$(TOOL)/$(ISSUE)-$(if $(SLUG),$(SLUG),work) origin/main
	@echo "worktree ready: ../hakase-wt/$(ISSUE)"
	@echo "cleanup after merge: git worktree remove ../hakase-wt/$(ISSUE)"

# ---------------------------------------------------------------------------
# Cleanup
# ---------------------------------------------------------------------------

clean:
	rm -rf webui/dist internal/web/dist hakase hakase-arm64 dist/
