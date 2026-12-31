.PHONY: check fmt vet test build

check: fmt vet test build

fmt:
	@files="$$(gofmt -l .)"; test -z "$$files" || { echo "run gofmt on:"; echo "$$files"; exit 1; }

vet:
	go vet ./...

test:
	scripts/with-postgres.sh go test -race ./...

build:
	go build -o bin/kontiner-cargo ./cmd/kontiner-cargo
