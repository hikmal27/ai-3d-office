# Go API AI 3D Office. Semua target membaca apps/api/.env bila ada.
.PHONY: run migrate seed test test-integration vet fmt build

run:
	go run ./cmd/api serve

migrate:
	go run ./cmd/api migrate

seed:
	go run ./cmd/api seed

build:
	go build -o bin/api ./cmd/api

vet:
	go vet ./...

fmt:
	gofmt -w .

# Unit test: tanpa database (integration test dilewati).
test:
	go test ./...

# Integration test terhadap PostgreSQL sungguhan. TEST_DATABASE_URL dibaca tes itu sendiri
# dari env atau .env — JANGAN `. ./.env` di shell: `$` di kata sandi akan dikembangkan.
test-integration:
	go test -count=1 ./internal/api/ -run TestAPI -v
