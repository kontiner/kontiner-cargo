.PHONY: check fmt vet test build contract action vuln postman

check: fmt vet test build

fmt:
	@files="$$(gofmt -l .)"; test -z "$$files" || { echo "run gofmt on:"; echo "$$files"; exit 1; }

vet:
	go vet ./...

test:
	scripts/next-release-test.sh
	scripts/with-postgres.sh go test -race ./...

build:
	go build -o bin/kontiner-cargo ./cmd/kontiner-cargo

# Looks for known vulnerabilities in Go and in what this uses. Needs the internet.
vuln:
	go run golang.org/x/vuln/cmd/govulncheck@v1.11.0 ./...

# Compares the Kontiner of the tests with the real one, and deploys to that. Run it after an
# upgrade of github.com/savana-id/kontiner.
contract:
	scripts/contract.sh

# Builds two small applications with action.yml, as GitHub does for customers, and pushes them to
# a registry in a container. Needs Docker with buildx, and the internet.
action:
	KONTINER_CARGO_TEST_DOCKER=1 go test -count=1 -v -run '^TestActionBuilds$$' ./internal/github

# Writes postman.json after a change of internal/server/openapi.yaml.
postman:
	KONTINER_CARGO_WRITE_POSTMAN=1 go test -count=1 -run '^TestPostman$$' ./internal/server
