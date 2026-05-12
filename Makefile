CONTROLLER_GEN_VERSION ?= v0.19.0
IMG ?= tendis-operator:latest
TENDIS_IMG ?= tendisplus:2.8.3

.PHONY: help
help: ## Show this help
	@grep -E '^[a-zA-Z_-]+:.*##' $(MAKEFILE_LIST) | awk 'BEGIN {FS = ":.*## "}; {printf "  %-20s %s\n", $$1, $$2}'

.PHONY: build
build: ## Build operator binary
	CGO_ENABLED=0 go build -o manager ./cmd/manager

.PHONY: test
test: ## Run unit tests
	go vet ./...
	go test -v -race -coverprofile=coverage.out ./pkg/...

.PHONY: test-integration
test-integration: ## Run integration tests (requires envtest)
	go test -v -timeout 300s ./test/integration/...

.PHONY: test-e2e
test-e2e: ## Run E2E tests (requires running cluster + operator)
	go test -v -timeout 600s ./test/e2e/...

.PHONY: test-all
test-all: test test-integration ## Run unit + integration tests

.PHONY: generate
generate: ## Generate CRD YAML and deepcopy
	go install sigs.k8s.io/controller-tools/cmd/controller-gen@$(CONTROLLER_GEN_VERSION)
	controller-gen crd:crdVersions=v1 output:crd:dir=deploy/crds paths=./apis/v1alpha1
	controller-gen object paths=./apis/v1alpha1

.PHONY: verify
verify: generate ## Verify generated files are up-to-date
	@git diff --exit-code deploy/crds/ || (echo "CRD YAML is out of date. Run: make generate" && exit 1)

.PHONY: lint
lint: ## Run linter
	golangci-lint run ./...

.PHONY: docker-build
docker-build: ## Build operator Docker image
	docker build -t $(IMG) .

.PHONY: docker-build-tendis
docker-build-tendis: ## Build Tendis Docker image (requires tgz in docker/)
	docker build -t $(TENDIS_IMG) -f docker/Dockerfile.tendisplus docker/

.PHONY: install
install: ## Install CRDs into cluster
	kubectl apply -f deploy/crds/

.PHONY: deploy
deploy: install ## Deploy operator to cluster
	kubectl apply -f deploy/rbac/rbac.yaml
	kubectl apply -f deploy/operator.yaml

.PHONY: undeploy
undeploy: ## Remove operator from cluster
	kubectl delete -f deploy/operator.yaml --ignore-not-found
	kubectl delete -f deploy/rbac/rbac.yaml --ignore-not-found
	kubectl delete -f deploy/crds/ --ignore-not-found

.PHONY: clean
clean: ## Remove build artifacts
	rm -f manager coverage.out
