CONTROLLER_GEN_VERSION ?= v0.19.0
GOLANGCI_LINT_VERSION ?= v2.4.0
SETUP_ENVTEST_VERSION ?= v0.20.0
IMG ?= tendis-operator:latest
TENDIS_IMG ?= tendisplus:2.8.3

.PHONY: help
help: ## Show this help
	@grep -E '^[a-zA-Z_-]+:.*##' $(MAKEFILE_LIST) | awk 'BEGIN {FS = ":.*## "}; {printf "  %-20s %s\n", $$1, $$2}'

.PHONY: build
build: ## Build operator binary
	CGO_ENABLED=0 GOOS=linux go build -o manager ./cmd/manager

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

.PHONY: test-e2e-local
test-e2e-local: ## Run full E2E locally (creates kind cluster, builds, deploys, tests)
	kind create cluster --name tendis-e2e 2>/dev/null || true
	docker build -t tendis-operator:e2e .
	docker build -t $(TENDIS_IMG) -f docker/Dockerfile.tendisplus docker/
	docker build -t tendis-e2e:latest -f test/e2e/Dockerfile .
	kind load docker-image tendis-operator:e2e --name tendis-e2e
	kind load docker-image $(TENDIS_IMG) --name tendis-e2e
	kind load docker-image tendis-e2e:latest --name tendis-e2e
	kubectl apply -f deploy/crds/
	kubectl apply -f deploy/rbac/rbac.yaml
	sed 's|tendis-operator:latest|tendis-operator:e2e|g' deploy/operator.yaml | kubectl apply -f -
	kubectl -n tendis-system rollout status deployment/tendis-operator --timeout=120s
	kubectl delete job e2e-test --ignore-not-found
	kubectl apply -f test/e2e/job.yaml
	kubectl wait --for=condition=complete --timeout=900s job/e2e-test
	kubectl logs job/e2e-test

.PHONY: coverage-report
coverage-report: test ## Generate and display coverage report
	go tool cover -func=coverage.out
	go tool cover -html=coverage.out -o coverage.html
	@echo "Coverage report: coverage.html"

.PHONY: fmt
fmt: ## Format Go source code
	go fmt ./...

.PHONY: generate
generate: ## Generate CRD YAML and deepcopy
	go install sigs.k8s.io/controller-tools/cmd/controller-gen@$(CONTROLLER_GEN_VERSION)
	controller-gen crd:crdVersions=v1 output:crd:dir=deploy/crds paths=./apis/v1alpha1
	controller-gen object paths=./apis/v1alpha1

.PHONY: verify
verify: generate ## Verify generated files are up-to-date
	@git diff --exit-code deploy/crds/ apis/v1alpha1/zz_generated.deepcopy.go || \
		(echo "Generated files are out of date. Run: make generate" && exit 1)

.PHONY: lint
lint: ## Run golangci-lint
	@which golangci-lint >/dev/null 2>&1 || go install github.com/golangci/golangci-lint/v2/cmd/golangci-lint@$(GOLANGCI_LINT_VERSION)
	golangci-lint run --timeout=5m ./...

.PHONY: govulncheck
govulncheck: ## Scan for known Go vulnerabilities
	@which govulncheck >/dev/null 2>&1 || go install golang.org/x/vuln/cmd/govulncheck@latest
	govulncheck ./...

.PHONY: yamllint
yamllint: ## Lint YAML manifests
	yamllint --strict -c .yamllint.yml deploy/ test/

.PHONY: verify-tidy
verify-tidy: ## Ensure go.mod/go.sum are tidy
	go mod tidy
	git diff --exit-code go.mod go.sum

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
	rm -f manager coverage.out coverage.html
