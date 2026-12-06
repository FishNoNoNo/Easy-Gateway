# Development helpers. The gateway itself is a single `go build`.

.PHONY: build test test-postgres test-mysql web run lint clean

# Tests use SQLite by default and need no database server. Point EG_TEST_DRIVER
# and EG_TEST_DSN at PostgreSQL or MySQL to run the same suite against them.
build:
	CGO_ENABLED=0 go build -o egw ./cmd/egw

test:
	go test ./... -count=1

# Requires EG_TEST_DRIVER and EG_TEST_DSN, e.g.
#   make test-postgres EG_TEST_DRIVER=postgres EG_TEST_DSN='postgres://u:p@localhost:5432/egw_test?sslmode=disable'
# -p 1: both packages migrate the same database, so they must not run in
# parallel.
test-postgres:
	@test -n "$$EG_TEST_DRIVER" || (echo "set EG_TEST_DRIVER=postgres" && exit 1)
	@test -n "$$EG_TEST_DSN" || (echo "set EG_TEST_DSN" && exit 1)
	go test -p 1 ./internal/store/ ./internal/e2e/ -count=1

test-mysql:
	@test -n "$$EG_TEST_DRIVER" || (echo "set EG_TEST_DRIVER=mysql" && exit 1)
	@test -n "$$EG_TEST_DSN" || (echo "set EG_TEST_DSN" && exit 1)
	go test -p 1 ./internal/store/ ./internal/e2e/ -count=1

web:
	cd web && pnpm install && pnpm build

run:
	go run ./cmd/egw

lint:
	go vet ./...

clean:
	rm -f egw egw.exe
