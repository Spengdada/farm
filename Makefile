# 构建、测试、发布都在本目录执行。

VERSION ?= 1.0.4
LDFLAGS := -s -w -X main.Version=$(VERSION)
GO ?= go

.PHONY: all build build-linux build-linux-arm64 build-windows test vet fmt release checksums clean

all: build

build:
	$(GO) build -trimpath -ldflags "$(LDFLAGS)" -o bin/farm ./cmd/farm

build-linux:
	CGO_ENABLED=0 GOOS=linux GOARCH=amd64 $(GO) build -trimpath -ldflags "$(LDFLAGS)" -o bin/farm-linux-amd64 ./cmd/farm

build-linux-arm64:
	CGO_ENABLED=0 GOOS=linux GOARCH=arm64 $(GO) build -trimpath -ldflags "$(LDFLAGS)" -o bin/farm-linux-arm64 ./cmd/farm

build-windows:
	CGO_ENABLED=0 GOOS=windows GOARCH=amd64 $(GO) build -trimpath -ldflags "$(LDFLAGS)" -o bin/farm-windows-amd64.exe ./cmd/farm

test:
	$(GO) test ./...

vet:
	$(GO) vet ./...

fmt:
	gofmt -w $$(find . -name '*.go' -not -path './vendor/*')

release: build-linux build-linux-arm64 build-windows checksums

checksums:
	cd bin && sha256sum farm-linux-amd64 farm-linux-arm64 farm-windows-amd64.exe > SHA256SUMS

vuln:
	command -v govulncheck >/dev/null 2>&1 || $(GO) install golang.org/x/vuln/cmd/govulncheck@latest
	govulncheck ./...

clean:
	rm -rf bin dist
