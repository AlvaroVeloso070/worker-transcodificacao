# Usa exatamente a versão do Go declarada no go.mod, como na pipeline.
export GOTOOLCHAIN := go$(shell awk '/^go /{print $$2}' go.mod)

GOLANGCI := go run github.com/golangci/golangci-lint/v2/cmd/golangci-lint@v2.12.2
SQLC     := go run github.com/sqlc-dev/sqlc/cmd/sqlc@v1.31.1
VULN     := go run golang.org/x/vuln/cmd/govulncheck@v1.8.0
IMAGEM   ?= worker-transcodificacao:local

.PHONY: ajuda build up down logs formato lint medicao test test-rapido cobertura vulnerabilidades sqlc sqlc-verificar e2e fixtures

ajuda: ## Mostra os comandos disponíveis
	@grep -hE '^[a-z0-9-]+:.*## ' $(MAKEFILE_LIST) | awk -F':.*## ' '{printf "  %-18s %s\n", $$1, $$2}'

build: ## Constrói a imagem, usada por todos os serviços
	docker build -t $(IMAGEM) .

# O Compose lê o .env em todos os comandos, inclusive para parar o ambiente.
# Por ser um arquivo, o alvo só roda quando ele não existe.
.env:
	./scripts/preparar-env.sh

up: .env build ## Sobe o ambiente completo
	WORKER_IMAGE=$(IMAGEM) docker compose up -d --no-build worker

down: .env ## Para o ambiente
	docker compose down

logs: .env ## Acompanha o log do worker
	docker compose logs -f worker

formato: ## Falha se algum arquivo Go estiver sem gofmt
	@test -z "$$(gofmt -l . | tee /dev/stderr)"

lint: formato ## Confere a formatação e roda o golangci-lint
	$(GOLANGCI) run ./...

medicao: ## Mede complexidade e duplicação (não falha por causa dos achados)
	mkdir -p medicao
	$(GOLANGCI) run -c .golangci-medicao.yml --issues-exit-code=0 --output.json.path=medicao/golangci.json --output.text.path=stdout ./...

test: ## Roda todos os testes (precisa de Docker e ffmpeg)
	go test ./... -race -count=1

test-rapido: ## Roda só os testes que não precisam de Docker nem de ffmpeg
	go test ./... -short -count=1

cobertura: ## Roda todos os testes e gera coverage.out
	go test ./... -race -count=1 -covermode=atomic -coverpkg=./cmd/...,./internal/... -coverprofile=coverage.out
	go tool cover -func=coverage.out | tail -n 1

vulnerabilidades: ## Procura vulnerabilidades conhecidas com o govulncheck
	$(VULN) ./cmd/...

sqlc: ## Gera o código de acesso ao banco
	$(SQLC) generate

sqlc-verificar: ## Falha se o código do sqlc estiver desatualizado
	$(SQLC) diff

e2e: ## Roda o teste de ponta a ponta com o Docker Compose
	./scripts/e2e.sh

fixtures: ## Gera de novo os vídeos sintéticos dos testes
	./scripts/gerar-fixtures.sh
