PLUGIN_ID      := $(shell cat plugin.json | python3 -c "import sys, json; print(json.load(sys.stdin)['id'])")
PLUGIN_VERSION := $(shell cat plugin.json | python3 -c "import sys, json; print(json.load(sys.stdin)['version'])")

BUNDLE_NAME := $(PLUGIN_ID)-$(PLUGIN_VERSION).tar.gz

# Go build flags
GO_BUILD_FLAGS := -ldflags '-s -w'
PLATFORMS := linux-amd64 linux-arm64 darwin-amd64 windows-amd64

.PHONY: all build server webapp bundle clean install deploy test fmt lint check-env

all: check-env bundle

## check-env: Verify required build tools are available
check-env:
	@which go > /dev/null 2>&1 || (echo "ERROR: 'go' is not installed" && exit 1)
	@which node > /dev/null 2>&1 || (echo "ERROR: 'node' is not installed" && exit 1)
	@which npm > /dev/null 2>&1 || (echo "ERROR: 'npm' is not installed" && exit 1)

## server: Build server binaries for all target platforms
server:
	@echo "Building server binaries..."
	@mkdir -p server/dist
	@for platform in $(PLATFORMS); do \
		GOOS=$$(echo $$platform | cut -d'-' -f1); \
		GOARCH=$$(echo $$platform | cut -d'-' -f2); \
		OUTPUT="server/dist/plugin-$$platform"; \
		if [ "$$GOOS" = "windows" ]; then OUTPUT="$$OUTPUT.exe"; fi; \
		echo "  -> $$platform"; \
		CGO_ENABLED=0 GOOS=$$GOOS GOARCH=$$GOARCH go build $(GO_BUILD_FLAGS) -o $$OUTPUT ./server; \
	done
	@echo "Server build complete."

## webapp: Build the webapp bundle
webapp:
	@echo "Building webapp..."
	@cd webapp && npm install && npm run build
	@echo "Webapp build complete."

## bundle: Package the plugin into a distributable .tar.gz
bundle: server webapp
	@echo "Creating plugin bundle: $(BUNDLE_NAME)"
	@rm -rf dist/
	@mkdir -p dist/$(PLUGIN_ID)
	@cp plugin.json dist/$(PLUGIN_ID)/
	@cp -r assets dist/$(PLUGIN_ID)/ 2>/dev/null || true
	@mkdir -p dist/$(PLUGIN_ID)/server/dist
	@cp server/dist/plugin-* dist/$(PLUGIN_ID)/server/dist/
	@mkdir -p dist/$(PLUGIN_ID)/webapp/dist
	@cp webapp/dist/main.js dist/$(PLUGIN_ID)/webapp/dist/ 2>/dev/null || echo "  Warning: webapp/dist/main.js not found, skipping."
	@cd dist && tar -czf ../$(BUNDLE_NAME) $(PLUGIN_ID)
	@rm -rf dist/
	@echo "Bundle created: $(BUNDLE_NAME)"

## install: Install the plugin to a local Mattermost instance via mmctl
## Requires MATTERMOST_URL and MATTERMOST_TOKEN environment variables
install: bundle
	@echo "Installing plugin to Mattermost..."
	@[ -n "$(MATTERMOST_URL)" ] || (echo "ERROR: MATTERMOST_URL is not set" && exit 1)
	@[ -n "$(MATTERMOST_TOKEN)" ] || (echo "ERROR: MATTERMOST_TOKEN is not set" && exit 1)
	mmctl plugin add $(BUNDLE_NAME) \
		--local \
		--redirect-url $(MATTERMOST_URL) \
		--token $(MATTERMOST_TOKEN) || true
	mmctl plugin enable $(PLUGIN_ID) \
		--local \
		--redirect-url $(MATTERMOST_URL) \
		--token $(MATTERMOST_TOKEN)
	@echo "Plugin installed and enabled."

## deploy: Upload bundle via Mattermost REST API (alternative to mmctl)
## Requires MATTERMOST_URL and MATTERMOST_TOKEN environment variables
deploy: bundle
	@echo "Deploying plugin via REST API..."
	@[ -n "$(MATTERMOST_URL)" ] || (echo "ERROR: MATTERMOST_URL is not set" && exit 1)
	@[ -n "$(MATTERMOST_TOKEN)" ] || (echo "ERROR: MATTERMOST_TOKEN is not set" && exit 1)
	curl -s -X POST \
		-H "Authorization: Bearer $(MATTERMOST_TOKEN)" \
		-F "plugin=@$(BUNDLE_NAME)" \
		-F "force=true" \
		$(MATTERMOST_URL)/api/v4/plugins
	@echo ""
	@echo "Deployment complete."

## test: Run Go unit tests
test:
	@echo "Running tests..."
	go test ./server/... -v -count=1 -race -coverprofile=coverage.out
	@echo "Tests complete."

## fmt: Format Go code
fmt:
	@echo "Formatting Go code..."
	gofmt -s -w server/
	@echo "Done."

## lint: Run Go linter
lint:
	@which golangci-lint > /dev/null 2>&1 || (echo "Installing golangci-lint..." && go install github.com/golangci/golangci-lint/cmd/golangci-lint@latest)
	golangci-lint run ./server/...

## clean: Remove build artifacts
clean:
	@echo "Cleaning build artifacts..."
	@rm -rf server/dist dist/ webapp/dist webapp/node_modules
	@rm -f $(BUNDLE_NAME) coverage.out
	@echo "Clean complete."

## help: Show this help message
help:
	@echo "Available targets:"
	@sed -n 's/^## //p' $(MAKEFILE_LIST) | column -t -s ':' | sed -e 's/^/  /'
