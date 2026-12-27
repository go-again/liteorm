# liteorm — common operations (multi-module workspace).
#
# Install just from https://just.systems. Run `just` (no args) for the default
# recipe (build + test + lint). Recipes that span the whole workspace iterate
# every module listed in go.work, since `go ./...` only covers one module.
# Workspace module dirs, space-separated, parsed from go.work (". ./conformance ...").

set dotenv-load := true

# Only in-repo entries (`.`/`./…`) are swept; an out-of-repo overlay like
# `use ../../sqlite` in a local go.work is skipped here (and rejected outright in
# the committed go.work by `just work-check`).
mods := `awk '/^use \(/{f=1;next} /^\)/{f=0;next} f{gsub(/[ \t]/,"");if($0~/^\./&&$0!~/^\.\./)printf "%s ",$0}' go.work`

# Default recipe: a fast pre-commit gate.
default: build test lint

# List every recipe.
help:
    @just --list

# Build every package in every workspace module (catches interface drift).
build:
    #!/usr/bin/env bash
    set -euo pipefail
    # Send any executables (the example main packages) to a throwaway dir so no
    # binaries are left in the tree. Modules with no main package error on "-o
    # <dir>/" and fall back to an in-place compile check; a real compile error
    # still surfaces through that fallback.
    out="$(mktemp -d)"; trap 'rm -rf "$out"' EXIT
    for m in {{ mods }}; do
        (cd "$m" && { go build -o "$out/" ./... 2>/dev/null || go build ./...; })
    done
    echo "build ok"

# Run the test suite across every module.
test:
    #!/usr/bin/env bash
    set -euo pipefail
    for m in {{ mods }}; do (cd "$m" && go test -count=1 -timeout 2m ./...); done

# Verbose test run for diagnosing a flake.
test-v:
    #!/usr/bin/env bash
    set -euo pipefail
    for m in {{ mods }}; do (cd "$m" && go test -count=1 -timeout 5m -v ./...); done

# Run a single named test (or regex) wherever it lives. Usage: just test-one TestMSSQL
test-one PATTERN:
    #!/usr/bin/env bash
    set -euo pipefail
    for m in {{ mods }}; do (cd "$m" && go test -count=1 -run "{{ PATTERN }}" -v ./... 2>/dev/null) || true; done

# Run Go benchmarks (allocs + ns/op) for the hot-path packages. Pass a regex via

# PKG to narrow, e.g. `just bench PKG=./query`.
bench PKG="./...":
    @go test -run '^$' -bench . -benchmem {{ PKG }}

# checkptr is disabled below: -race enables it, and modernc.org/libc (under
# gosqlite's SQLite engine) does intentional pointer arithmetic over its simulated
# heap that checkptr false-flags on every DB open. Data-race detection stays on.
# Race-detector pass across every module.
test-race:
    #!/usr/bin/env bash
    set -euo pipefail
    for m in {{ mods }}; do (cd "$m" && go test -race -gcflags=all=-d=checkptr=0 -count=1 -timeout 5m ./...); done

# fmt-check runs first — cheapest, and the most common local-only CI failure.

# Lint = workspace check + format check + vet + golangci-lint + modernize
# + tidy check + license check + spelling + generic size, the same checks as the CI lint job.

# Every static check (CI parity).
lint: work-check fmt-check vet golangci modernize tidy-check license-check spell-check generic-size

# A local overlay for building against a sibling checkout (e.g. `use
# ../../sqlite`) must stay local — committed, it would break CI, whose checkout
# has no such sibling, and silently skew the gated module set. go.work's
# version-specific replaces must match the versions the modules require, or the
# go command fetches the intra-repo modules from the proxy.

# Check go.work: in-repo paths only, replaces in step with the requires.
work-check:
    @python3 dev/work-check.py

# go vet across every module.
vet:
    #!/usr/bin/env bash
    set -euo pipefail
    for m in {{ mods }}; do (cd "$m" && go vet ./...); done
    echo "vet ok"

# Install: `brew install golangci-lint` or see https://golangci-lint.run.

# Run golangci-lint (config .golangci.yml; bundles staticcheck) in every module.
golangci:
    #!/usr/bin/env bash
    set -euo pipefail
    if ! command -v golangci-lint >/dev/null; then
        echo "golangci-lint not installed; see https://golangci-lint.run"; exit 1
    fi
    cfg="$(pwd)/.golangci.yml"
    for m in {{ mods }}; do (cd "$m" && golangci-lint run --allow-parallel-runners --config "$cfg" ./...); done
    echo "golangci ok"

# Run via `go run` at a pinned version (bump it deliberately; CI uses the same
# one) so no separate install is needed. Only the toolchain's download
# breadcrumbs are filtered out of the empty-output gate; any other `go:` line,
# such as a failure to build the tool, fails it.

# modernize: flag Go-version-bump idioms (range-over-int, TypeFor, ...).
modernize:
    #!/usr/bin/env bash
    set -euo pipefail
    tool=golang.org/x/tools/go/analysis/passes/modernize/cmd/modernize@v0.54.0
    fail=0
    for m in {{ mods }}; do
        # Skip generated files (.pb.go/.gen.go) — like golangci, generated code is exempt from style modernization.
        out=$(cd "$m" && go run "$tool" ./... 2>&1 | grep -vE '^go: (downloading|finding|extracting|switching)' | grep -v '^exit status' | grep -vE '\.(pb|gen)\.go:' || true)
        if [ -n "$out" ]; then echo "## $m"; echo "$out"; fail=1; fi
    done
    [ "$fail" -eq 0 ] && echo "modernize ok"

# gofmt diff (read-only). Fails if any non-dotfile .go file would be reformatted.
fmt-check:
    #!/usr/bin/env bash
    set -euo pipefail
    out=$(gofmt -d $(find . -name '*.go' -not -path './.*/*'))
    if [ -n "$out" ]; then echo "$out"; exit 1; fi
    echo "fmt ok"

# Apply gofmt in place.
fmt:
    @gofmt -w $(find . -name '*.go' -not -path './.*/*')

# The committed go.mod files have no replace directives, so dev/tidy.sh tidies
# each module against its local siblings through a temporary modfile.

# go mod tidy in every module.
tidy:
    @bash dev/tidy.sh

# Fail if any module's go.mod/go.sum is not tidy.
tidy-check:
    @bash dev/tidy.sh -check

# Fail unless every published module carries a LICENSE identical to the root's.
license-check:
    @bash dev/license-check.sh

# Check the spelling (US English) of every file: code, docs, skills, scripts, names.
spell-check:
    @bash dev/spell-check.sh

# Fail when one more model compiles to more code, or unused methods are linked (VERBOSE=1 prints the sizes).
generic-size:
    @bash dev/generic-size.sh

# `just release` pins by itself; gosqlite.org and third-party versions are left alone.

# Bump every intra-repo liteorm.org* require to VERSION.
pin VERSION:
    python3 dev/pin.py {{ VERSION }}

# Run vulnerability scanning (govulncheck, pinned) in every module.
vulncheck:
    #!/usr/bin/env bash
    set -euo pipefail
    for m in {{ mods }}; do (cd "$m" && go run golang.org/x/vuln/cmd/govulncheck@v1.11.0 ./...); done
    echo "vulncheck ok"

# Needs only Go: buf and protoc-gen-go run through `go run` (buf at the version
# pinned in plugin/doc.go, protoc-gen-go at the version cmd/sqlc-gen-liteorm
# requires, matching the protobuf runtime).

# Regenerate the sqlc plugin protocol code from the vendored codegen.proto.
proto:
    cd cmd/sqlc-gen-liteorm/plugin && go generate ./...

# Run one example by name (e.g. `just example blog`).
example NAME:
    @cd examples/{{ NAME }} && go run .

# List every runnable example.
examples-list:
    @find examples -name main.go | sed 's|/main.go||; s|^examples/||' | sort

# Smoke-test every example (each runs in its own module and prints to stdout).
examples:
    #!/usr/bin/env bash
    set -euo pipefail
    repo="$(pwd)"
    for ex in $(find examples -name main.go | sed 's|/main.go||' | sort); do
        echo "=== $ex ==="
        (cd "$repo/$ex" && go run .) || { echo "FAILED: $ex"; exit 1; }
    done
    echo "examples ok"

# --- Live databases for the cross-dialect conformance suite ----------------
# These start throwaway containers via Docker (any engine — Docker Desktop,
# Colima, Podman with a docker shim, a remote DOCKER_HOST, etc.). A running
# Docker daemon is required.
# Host ports — high numbers to avoid colliding with local/standard DB ports.
# Override per-invocation via env, e.g. `LITEORM_PG_PORT=15500 just db-up test-live`.

pg_port := env("LITEORM_PG_PORT", "15432")
mysql_port := env("LITEORM_MYSQL_PORT", "13306")
mariadb_port := env("LITEORM_MARIADB_PORT", "13307")
mssql_port := env("LITEORM_MSSQL_PORT", "11433")

# DSNs derive from the ports above.

pg_dsn := "postgres://postgres:pw@localhost:" + pg_port + "/liteorm?sslmode=disable"
mysql_dsn := "root:pw@tcp(localhost:" + mysql_port + ")/liteorm?parseTime=true"
mariadb_dsn := "root:pw@tcp(localhost:" + mariadb_port + ")/liteorm?parseTime=true"
mssql_dsn := "sqlserver://sa:Password123!@localhost:" + mssql_port + "?database=master&encrypt=disable"

# SQL Server runs as Azure SQL Edge here because it is multi-arch and starts on
# ARM machines, where the amd64-only mcr.microsoft.com/mssql/server image does
# not run; CI (amd64) uses mssql/server:2022-latest. Both serve the same
# protocol and T-SQL to the suite.

# Start Postgres + MySQL + MariaDB + SQL Server and wait for ready.
db-up:
    #!/usr/bin/env bash
    set -euo pipefail
    docker info >/dev/null 2>&1 || { echo "Docker daemon not reachable — start Docker first."; exit 1; }
    docker rm -f liteorm-pg liteorm-mysql liteorm-mariadb liteorm-mssql >/dev/null 2>&1 || true
    docker run -d --name liteorm-pg -e POSTGRES_PASSWORD=pw -e POSTGRES_DB=liteorm -p {{ pg_port }}:5432 postgres:16 >/dev/null
    docker run -d --name liteorm-mysql -e MYSQL_ROOT_PASSWORD=pw -e MYSQL_DATABASE=liteorm -p {{ mysql_port }}:3306 mysql:9 >/dev/null
    docker run -d --name liteorm-mariadb -e MARIADB_ROOT_PASSWORD=pw -e MARIADB_DATABASE=liteorm -p {{ mariadb_port }}:3306 mariadb:11 >/dev/null
    docker run -d --name liteorm-mssql -e 'ACCEPT_EULA=1' -e 'MSSQL_SA_PASSWORD=Password123!' -p {{ mssql_port }}:1433 mcr.microsoft.com/azure-sql-edge:latest >/dev/null
    echo "waiting for databases..."
    # Postgres/MySQL/MariaDB: host-side TCP connect on the mapped port. Robust
    # against the two-phase init of MySQL and MariaDB (the setup server runs
    # --skip-networking, so the mapped TCP port only opens once the real server
    # accepts connections).
    wait_tcp() {
        for _ in $(seq 1 240); do
            if (exec 3<>/dev/tcp/127.0.0.1/"$2") 2>/dev/null; then echo "  $1 ready on :$2"; return 0; fi
            sleep 0.5
        done
        echo "  $1 TIMEOUT on :$2"; return 1
    }
    # MSSQL accepts TCP before the engine is login-ready, so wait on its log line
    # ("SQL Server is now ready for client connections"); also fail fast on a crash.
    wait_mssql() {
        for _ in $(seq 1 240); do
            if docker logs liteorm-mssql 2>&1 | grep -qi "SQL Server is now ready for client connections"; then echo "  mssql ready on :{{ mssql_port }}"; return 0; fi
            if ! docker ps --filter name=liteorm-mssql --filter status=running -q | grep -q .; then
                echo "  mssql container exited:"; docker logs liteorm-mssql 2>&1 | tail -4; return 1
            fi
            sleep 1
        done
        echo "  mssql TIMEOUT"; return 1
    }
    wait_tcp postgres {{ pg_port }}
    wait_tcp mysql {{ mysql_port }}
    wait_tcp mariadb {{ mariadb_port }}
    wait_mssql

# SQLite runs always; the others via the DSNs. Run `just db-up` first. The
# Postgres backend has live tests of its own (LISTEN/NOTIFY, result formats),
# which run with the race detector because the Listener is used concurrently.

# Run the live tests: the Postgres package's, then the conformance suite.
test-live: test-live-postgres
    cd conformance && \
    LITEORM_PG_DSN="{{ pg_dsn }}" \
    LITEORM_MYSQL_DSN="{{ mysql_dsn }}" \
    LITEORM_MARIADB_DSN="{{ mariadb_dsn }}" \
    LITEORM_MSSQL_DSN="{{ mssql_dsn }}" \
    go test -count=1 -timeout 5m ./...

# Same, with the race detector (checkptr disabled — see test-race).
test-live-race: test-live-postgres
    cd conformance && \
    LITEORM_PG_DSN="{{ pg_dsn }}" \
    LITEORM_MYSQL_DSN="{{ mysql_dsn }}" \
    LITEORM_MARIADB_DSN="{{ mariadb_dsn }}" \
    LITEORM_MSSQL_DSN="{{ mssql_dsn }}" \
    go test -race -gcflags=all=-d=checkptr=0 -count=1 -timeout 10m ./...

# Run the Postgres package's own live tests, with the race detector.
test-live-postgres:
    cd dialect/postgres && LITEORM_PG_DSN="{{ pg_dsn }}" go test -race -count=1 -timeout 5m ./...

# Run the orm suite (conformance/ormsuite) against each backend in turn — SQLite,

# then the live servers. The suite picks its dialect from LITEORM_DIALECT.
test-ormsuite:
    cd conformance && go test -count=1 ./ormsuite/
    cd conformance && LITEORM_DIALECT=postgres LITEORM_PG_DSN="{{ pg_dsn }}" go test -count=1 ./ormsuite/
    cd conformance && LITEORM_DIALECT=mysql LITEORM_MYSQL_DSN="{{ mysql_dsn }}" go test -count=1 ./ormsuite/
    cd conformance && LITEORM_DIALECT=mariadb LITEORM_MARIADB_DSN="{{ mariadb_dsn }}" go test -count=1 ./ormsuite/
    cd conformance && LITEORM_DIALECT=mssql LITEORM_MSSQL_DSN="{{ mssql_dsn }}" go test -count=1 ./ormsuite/

# Remove the database containers (the Docker daemon is left running).
db-down:
    @docker rm -f liteorm-pg liteorm-mysql liteorm-mariadb liteorm-mssql >/dev/null 2>&1 || true
    @echo "db containers removed"

# Full CI parity: everything, in order.
ci: build test test-race lint vulncheck examples

# Clean test artifacts.
clean:
    @find . -name '*.test' -not -path './.*' -delete 2>/dev/null || true

# --- Release ---------------------------------------------------------------
# A release is lockstep: every publishable module (all workspace modules except
# examples/* and conformance) is tagged at VERSION, all at one commit. The
# recipe pins every intra-repo liteorm.org require to VERSION, tidies and checks
# every module, runs build/test/lint/examples, commits the go.mod changes and
# creates the tags in dependency order. It never pushes: it prints the one
# atomic push to run, after which `just release-verify VERSION` checks the
# published result. See dev/release.sh.
#
#   just release v1.2.3            pin, gate, commit, tag
#   just release-dry-run v1.2.3    pin and gate only; print what would run

# Prepare a lockstep release of every publishable module (never pushes).
release VERSION:
    @bash dev/release.sh {{ VERSION }}

# Run it on a scratch clone, or revert afterward with `git checkout -- .`.

# Pin and gate a release without committing or tagging.
release-dry-run VERSION:
    @bash dev/release.sh {{ VERSION }} -dry-run

# Run after pushing: from an empty module with GOWORK=off, `go get` every
# published module at VERSION, build an importer of each, `go install` commands.

# Check a pushed release resolves and builds for a consumer.
release-verify VERSION:
    @bash dev/release-verify.sh {{ VERSION }}
