# The web UI and the docs, served by nginx, which forwards /api to the backend.
# Build from the repository root: docker build -f deploy/web/Dockerfile .
FROM --platform=$BUILDPLATFORM node:26-slim AS node
RUN npm install -g pnpm@12.23.0

FROM node AS frontend
WORKDIR /src
COPY frontend/package.json frontend/pnpm-lock.yaml ./
RUN pnpm install --frozen-lockfile
COPY frontend/ ./
RUN pnpm build

FROM node AS docs
ARG ADUANA_REPO_URL ADUANA_REPO_BRANCH
WORKDIR /src
COPY docs/package.json docs/pnpm-lock.yaml ./
RUN pnpm install --frozen-lockfile
COPY docs/ ./
# The public URL isn't known at build time. nginx swaps this placeholder for
# ADUANA_PUBLIC_URL in sitemap, canonical links and llms.txt as it serves them.
RUN ADUANA_DOCS_SITE=https://aduana-public-url.invalid pnpm build

FROM nginx/nginx-unprivileged:stable-alpine
# The latest stable nginx. The tag lags behind Alpine's security fixes, and CI fails on
# fixable HIGH or CRITICAL vulnerabilities. Upgrade as root, then drop back to the base
# image's user.
USER root
RUN apk upgrade --no-cache
USER 101
COPY --from=frontend /src/dist /usr/share/nginx/html
COPY --from=docs /src/dist /usr/share/nginx/html/docs
COPY deploy/web/default.conf.template /etc/nginx/templates/default.conf.template
ENV ADUANA_BACKEND_URL=http://aduana-backend:8080 \
    ADUANA_PUBLIC_URL=http://localhost:8080
EXPOSE 8080
