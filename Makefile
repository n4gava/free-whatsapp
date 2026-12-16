.PHONY: up test lint
up:
	docker compose up -d

test:
	FW_TEST_DATABASE_URL='postgres://postgres:fw@localhost:55432/postgres?sslmode=disable' \
	FW_TEST_REDIS_ADDR=localhost:56379 \
	FW_TEST_S3_ENDPOINT=localhost:59000 \
	FW_TEST_S3_ACCESS_KEY=fwminio \
	FW_TEST_S3_SECRET_KEY=fwminio123 \
	go test ./...

lint:
	go vet ./...
