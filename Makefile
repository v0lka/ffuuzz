.PHONY: build-frontend build-backend build dev-frontend dev-backend clean lint test test-product build-postgres-macos build-macos

build-frontend:
	cd web && npm ci && npm run build

build-backend:
	stamp="$$(go run ./cmd/buildstamp)" && go build -ldflags "-X ffuuzz/internal/buildinfo.SourceSHA256=$$stamp" -o ffuuzz ./cmd/ffuuzz

# Embed frontend assets only after their build has completed successfully.
build: build-frontend
	$(MAKE) build-backend

# Native builds reuse the existing SPA and backend; PostgreSQL stays private.
build-postgres-macos:
	python3 scripts/macos/build_postgres.py $(MACOS_PG_ARGS)

build-macos: build-frontend build-postgres-macos
	python3 scripts/macos/build_app.py $(MACOS_APP_ARGS)

dev-frontend:
	cd web && npm run dev

dev-backend:
	go run ./cmd/ffuuzz serve

clean:
	rm -rf web/dist/* ffuuzz
	@touch web/dist/.gitkeep

lint:
	cd web && npm run lint
	golangci-lint run

test:
	# Legacy recovery fixtures share a disposable schema across packages.
	go test -p=1 ./... -race

# Requires an explicit disposable PostgreSQL database; exercise the finished binary.
# FFUUZZ_TEST_CHROME selects the executable for the rendered UI acceptance.
test-product: build
	FFUUZZ_REQUIRE_PRODUCT_TESTS=1 FFUUZZ_SMOKE_BINARY="$(CURDIR)/ffuuzz" go test ./internal/cli -run '^TestLiveBuiltProduct' -race -count=1 -timeout=5m -v -test.chrome="$(FFUUZZ_TEST_CHROME)"
