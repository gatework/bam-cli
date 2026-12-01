include standard.mk

CHECK_EXTRA := verify build

.PHONY: verify build
verify:
	$(GO) mod verify

build:
	mkdir -p bin
	CGO_ENABLED=0 $(GO) build -trimpath -o bin/bam ./cmd/bam
