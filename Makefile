.PHONY: watch deps backend frontend docs test generate cluster cluster-prod registry registry-prod tunnel tunnel-prod agent-image clean

# The local clusters. On the Clusters page, mark PROD_CLUSTER as a production cluster; it
# then runs each project's prod environment.
DEV_CLUSTER := aduana-dev
PROD_CLUSTER := aduana-prod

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

docs: ## Run the docs site on :4321; the UI serves it at http://localhost:5173/docs/
	cd docs && pnpm dev

cluster: ## Create a local minikube cluster with Gateway API and cert-manager
	ADUANA_CLUSTER_NAME=$(DEV_CLUSTER) sh deploy/dev/minikube.sh

cluster-prod: ## Create a second local cluster to stand in for production; kubectl stays on the dev cluster
	ADUANA_CLUSTER_NAME=$(PROD_CLUSTER) sh deploy/dev/minikube.sh
	-kubectl config use-context $(DEV_CLUSTER)

registry: ## Run a local registry and let the cluster pull from it
	ADUANA_CLUSTER_NAME=$(DEV_CLUSTER) sh deploy/dev/registry.sh

registry-prod: ## Let the production cluster pull from the same local registry
	ADUANA_CLUSTER_NAME=$(PROD_CLUSTER) sh deploy/dev/registry.sh

tunnel: ## Give the Gateway a LoadBalancer address on 127.0.0.1 (asks for sudo), for Public URLs in a browser
	minikube tunnel -p $(DEV_CLUSTER) -c

tunnel-prod: ## Same for the production cluster. Both use 127.0.0.1, so run one tunnel at a time
	minikube tunnel -p $(PROD_CLUSTER) -c

clean: ## Delete the local minikube clusters and their registry
	-docker rm -f aduana-registry
	-minikube delete -p $(DEV_CLUSTER)
	-minikube delete -p $(PROD_CLUSTER)

agent-image: ## Build aduana-agent and load it into the local clusters that are running
	docker build -f agent/Dockerfile -t aduana-agent:dev .
	minikube -p $(DEV_CLUSTER) image load aduana-agent:dev
	@if [ "$$(minikube status -p $(PROD_CLUSTER) --format '{{.Host}}' 2>/dev/null)" = "Running" ]; then \
	  echo "Loading into $(PROD_CLUSTER)"; minikube -p $(PROD_CLUSTER) image load aduana-agent:dev; \
	fi

test: ## Run backend tests against the Compose Postgres
	cd backend && ADUANA_TEST_ADMIN_URL=postgres://postgres:postgres_dev@127.0.0.1:5432/postgres go test ./...
	cd agent && go test ./...
	cd frontend && pnpm build
	cd docs && pnpm build

generate: ## Regenerate code after changing queries or the agent protocol
	cd backend && go run github.com/sqlc-dev/sqlc/cmd/sqlc@v1.31.1 generate
	cd proto && go run github.com/bufbuild/buf/cmd/buf@v1.75.0 generate
