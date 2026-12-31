.PHONY: check fmt vet test build

check: fmt vet test build

fmt:
	@files="$$(gofmt -l .)"; test -z "$$files" || { echo "run gofmt on:"; echo "$$files"; exit 1; }

vet:
	go vet ./...

test:
	go test -race ./...

build:
	go build -o bin/kontiner-cargo ./cmd/kontiner-cargo
