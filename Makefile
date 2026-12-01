VERSION ?= 0.1.0
# The GitHub release tag the packages are published under. Usually VERSION;
# CI sets it separately when the tag has a prefix.
RELEASE_TAG ?= $(VERSION)
# Release public keys compiled into the agent (docs/architecture.md 5):
# comma-separated base64, from `mbpack keygen`. Empty is a dev build, which
# accepts only release keys listed in the board's trust.json. CI passes the
# repository variable MB_RELEASE_PUBLIC_KEYS.
RELEASE_KEYS ?=
# Must match the module path in go.mod exactly, case included: the linker
# silently ignores -X for a symbol it cannot resolve, so a wrong-case path
# here ships a binary that reports "dev" forever (or trusts no release key).
PKG     := github.com/LensBridge/agent
LDFLAGS := -s -w -X $(PKG)/internal/version.Version=$(VERSION) \
           -X $(PKG)/internal/core/trust.BuiltinReleaseKeys=$(RELEASE_KEYS)
# Where the release channel points boards at (docs/architecture.md 9.4).
RELEASE_DOWNLOAD := https://github.com/LensBridge/agent/releases/download/$(RELEASE_TAG)

.PHONY: build build-arm64 build-amd64 tidy test clean \
        mbpush mbpush-windows mbpush-macos mbpush-linux mbpush-host \
        mbpack package-mbu package-mbu-amd64 \
        dev-keygen dev-version dev-package dev-push dev-trust dev-bootstrap

build:
	CGO_ENABLED=0 go build -trimpath -ldflags "$(LDFLAGS)" -o build/musallahboard-agent ./cmd/agent

build-arm64:
	CGO_ENABLED=0 GOOS=linux GOARCH=arm64 \
		go build -trimpath -ldflags "$(LDFLAGS)" -o build/musallahboard-agent-arm64 ./cmd/agent

build-amd64:
	CGO_ENABLED=0 GOOS=linux GOARCH=amd64 \
		go build -trimpath -ldflags "$(LDFLAGS)" -o build/musallahboard-agent-amd64 ./cmd/agent

# mbpush: the laptop tool for the service port (docs/architecture.md 9.5).
# Pure Go (it only shells out to the system ssh for --ssh), so a plain
# cross-compile is enough.
mbpush: mbpush-windows mbpush-macos mbpush-linux

mbpush-windows:
	CGO_ENABLED=0 GOOS=windows GOARCH=amd64 \
		go build -trimpath -ldflags "$(LDFLAGS)" -o build/mbpush-windows-amd64.exe ./cmd/mbpush

mbpush-macos:
	CGO_ENABLED=0 GOOS=darwin GOARCH=arm64 \
		go build -trimpath -ldflags "$(LDFLAGS)" -o build/mbpush-darwin-arm64 ./cmd/mbpush

mbpush-linux:
	CGO_ENABLED=0 GOOS=linux GOARCH=amd64 \
		go build -trimpath -ldflags "$(LDFLAGS)" -o build/mbpush-linux-amd64 ./cmd/mbpush

# This machine's own mbpush, for the dev-push target.
mbpush-host:
	CGO_ENABLED=0 go build -trimpath -ldflags "$(LDFLAGS)" -o build/mbpush ./cmd/mbpush

# mbpack: builds, signs, verifies and inspects .mbu packages (section 4.4).
# Host build: it runs where the packages are made, not on a board. `verify`
# also trusts the RELEASE_KEYS compiled in here.
mbpack:
	CGO_ENABLED=0 go build -trimpath -ldflags "$(LDFLAGS)" -o build/mbpack ./cmd/mbpack

# Signed agent packages plus the channel file boards poll (sections 4 and
# 9.4). The signing seed comes from the environment, never the command line:
#   MB_RELEASE_SIGNING_KEY=<base64 seed> make package-mbu VERSION=0.3.0 RELEASE_KEYS=<b64>
# $(1) is the architecture.
define agent_mbu
	@test -n "$$MB_RELEASE_SIGNING_KEY" || { echo "MB_RELEASE_SIGNING_KEY is not set (base64 Ed25519 seed from mbpack keygen)"; exit 1; }
	build/mbpack agent --version $(VERSION) --arch $(1) --key-env MB_RELEASE_SIGNING_KEY \
	    build/musallahboard-agent-$(1) -o build/musallahboard-agent-$(VERSION)-$(1).mbu
	@f=build/musallahboard-agent-$(VERSION)-$(1).mbu; \
	 sha=$$(sha256sum "$$f" | cut -d' ' -f1); \
	 bytes=$$(wc -c < "$$f" | tr -d ' '); \
	 printf '{"version":"%s","url":"%s","sha256":"%s","bytes":%s}\n' \
	     "$(VERSION)" "$(RELEASE_DOWNLOAD)/musallahboard-agent-$(VERSION)-$(1).mbu" "$$sha" "$$bytes" \
	     > build/agent-channel-$(1).json; \
	 echo "Wrote $$f and build/agent-channel-$(1).json"
endef

package-mbu: build-arm64 mbpack
	$(call agent_mbu,arm64)

package-mbu-amd64: build-amd64 mbpack
	$(call agent_mbu,amd64)

# ── Development builds (README.md, "Development builds") ─────────────────────
# Agent packages for test boards, built from whatever is checked out and never
# published. They are signed with a dev key that only boards you ran
# `make dev-trust` on accept, and versioned <next patch>-dev.<UTC time>, so
# every build installs over the one before and the real release of that
# version replaces them all.
#
#   make dev-keygen                        once: create the dev key
#   make dev-bootstrap BOARD=admin@pi      once per board (see the README)
#   make dev-push BOARD=admin@pi           build, sign and install over SSH
#   make dev-push                          the same over the service port
#   make dev-package                       just build/dev/*.mbu, for a USB stick
#
# MB_DEV_SIGNING_KEY (a base64 seed in the environment, as in CI) is used
# instead of DEV_KEY when it is set.
MB_CONFIG_DIR     ?= $(HOME)/.config/musallahboard
DEV_KEY           ?= $(MB_CONFIG_DIR)/dev-signing.key
DEV_ARCH          ?= arm64
# The production release public keys, compiled into dev agents too, so a test
# board still takes the real releases (RELEASE_KEYS, if set, wins).
RELEASE_KEYS_FILE ?= $(MB_CONFIG_DIR)/release-keys
BOARD             ?=

# Worked out once per run (:=), so every target in it agrees on the name. The
# base is one patch above the highest release tag, wherever it is (run
# `git fetch --tags` first), so a dev build sorts above every release so far.
ifneq ($(filter dev-%,$(MAKECMDGOALS)),)
ifndef DEV_VERSION
DEV_BASE    := $(shell git tag -l | sed -n -E 's/^v?([0-9]+)\.([0-9]+)\.([0-9]+)$$/\1 \2 \3/p' | sort -k1,1n -k2,2n -k3,3n | tail -n 1 | awk '{printf "%d.%d.%d", $$1, $$2, $$3+1}')
DEV_VERSION := $(or $(DEV_BASE),0.0.1)-dev.$(shell date -u +%Y%m%d%H%M%S)
endif
endif
DEV_MBU := build/dev/musallahboard-agent-$(DEV_VERSION)-$(DEV_ARCH).mbu

# The mbpack flag that names the dev key.
define dev_key_flag
$$(if [ -n "$$MB_DEV_SIGNING_KEY" ]; then echo "--key-env MB_DEV_SIGNING_KEY"; \
   elif [ -f "$(DEV_KEY)" ]; then echo "--key-file $(DEV_KEY)"; \
   else echo "no dev key at $(DEV_KEY) (run make dev-keygen, or set MB_DEV_SIGNING_KEY)" >&2; echo "--missing-dev-key"; fi)
endef

dev-keygen: mbpack
	build/mbpack keygen --out "$(DEV_KEY)"
	@echo
	@echo "Next: make dev-bootstrap BOARD=<admin>@<board> for each test board."
	@echo "For dev builds in CI, put the seed in the repository secret MB_DEV_SIGNING_KEY."

dev-version:
	@echo $(DEV_VERSION)

dev-package: mbpack
	@keys="$(RELEASE_KEYS)"; \
	 [ -n "$$keys" ] || keys="$$(tr -d ' \n' < "$(RELEASE_KEYS_FILE)" 2>/dev/null)"; \
	 if [ -z "$$keys" ]; then \
	     echo "No release public keys: set RELEASE_KEYS or put them (comma-separated base64) in $(RELEASE_KEYS_FILE)."; \
	     echo "They are the repository variable MB_RELEASE_PUBLIC_KEYS (or see 'trust show' on a board)."; \
	     echo "Without them the dev agent would refuse every real release, and the board would stay on dev builds."; \
	     exit 1; \
	 fi; \
	 $(MAKE) --no-print-directory build-$(DEV_ARCH) VERSION=$(DEV_VERSION) RELEASE_KEYS="$$keys"
	@mkdir -p build/dev
	@echo "Signing with the dev key:"
	@build/mbpack agent --version $(DEV_VERSION) --arch $(DEV_ARCH) $(dev_key_flag) \
	    build/musallahboard-agent-$(DEV_ARCH) -o $(DEV_MBU)
	@build/mbpack verify --release-key "$$(build/mbpack pubkey $(dev_key_flag))" $(DEV_MBU)

dev-push: dev-package mbpush-host
	build/mbpush $(if $(BOARD),--ssh $(BOARD)) $(DEV_MBU)

dev-trust: mbpack
	@test -n "$(BOARD)" || { echo "usage: make dev-trust BOARD=<admin>@<board>"; exit 1; }
	@echo "Trusting the dev key on $(BOARD):"
	@ssh $(BOARD) sudo -n musallahboard-agent trust add release "$$(build/mbpack pubkey $(dev_key_flag))"

# Once per board: a board whose agent predates X.Y.Z-dev.N versions refuses
# them as packages, so the first dev agent is copied over SSH and installed
# the way setup.sh installs one. From then on, dev-push.
dev-bootstrap: dev-trust dev-package
	scp -q build/musallahboard-agent-$(DEV_ARCH) $(BOARD):musallahboard-agent.dev
	ssh $(BOARD) 'set -e; \
	    sudo -n install -o root -g root -m 0755 musallahboard-agent.dev /usr/bin/musallahboard-agent; \
	    rm -f musallahboard-agent.dev; \
	    sudo -n musallahboard-agent install-system; \
	    sudo -n systemctl restart musallahboard-agent; \
	    musallahboard-agent version'

tidy:
	go mod tidy

test:
	go test ./...

clean:
	rm -rf build/
