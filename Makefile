# Local development shortcuts. Postgres runs in docker compose on port 55432.
DEV_DATABASE_URL ?= postgres://dramadar:dramadar@localhost:55432/dramadar?sslmode=disable

# Local secrets and settings (git-ignored), e.g. TYPESAFE_API_KEY; exported to the commands below.
-include .env
export

.PHONY: db-up db-down migrate seed editor run crawler-login crawl generate test lint

db-up: ## start Postgres
	docker compose up -d --wait

db-down: ## stop Postgres (data is kept in a volume)
	docker compose down

migrate: ## apply pending migrations
	DATABASE_URL=$(DEV_DATABASE_URL) go run ./cmd/migrate

seed: ## reset the dev database with the frontend's mock data, shifted to now
	DATABASE_URL=$(DEV_DATABASE_URL) go run ./cmd/seed -reset

editor: ## create an editor account: make editor EMAIL=a@b.vn NAME="Tên" (password read from stdin or EDITOR_PASSWORD)
	DATABASE_URL=$(DEV_DATABASE_URL) go run ./cmd/editor create -email "$(EMAIL)" -name "$(NAME)"

run: ## run the API on :8080, with the crawler (scheduled crawls + the admin's "crawl now" and "log in" buttons)
	DATABASE_URL=$(DEV_DATABASE_URL) CRAWLER_ENABLED=true go run ./cmd/api

crawler-login: ## log a bot account in, in a browser window: make crawler-login BOT="Bot 1"
	DATABASE_URL=$(DEV_DATABASE_URL) go run ./cmd/crawler login -bot "$(BOT)"

crawl: ## crawl once: every due channel, or one now with GROUP=<channel id>
	DATABASE_URL=$(DEV_DATABASE_URL) go run ./cmd/crawler run -once $(if $(GROUP),-group "$(GROUP)")

generate: ## regenerate sqlc code after editing internal/db/queries or migrations
	go tool sqlc generate

test: ## all tests, including those needing Postgres (make db-up first)
	TEST_DATABASE_URL=$(DEV_DATABASE_URL) go test -race ./...

lint:
	gofmt -l . | (! grep .) && go vet ./...
