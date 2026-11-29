.PHONY: up down logs models llama gateway mock-upstream web test eval bench seed tunnel

SHELL := /bin/bash

ifneq (,$(wildcard .env))
  include .env
  export
endif

COMPOSE := docker compose $(if $(wildcard .env),--env-file .env) -f deploy/docker-compose.yml

up:
	$(COMPOSE) up -d postgres redis
	@echo "Waiting for Postgres and Redis..."
	@for i in $$(seq 1 30); do \
		if $(COMPOSE) exec -T postgres pg_isready -U $${CRESTREL_POSTGRES_USER:-crestrel} >/dev/null 2>&1 && \
		   $(COMPOSE) exec -T redis redis-cli ping >/dev/null 2>&1; then \
			echo "Postgres (:$${CRESTREL_POSTGRES_PORT:-5435}) and Redis (:$${CRESTREL_REDIS_PORT:-6385}) ready."; \
			exit 0; \
		fi; \
		sleep 1; \
	done; \
	echo "Timed out waiting for services"; exit 1

down:
	$(COMPOSE) down

logs:
	$(COMPOSE) logs -f

models:
	./scripts/fetch-models.sh

llama:
	./scripts/start-llama.sh

gateway:
	go build -C services/gateway -o $(CURDIR)/bin/gateway ./cmd/gateway && ./bin/gateway

mock-upstream:
	go build -C services/gateway -o $(CURDIR)/bin/mockupstream ./cmd/mockupstream && ./bin/mockupstream

web:
	cd apps/web && pnpm dev

test:
	go -C services/gateway test -v -race ./...
	cd services/evals && uv run pytest

eval:
	./scripts/eval.sh

bench:
	./bench/run_benchmarks.sh

seed:
	./scripts/seed-fixtures.sh

tunnel:
	./scripts/tunnel.sh
