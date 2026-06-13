.DEFAULT_GOAL := help

.PHONY: help test race vet build up down logs k3d-up k3d-down render-dev render-prod \
        images load demo tf-validate

help: ## Show this help
	@grep -E '^[a-zA-Z_-]+:.*?## .*$$' $(MAKEFILE_LIST) | \
		awk 'BEGIN {FS = ":.*?## "}; {printf "  \033[36m%-14s\033[0m %s\n", $$1, $$2}'

## --- Go ---
test: ## Run unit tests
	go test ./...

race: ## Run tests with the race detector
	go test -race ./...

vet: ## go vet
	go vet ./...

build: ## Compile both binaries
	go build ./...

## --- Local stack (docker compose) ---
up: ## Start the whole system locally (services + nats + postgres + jaeger + prometheus)
	docker compose up --build

down: ## Tear down the local stack
	docker compose down -v

logs: ## Tail service logs
	docker compose logs -f gateway processor

demo: ## Fire a few orders at a locally-running gateway
	@for i in 1 2 3 4 5; do \
		curl -s -XPOST localhost:8080/orders -H 'content-type: application/json' \
			-d '{"item":"widget","quantity":'$$i'}' | sed 's/^/  /'; echo; \
	done
	@echo "Now open Jaeger at http://localhost:16686 and find a trace."

## --- Kubernetes (local kind/k3d) ---
images: ## Build both images for local k8s
	docker build -t conveyor-gateway:dev   --build-arg SERVICE=gateway   -f docker/Dockerfile .
	docker build -t conveyor-processor:dev --build-arg SERVICE=processor -f docker/Dockerfile .

render-dev: ## Render the dev overlay
	kubectl kustomize deploy/overlays/dev

render-prod: ## Render the prod overlay
	kubectl kustomize deploy/overlays/prod

k3d-up: ## Build, load, and deploy the dev overlay to a local kind cluster
	./scripts/kind-up.sh

k3d-down: ## Delete the local kind cluster
	kind delete cluster --name conveyor

## --- Terraform ---
tf-validate: ## Validate the dev infra
	cd terraform/envs/dev && terraform init -backend=false && terraform validate
