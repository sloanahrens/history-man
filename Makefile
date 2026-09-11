VERSION ?= $(shell git describe --tags --always --dirty 2>/dev/null || echo dev)
LDFLAGS := -X github.com/sloanahrens/history-man/internal/cli.Version=$(VERSION)

.PHONY: build test lint install clean
build:
	go build -ldflags "$(LDFLAGS)" -o bin/hm ./cmd/hm
test:
	go test ./... -count=1
lint:
	go vet ./...
	@test -z "$$(gofmt -l . | tee /dev/stderr)"
install:
	go install -ldflags "$(LDFLAGS)" ./cmd/hm
clean:
	rm -rf bin
