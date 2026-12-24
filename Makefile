VERSION ?= dev
PLATFORMS = linux-amd64 linux-arm64 darwin-arm64 darwin-amd64

.PHONY: build test dist

build:
	go build -o build/kite ./cmd/kite

test:
	go vet ./...
	go test -race ./...

# One zip per platform, each holding the single file `kite`: make dist VERSION=0.2.0
dist: $(PLATFORMS:%=dist-%)

dist-%:
	GOOS=$(word 1,$(subst -, ,$*)) GOARCH=$(word 2,$(subst -, ,$*)) CGO_ENABLED=0 \
	  go build -trimpath -ldflags "-s -w -X main.version=$(VERSION)" -o build/dist/$*/kite ./cmd/kite
	zip -qj build/dist/kite-$(VERSION)-$*.zip build/dist/$*/kite
