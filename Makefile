.PHONY: watch deps backend frontend test generate cluster registry tunnel agent-image clean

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

cluster: ## Create a local minikube cluster with Gateway API and cert-manager
	sh deploy/dev/minikube.sh

registry: ## Run a local registry and let the cluster pull from it
	sh deploy/dev/registry.sh

tunnel: ## Give the Gateway a LoadBalancer address on 127.0.0.1 (asks for sudo), for Public URLs in a browser
	minikube tunnel -p aduana-dev -c

clean: ## Delete the local minikube cluster and its registry
	-docker rm -f aduana-registry
	-minikube delete -p aduana-dev

agent-image: ## Build aduana-agent and load it into the local cluster
	docker build -f agent/Dockerfile -t aduana-agent:dev .
	minikube -p aduana-dev image load aduana-agent:dev

test: ## Run backend tests against the Compose Postgres
	cd backend && ADUANA_TEST_ADMIN_URL=postgres://postgres:postgres_dev@127.0.0.1:5432/postgres go test ./...
	cd agent && go test ./...
	cd frontend && pnpm build

generate: ## Regenerate code after changing queries or the agent protocol
	cd backend && go run github.com/sqlc-dev/sqlc/cmd/sqlc@v1.31.1 generate
	cd proto && go run github.com/bufbuild/buf/cmd/buf@v1.75.0 generate
