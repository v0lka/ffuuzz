# FFUUZZ

[![Tests](https://github.com/v0lka/ffuuzz/actions/workflows/tests.yml/badge.svg)](https://github.com/v0lka/ffuuzz/actions/workflows/tests.yml)
![Coverage](https://img.shields.io/badge/Coverage-81.3%25-brightgreen)

FFUUZZ records HTTP and HTTPS traffic through a MITM proxy, replays it with mutations and detects anomalies for review.

## Quick Start

### Prerequisites

- Go 1.27.4+
- Node.js 24.x (for building or developing the UI)
- PostgreSQL 16+ (or use Docker Compose)

### Installation

```bash
git clone git@github.com:v0lka/ffuuzz.git
cd ffuuzz

# Configure a new installation with a private, URL-safe database password
cp .env.example .env
chmod 600 .env
printf '\nDB_PASS=%s\n' "$(openssl rand -hex 24)" >> .env
printf 'FFUUZZ_DATABASE_URI=postgres://ffuuzz:${DB_PASS}@localhost:5432/ffuuzz?sslmode=disable\n' >> .env

# Start PostgreSQL
docker compose up -d postgres

# Build the application
make build

# Run the server
./ffuuzz serve
```

- Proxy: `http://localhost:8080`
- Web UI: `http://localhost:8081/ui/`

Compose uses a digest-pinned PostgreSQL 16 image and requires `DB_PASS` in `.env`
or the process environment. When updating the image, verify the official manifest
and update its version and digest together. Existing `pgdata` volumes retain their
current database password: set `DB_PASS` and the application URI to that password;
changing the variable does not rotate it. The packaged macOS app manages its own
database separately.

### Configuration

Configuration precedence increases from built-in defaults to `.env`, process environment variables and explicit CLI flags. The [example configuration](.env.example) lists supported options. Values in `.env` can use `${VAR}` expansion.

Open **Settings** to edit supported saved values and see the effective runtime configuration. Saved changes take effect after restart according to the same precedence rules. Local AI is under **Settings → Models**.

### Development

```bash
make dev-frontend   # Frontend dev server with HMR
make dev-backend    # Backend via go run
make test           # Run tests with race detector
make lint           # Run linters
```

## Documentation

- [User Guide](docs/user-guide.md) covers installation, configuration, daily workflows and common API calls.
- [Contributing](docs/contributing.md) covers development setup, checks and code changes.
- [Offline backup and restore](docs/backup-restore.md) covers preserving the database, artifacts and configuration.

## License

[License](LICENSE)
