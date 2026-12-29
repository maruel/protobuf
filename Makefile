.DEFAULT_GOAL := help
.DELETE_ON_ERROR:

GCL := custom-gcl$(if $(filter Windows_NT,$(OS)),.exe)

.PHONY: help fix verify test test-protoc

help:
	@printf '%s\n' 'make fix          Tidy the module and apply lint and formatting fixes' \
	               'make verify       Check Go source, module files, release notes, and CI workflows' \
	               'make test         Run race tests, coverage, and benchmark smoke checks' \
	               'make test-protoc  Check wire compatibility (requires protoc on PATH)'

# Build the linter with its plugins.
$(GCL): .custom-gcl.yml Makefile go.mod
	@version=$$(awk '/^version: / {print $$2}' .custom-gcl.yml) && \
		go run github.com/golangci/golangci-lint/v2/cmd/golangci-lint@"$$version" custom

fix: $(GCL)
	@go mod tidy
	@# The standalone fixer can move methods across files.
	@go run github.com/maruel/methodfilecheck/cmd/methodfilecheck@$$(awk '/maruel\/methodfilecheck$$/ {getline; print $$2}' .custom-gcl.yml) -fix ./...
	@./$(GCL) run --show-stats=false --fix ./...
	@./$(GCL) fmt

# custom-gcl run also checks the gofmt and goimports formatters configured in
# .golangci.yml.
verify: $(GCL)
	@go tool release check
	@go mod tidy -diff
	@go run github.com/rhysd/actionlint/cmd/actionlint@v1.7.12
	@./$(GCL) config verify
	@./$(GCL) run --show-stats=false ./...

test:
	@go test -race -cover ./...
	@go test -run '^$$' -bench . -benchtime=1x ./...

test-protoc:
	@go test -count=1 -tags=protoc -run '^TestProtoc$$' .
