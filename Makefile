VERSION ?= $(shell git describe --tags --always --dirty 2>/dev/null || echo "dev")

build:
	go build -ldflags "-X main.Version=$(VERSION)" -o menshen .


test:
	go test -v ./internal/...

test-js:
	node --test internal/web/tests/*.test.js

test-e2e:
	bash e2e/run.sh

fmt:
	gofmt -w $$(git ls-files '*.go')

fmt-check:
	@if [ -n "$$(git status --porcelain -s)" ]; then \
		echo "Working directory is not clean. Please commit or stash changes before running fmt-check."; \
		exit 1; \
	fi
	@$(MAKE) fmt
	@if [ -z "$$(git status --porcelain)" ]; then \
		echo "All files are formatted correctly."; \
	else \
		echo "The following files were not formatted. Please run 'make fmt' and commit the changes:"; \
		git status --porcelain; \
		exit 1; \
	fi

vet:
	go vet ./...

run:
	go run main.go -config docs/configs/config.toml

docs:
	mdbook build docs

docs-serve:
	mdbook serve docs --open

# Recursively convert PNGs under DIR to WebP (originals kept): make webp DIR=docs
DIR ?= docs
webp:
	find $(DIR) -type f -iname '*.png' -exec mogrify -format webp -define webp:method=6 -quality 85 {} +


check: fmt-check vet test

.PHONY: build test test-js test-e2e fmt fmt-check vet check run docs docs-serve webp
