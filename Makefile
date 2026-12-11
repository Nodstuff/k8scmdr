.PHONY: generate build reaper test check docs

# Regenerate deepcopy code, CRDs and JSON Schemas from api/v1alpha1.
generate:
	go tool controller-gen object paths=./api/... crd paths=./api/... output:crd:dir=config/crd
	go run ./hack/jsonschema

# k8scmdr carries the reaper's linux/arm64 binary and pushes it to each
# cluster's registry, so build the reaper first.
REAPER := internal/reaper/image/bin/k8scmdr-reaper

build: reaper
	go build -o bin/k8scmdr ./cmd/k8scmdr

reaper:
	CGO_ENABLED=0 GOOS=linux GOARCH=arm64 go build -trimpath -ldflags='-s -w' -o $(REAPER) ./cmd/k8scmdr-reaper
	gzip -9 -f $(REAPER)

test:
	go test ./...

# Regenerate docs/commands.md from the CLI's help.
docs:
	go test ./cmd/k8scmdr -run TestCommandsDoc -update

# Fails if generated files are stale, then vets and tests.
check: generate
	git diff --exit-code -- api config schemas
	go vet ./...
	go test ./...
