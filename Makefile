.PHONY: watch deps backend frontend docs test cover cover-backend cover-agent generate cluster cluster-prod cluster-min registry tunnel tunnel-prod tunnel-min agent-image scan chart check-buildpacks bench bench-smoke clean

# The local clusters. On the Clusters page, mark PROD_CLUSTER as a production cluster; it
# then runs each project's prod environment.
DEV_CLUSTER := aduana-dev
PROD_CLUSTER := aduana-prod
# Runs the oldest Kubernetes version aduana supports, to catch API fields newer releases added.
MIN_CLUSTER := aduana-min
MIN_K8S_VERSION := v1.30.14

watch: .env ## Run the whole stack in Docker and reload on save
	docker compose watch

.env:
	sed "s|^ADUANA_MASTER_KEY=.*|ADUANA_MASTER_KEY=$$(openssl rand -base64 32)|" .env.example > .env

deps: .env ## Start only Postgres, ClickHouse and Dex
	docker compose up -d --wait postgres clickhouse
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

cluster-min: ## Create a third local cluster on the minimum supported Kubernetes; kubectl stays on the dev cluster
	ADUANA_CLUSTER_NAME=$(MIN_CLUSTER) ADUANA_K8S_VERSION=$(MIN_K8S_VERSION) sh deploy/dev/minikube.sh
	-kubectl config use-context $(DEV_CLUSTER)

registry: ## Run one local registry on host port 5001 and let every running local cluster pull from it
	ADUANA_CLUSTER_NAMES="$(DEV_CLUSTER) $(PROD_CLUSTER) $(MIN_CLUSTER)" sh deploy/dev/registry.sh

tunnel: ## Give the Gateway a LoadBalancer address on 127.0.0.1 (asks for sudo), for Public URLs in a browser
	minikube tunnel -p $(DEV_CLUSTER) -c

tunnel-prod: ## Same for the production cluster. Both use 127.0.0.1, so run one tunnel at a time
	minikube tunnel -p $(PROD_CLUSTER) -c

tunnel-min: ## Same for the minimum-version cluster. Run one tunnel at a time
	minikube tunnel -p $(MIN_CLUSTER) -c

clean: ## Delete the local minikube clusters and their registry
	-docker rm -f aduana-registry
	-docker volume rm aduana-registry
	-minikube delete -p $(DEV_CLUSTER)
	-minikube delete -p $(PROD_CLUSTER)
	-minikube delete -p $(MIN_CLUSTER)

agent-image: ## Build aduana-agent and load it into the local clusters that are running
	docker build -f agent/Dockerfile -t aduana-agent:dev .
	@for c in -p $(DEV_CLUSTER) $(PROD_CLUSTER) $(MIN_CLUSTER); do \
	  if [ "$$(minikube status -p $$c --format '{{.Host}}' 2>/dev/null)" = "Running" ]; then \
	    echo "Loading into $$c"; minikube -p $$c image load aduana-agent:dev; \
	  fi; \
	done

# Without these, the tests that need a database are skipped.
TEST_ENV := ADUANA_TEST_ADMIN_URL=postgres://postgres:postgres_dev@127.0.0.1:5432/postgres \
  ADUANA_TEST_CLICKHOUSE_URL=http://aduana:aduana_dev@127.0.0.1:8123

test: ## Run backend tests against the Compose Postgres and ClickHouse
	cd backend && $(TEST_ENV) go test ./...
	cd agent && go test ./...
	cd frontend && pnpm test
	cd frontend && pnpm build
	cd docs && pnpm build

cover: cover-backend cover-agent ## Run the Go tests and report their coverage

cover-backend: ## Same for the backend only. Needs the databases from `make deps`
	$(TEST_ENV) sh deploy/ci/coverage.sh backend

cover-agent: ## Same for the agent only
	sh deploy/ci/coverage.sh agent

# Same check as CI's images job: build each image for linux/amd64 and fail on fixable
# CRITICAL vulnerabilities. Needs Docker and trivy (brew install trivy).
SCAN_IMAGES := aduana-backend:backend/Dockerfile aduana-web:deploy/web/Dockerfile aduana-agent:agent/Dockerfile

scan: ## Build the images and scan them with Trivy, as CI does before publishing
	@set -e; for pair in $(SCAN_IMAGES); do \
	  name=$${pair%%:*}; file=$${pair#*:}; \
	  echo "==> $$name"; \
	  docker build --platform linux/amd64 -f $$file -t scan/$$name:local . ; \
	  trivy image --severity CRITICAL --ignore-unfixed --exit-code 1 --no-progress scan/$$name:local; \
	done

chart: ## Lint and render the Helm chart, and run its tests. Needs helm
	sh deploy/ci/chart.sh

check-buildpacks: ## Build, run and update the sample apps with today's public buildpack images, in a throwaway cluster. APP=go runs one
	sh deploy/ci/buildpacks/check.sh $(APP)

# The capacity benchmark. It starts its own backend and Postgres containers and removes
# them afterwards; the Compose stack is never touched. See deploy/bench/run.sh.
# BENCH_ARGS goes to the program: make bench BENCH_ARGS="--only 200"
bench: ## Measure how many people one backend serves at once (about 30 minutes; needs Docker and a quiet machine)
	sh deploy/bench/run.sh $(BENCH_ARGS)

bench-smoke: ## Check the benchmark itself: a small fleet, 20 people, one short step
	sh deploy/bench/run.sh --clusters 1 --projects 2 --environments 2 --apps 10 --only 20 --warmup 10s --measure 30s

generate: ## Regenerate code after changing queries or the agent protocol
	cd backend && go run github.com/sqlc-dev/sqlc/cmd/sqlc@v1.31.1 generate
	cd proto && go run github.com/bufbuild/buf/cmd/buf@v1.75.0 generate
