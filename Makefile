.PHONY: build e2e test test-race vet lint cover db-up migrate run live-devto
build:
	go build -o bin/api ./cmd/api
	go build -o bin/migrate ./cmd/migrate
vet:
	go vet ./...
lint:
	go run honnef.co/go/tools/cmd/staticcheck@latest ./...
test:
	go test ./...
test-race:
	go test -race -count=1 ./...
cover:
	go test -coverprofile=cover.out ./... && go tool cover -func=cover.out | tail -1
db-up:
	docker compose up -d postgres
migrate:
	go run ./cmd/migrate up
run:
	go run ./cmd/api
live-devto:
	go test -count=1 -v -timeout 45m -run "^TestLiveDevTo$$" ./internal/app/
e2e:
	cd e2e && npm ci && npx playwright test
