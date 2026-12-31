.PHONY: check fmt vet test build contract

check: fmt vet test build

fmt:
	@files="$$(gofmt -l .)"; test -z "$$files" || { echo "run gofmt on:"; echo "$$files"; exit 1; }

vet:
	go vet ./...

test:
	scripts/with-postgres.sh go test -race ./...

build:
	go build -o bin/kontiner-cargo ./cmd/kontiner-cargo

# Compares the Kontiner of the tests with the real one, and deploys to that. Run it after an
# upgrade of github.com/savana-id/kontiner.
contract:
	scripts/contract.sh
