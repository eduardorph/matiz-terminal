# Builds matiz-core. `make` builds for this machine into ../bin/;
# `make dist` cross-compiles every supported platform into dist/.
GO ?= go
LDFLAGS = -s -w

.PHONY: build test dist clean
build:
	$(GO) build -trimpath -ldflags '$(LDFLAGS)' -o ../bin/matiz-core ./cmd/matiz-core

test:
	$(GO) test ./...

dist:
	GOOS=linux   GOARCH=amd64 $(GO) build -trimpath -ldflags '$(LDFLAGS)' -o dist/linux-amd64/matiz-core ./cmd/matiz-core
	GOOS=linux   GOARCH=arm64 $(GO) build -trimpath -ldflags '$(LDFLAGS)' -o dist/linux-arm64/matiz-core ./cmd/matiz-core
	GOOS=darwin  GOARCH=amd64 $(GO) build -trimpath -ldflags '$(LDFLAGS)' -o dist/darwin-amd64/matiz-core ./cmd/matiz-core
	GOOS=darwin  GOARCH=arm64 $(GO) build -trimpath -ldflags '$(LDFLAGS)' -o dist/darwin-arm64/matiz-core ./cmd/matiz-core
	GOOS=windows GOARCH=amd64 $(GO) build -trimpath -ldflags '$(LDFLAGS)' -o dist/windows-amd64/matiz-core.exe ./cmd/matiz-core
	GOOS=windows GOARCH=arm64 $(GO) build -trimpath -ldflags '$(LDFLAGS)' -o dist/windows-arm64/matiz-core.exe ./cmd/matiz-core

clean:
	rm -rf dist ../bin/matiz-core
