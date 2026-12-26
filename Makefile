GO ?= go
NSH ?= nsh
TAP_FLAGS ?=

export GO NSH VERSION SIGN_IDENTITY SKIP_TESTS

.PHONY: build test check app package release release-core verify-core dev
build:
	cd core && CGO_ENABLED=0 $(GO) build -o ../bin/verge-tapd ./cmd/verge-tapd

test:
	cd core && $(GO) test ./...

check:
	cd app && "$(NSH)" check && "$(NSH)" build

app:
	cd app && "$(NSH)" dev

package:
	cd app && "$(NSH)" package --target macos --sign -

release-core:
	python3 -B scripts/release_core.py build

verify-core:
	python3 -B scripts/release_core.py verify

release:
	./scripts/release.sh

dev: build
	@set -eu; \
	./bin/verge-tapd $(TAP_FLAGS) & daemon=$$!; \
	cleanup() { kill -TERM "$$daemon" 2>/dev/null || true; wait "$$daemon" 2>/dev/null || true; }; \
	trap cleanup EXIT; trap 'exit 130' INT; trap 'exit 143' TERM; \
	cd app && "$(NSH)" dev
