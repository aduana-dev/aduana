.PHONY: watch deps backend frontend test generate cluster registry tunnel agent-image

watch: .env ## Run the whole stack in Docker and reload on save
	docker compose watch

.env:
	sed "s|^ADUANA_MASTER_KEY=.*|ADUANA_MASTER_KEY=$$(openssl rand -base64 32)|" .env.example > .env

deps: .env ## Start only Postgres and Dex
	docker compose up -d --wait postgres
	docker compose up -d dex

backend: ## Run the API on :8080 (reads .env)
	set -a; . ./.env; set +a; cd backend && go run ./cmd/aduana-backend

frontend: ## Run the UI on :5173
	cd frontend && pnpm dev

cluster: ## Create a local kind cluster with Gateway API and cert-manager
	sh deploy/dev/kind.sh

registry: ## Run a local registry and let the kind cluster pull from it
	sh deploy/dev/registry.sh

tunnel: ## Open the local cluster's Gateway on port 8443, for Public URLs in a browser
	kubectl --context kind-aduana-dev -n envoy-gateway-system port-forward \
	  "$$(kubectl --context kind-aduana-dev -n envoy-gateway-system get svc -l gateway.envoyproxy.io/owning-gateway-name=aduana -o name)" 8443:443

agent-image: ## Build aduana-agent and load it into the local cluster
	docker build -f agent/Dockerfile -t aduana-agent:dev .
	docker save aduana-agent:dev | docker exec -i aduana-dev-control-plane ctr --namespace=k8s.io images import --all-platforms -

test: ## Run backend tests against the Compose Postgres
	cd backend && ADUANA_TEST_ADMIN_URL=postgres://postgres:postgres_dev@127.0.0.1:5432/postgres go test ./...
	cd agent && go test ./...
	cd frontend && pnpm build

generate: ## Regenerate code after changing queries or the agent protocol
	cd backend && go run github.com/sqlc-dev/sqlc/cmd/sqlc@v1.31.1 generate
	cd proto && go run github.com/bufbuild/buf/cmd/buf@v1.75.0 generate
