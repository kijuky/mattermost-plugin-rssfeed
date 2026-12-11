GO ?= $(shell command -v go 2> /dev/null)
GO_TEST_FLAGS ?= -race
GO_BUILD_FLAGS ?= -trimpath

ifeq ($(GO),)
$(error go is not available: see https://go.dev/doc/install)
endif

# Read the plugin ID and version from plugin.json
$(shell cd build/manifest && $(GO) build -o ../bin/manifest)
PLUGIN_ID := $(shell build/bin/manifest id)
PLUGIN_VERSION := $(shell build/bin/manifest version)
BUNDLE_NAME := $(PLUGIN_ID)-$(PLUGIN_VERSION).tar.gz

## Checks the code style, runs the tests and builds the plugin
.PHONY: all
all: check-style test dist

## Writes the plugin ID and version from plugin.json into server/manifest.go
.PHONY: apply
apply:
	build/bin/manifest apply

## Runs gofmt and go vet
.PHONY: check-style
check-style:
	@files=$$(gofmt -l server build); if [ -n "$$files" ]; then echo "$$files"; echo "Run gofmt -w on the files above"; exit 1; fi
	$(GO) vet ./...

## Runs the tests
.PHONY: test
test:
	$(GO) test $(GO_TEST_FLAGS) ./...

## Builds the server for the platforms in server.executables of plugin.json
.PHONY: server
server: apply
	mkdir -p server/dist
	cd server && CGO_ENABLED=0 GOOS=linux GOARCH=amd64 $(GO) build $(GO_BUILD_FLAGS) -o dist/plugin-linux-amd64
	cd server && CGO_ENABLED=0 GOOS=freebsd GOARCH=amd64 $(GO) build $(GO_BUILD_FLAGS) -o dist/plugin-freebsd-amd64
	cd server && CGO_ENABLED=0 GOOS=darwin GOARCH=amd64 $(GO) build $(GO_BUILD_FLAGS) -o dist/plugin-darwin-amd64
	cd server && CGO_ENABLED=0 GOOS=windows GOARCH=amd64 $(GO) build $(GO_BUILD_FLAGS) -o dist/plugin-windows-amd64.exe

## Builds the plugin bundle to upload to Mattermost
.PHONY: dist
dist: server
	rm -rf dist
	mkdir -p dist/$(PLUGIN_ID)/server
	cp plugin.json dist/$(PLUGIN_ID)/
	cp -r assets dist/$(PLUGIN_ID)/
	cp -r server/dist dist/$(PLUGIN_ID)/server/
	cd dist && tar -czf $(BUNDLE_NAME) $(PLUGIN_ID)
	@echo plugin built at: dist/$(BUNDLE_NAME)

## Removes the build output
.PHONY: clean
clean:
	rm -rf dist server/dist build/bin

## Shows this help
.PHONY: help
help:
	@awk '/^## /{desc=substr($$0, 4); next} /^[a-z-]+:/{if (desc) printf "%-12s %s\n", substr($$1, 1, length($$1)-1), desc; desc=""}' Makefile
