MODULES := . tests cmd/s2-sql

# The suite empties this database's s2_* tables, so it is set here rather than taken from the environment.
POSTGRES_DSN := postgres://postgres:s2@127.0.0.1:55432/s2test?sslmode=disable

.PHONY: test
test:
	@for dir in $(MODULES); do \
		echo "=== Testing $$dir ==="; \
		(cd $$dir && S2_SQL_TEST_POSTGRES_DSN= go test -race ./...) || exit 1; \
	done

# test-integration is test plus PostgreSQL, started by docker compose; only the tests module uses a database.
.PHONY: test-integration
test-integration:
	docker compose -f tests/docker-compose.yml up -d --wait || { docker compose -f tests/docker-compose.yml down -v; exit 1; }
	@rc=0; for dir in $(MODULES); do \
		echo "=== Testing $$dir ==="; \
		(cd $$dir && S2_SQL_TEST_POSTGRES_DSN='$(POSTGRES_DSN)' go test -race -count=1 ./...) || { rc=1; break; }; \
	done; \
	docker compose -f tests/docker-compose.yml down -v; \
	exit $$rc

# test-cover measures the library with its own tests and the tests module's together, on SQLite.
COVERDIR := $(CURDIR)/coverage.d

.PHONY: test-cover
test-cover:
	@rm -rf $(COVERDIR) && mkdir -p $(COVERDIR)
	@for dir in . tests; do \
		(cd $$dir && S2_SQL_TEST_POSTGRES_DSN= go test -cover -coverpkg=github.com/mojatter/s2-sql ./... -args -test.gocoverdir=$(COVERDIR)) || exit 1; \
	done
	@go tool covdata textfmt -i=$(COVERDIR) -o coverage.out
	@go tool cover -func=coverage.out | tail -1

.PHONY: lint
lint:
	@for dir in $(MODULES); do \
		echo "=== Linting $$dir ==="; \
		(cd $$dir && golangci-lint run ./...) || exit 1; \
	done
