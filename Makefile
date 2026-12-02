BINARY  := videohub-control
VERSION ?= $(shell git describe --tags --always --dirty 2>/dev/null || echo dev)
LDFLAGS := -s -w -X main.version=$(VERSION)
IMAGE   ?= ghcr.io/endreszabo/$(BINARY)
# Target platform(s) of the image. The Go build runs natively on the build
# host and cross-compiles, so no emulation is needed. docker-push accepts a
# list, e.g. PLATFORM=linux/amd64,linux/arm64.
PLATFORM ?= linux/amd64

.PHONY: build test race vet test-broker docker docker-push run check-config clean

build:
	CGO_ENABLED=0 go build -trimpath -ldflags "$(LDFLAGS)" -o $(BINARY) ./cmd/$(BINARY)

test:
	go test ./...

race:
	go test -race ./...

vet:
	go vet ./...

# Integration test against a real broker, e.g. make test-broker BROKER=tcp://[::1]:1883
test-broker:
	VHC_TEST_BROKER=$(BROKER) go test -count=1 -run "Broker|EndToEnd" -v ./internal/mqtt ./cmd/videohub-control

# Build into the local image store (one platform only).
docker:
	docker buildx build --platform $(PLATFORM) --build-arg VERSION=$(VERSION) -t $(IMAGE):$(VERSION) --load .

# Build and push to the registry; PLATFORM may list several platforms.
docker-push:
	docker buildx build --platform $(PLATFORM) --build-arg VERSION=$(VERSION) -t $(IMAGE):$(VERSION) -t $(IMAGE):latest --push .

check-config: build
	./$(BINARY) -check-config -config $(or $(CONFIG),config.yaml)

run: build
	./$(BINARY) -config $(or $(CONFIG),config.yaml)

clean:
	rm -f $(BINARY)
