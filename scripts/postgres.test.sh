#!/usr/bin/env bash
set -euo pipefail

ROOT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
TEST_DIR=""
BIN_DIR=""
CALLS_FILE=""
ENV_FILE=""
OUTPUT_FILE=""

# Each case owns its runtime configuration through its temporary env file.
# Do not let a caller such as scripts/check.sh leak its selected runtime into
# the case that verifies Docker remains the default.
unset MULTICA_POSTGRES_RUNTIME
unset MULTICA_POSTGRES_CONTAINER_NAME
unset MULTICA_POSTGRES_VOLUME
unset MULTICA_POSTGRES_IMAGE
unset MULTICA_POSTGRES_READY_TIMEOUT

cleanup() {
  if [ -n "$TEST_DIR" ] && [ -d "$TEST_DIR" ]; then
    rm -rf "$TEST_DIR"
  fi
}
trap cleanup EXIT

fail() {
  echo "postgres.test.sh: $*" >&2
  exit 1
}

setup_sandbox() {
  cleanup
  TEST_DIR="$(mktemp -d "${TMPDIR:-/tmp}/multica-postgres-test.XXXXXX")"
  BIN_DIR="$TEST_DIR/bin"
  CALLS_FILE="$TEST_DIR/calls.log"
  ENV_FILE="$TEST_DIR/postgres.env"
  OUTPUT_FILE="$TEST_DIR/output.log"
  mkdir -p "$BIN_DIR"
  : >"$CALLS_FILE"
}

write_apple_env() {
  cat >"$ENV_FILE" <<'EOF'
MULTICA_POSTGRES_RUNTIME=apple-container
POSTGRES_DB=multica_feature
POSTGRES_USER=multica
POSTGRES_PASSWORD=multica
POSTGRES_PORT=5433
DATABASE_URL=postgres://multica:multica@localhost:5433/multica_feature?sslmode=disable
EOF
}

write_docker_env() {
  cat >"$ENV_FILE" <<'EOF'
POSTGRES_DB=multica_feature
POSTGRES_USER=multica
POSTGRES_PASSWORD=multica
POSTGRES_PORT=5432
DATABASE_URL=postgres://multica:multica@localhost:5432/multica_feature?sslmode=disable
EOF
}

stub_supported_apple_host() {
  cat >"$BIN_DIR/uname" <<'EOF'
#!/usr/bin/env bash
case "${1:-}" in
  -s) echo Darwin ;;
  -m) echo arm64 ;;
  *) echo Darwin ;;
esac
EOF
  cat >"$BIN_DIR/sw_vers" <<'EOF'
#!/usr/bin/env bash
echo 26.5
EOF
  chmod +x "$BIN_DIR/uname" "$BIN_DIR/sw_vers"
}

forbid_docker() {
  cat >"$BIN_DIR/docker" <<'EOF'
#!/usr/bin/env bash
echo "docker must not be used for the Apple Container runtime" >&2
exit 99
EOF
  chmod +x "$BIN_DIR/docker"
}

run_successfully() {
  local action="$1" failure_message="$2"
  if ! PATH="$BIN_DIR:/usr/bin:/bin" MULTICA_TEST_CALLS="$CALLS_FILE" \
    bash "$ROOT_DIR/scripts/postgres.sh" "$action" "$ENV_FILE" >"$OUTPUT_FILE" 2>&1; then
    cat "$OUTPUT_FILE" >&2
    fail "$failure_message"
  fi
}

assert_call() {
  local expected="$1" failure_message="$2"
  grep -Fxq "$expected" "$CALLS_FILE" || {
    cat "$CALLS_FILE" >&2
    fail "$failure_message"
  }
}

assert_output() {
  local expected="$1" failure_message="$2"
  grep -Fq "$expected" "$OUTPUT_FILE" || {
    cat "$OUTPUT_FILE" >&2
    fail "$failure_message"
  }
}

test_apple_runtime_starts_an_existing_container() {
  setup_sandbox
  write_apple_env
  stub_supported_apple_host
  forbid_docker
  cat >"$BIN_DIR/container" <<'EOF'
#!/usr/bin/env bash
set -euo pipefail
printf '%s\n' "$*" >>"$MULTICA_TEST_CALLS"
case "$*" in
  "system status --format json") printf '%s\n' '{"status":"running"}' ;;
  "list --all --quiet") printf '%s\n' multica-postgres ;;
  "list --quiet") ;;
  "inspect multica-postgres")
    printf '%s\n' '{"configuration":{"image":{"reference":"docker.io/pgvector/pgvector:pg17"},"initProcess":{"environment":["PGDATA=/var/lib/postgresql/data/pgdata"]},"mounts":[{"type":{"volume":{"name":"multica-postgres-pg17"}}}],"publishedPorts":[{"containerPort":5432,"hostAddress":"127.0.0.1","hostPort":5433}]}}'
    ;;
  "start multica-postgres") ;;
  "exec multica-postgres pg_isready -U multica -d postgres") ;;
  "exec --interactive multica-postgres psql "*)
    grep -Fq "datname = :'db_name'" || exit 3
    printf '%s\n' 1
    ;;
  *) echo "unexpected container command: $*" >&2; exit 2 ;;
esac
EOF
  chmod +x "$BIN_DIR/container"

  run_successfully ensure "Apple Container ensure failed"
  assert_call "start multica-postgres" "stopped Apple container was not started"
  assert_output "PostgreSQL ready (local Apple Container)" "Apple Container readiness was not reported"
}

test_apple_runtime_rejects_an_unsupported_host() {
  local status
  setup_sandbox
  write_apple_env
  cat >"$BIN_DIR/uname" <<'EOF'
#!/usr/bin/env bash
case "${1:-}" in
  -s) echo Linux ;;
  -m) echo x86_64 ;;
  *) echo Linux ;;
esac
EOF
  cat >"$BIN_DIR/container" <<'EOF'
#!/usr/bin/env bash
printf '%s\n' "$*" >>"$MULTICA_TEST_CALLS"
EOF
  chmod +x "$BIN_DIR/uname" "$BIN_DIR/container"

  set +e
  PATH="$BIN_DIR:/usr/bin:/bin" MULTICA_TEST_CALLS="$CALLS_FILE" \
    bash "$ROOT_DIR/scripts/postgres.sh" ensure "$ENV_FILE" >"$OUTPUT_FILE" 2>&1
  status=$?
  set -e

  [ "$status" -ne 0 ] || fail "unsupported host unexpectedly accepted Apple Container runtime"
  [ ! -s "$CALLS_FILE" ] || {
    cat "$CALLS_FILE" >&2
    fail "Apple CLI was called before host capability validation"
  }
}

test_apple_runtime_creates_a_persistent_pgvector_container() {
  local run_call
  setup_sandbox
  write_apple_env
  stub_supported_apple_host
  forbid_docker
  cat >"$BIN_DIR/container" <<'EOF'
#!/usr/bin/env bash
set -euo pipefail
printf '%s\n' "$*" >>"$MULTICA_TEST_CALLS"
case "$*" in
  "system status --format json") printf '%s\n' '{"status":"running"}' ;;
  "list --all --quiet"|"list --quiet") ;;
  "run "*) ;;
  "exec multica-postgres pg_isready -U multica -d postgres") ;;
  "exec --interactive multica-postgres psql "*) grep -Fq "datname = :'db_name'" || exit 3 ;;
  "exec multica-postgres createdb -U multica multica_feature") ;;
  *) echo "unexpected container command: $*" >&2; exit 2 ;;
esac
EOF
  chmod +x "$BIN_DIR/container"

  run_successfully ensure "Apple Container creation failed"
  run_call="$(grep '^run ' "$CALLS_FILE")"
  [[ "$run_call" == *"--name multica-postgres"* ]] || fail "Apple container name is not stable"
  [[ "$run_call" == *"--publish 127.0.0.1:5433:5432"* ]] || fail "Apple container port is not loopback-bound"
  [[ "$run_call" == *"--env PGDATA=/var/lib/postgresql/data/pgdata"* ]] || fail "Apple container PGDATA does not avoid the volume root"
  [[ "$run_call" == *"--volume multica-postgres-pg17:/var/lib/postgresql/data"* ]] || fail "Apple container has no persistent named volume"
  [[ "$run_call" == *"docker.io/pgvector/pgvector:pg17" ]] || fail "Apple container does not use the pgvector 17 image"
  assert_call "exec multica-postgres createdb -U multica multica_feature" "target database was not created"
}

test_default_runtime_remains_docker() {
  setup_sandbox
  write_docker_env
  cat >"$BIN_DIR/docker" <<'EOF'
#!/usr/bin/env bash
set -euo pipefail
printf '%s\n' "$*" >>"$MULTICA_TEST_CALLS"
case "$*" in
  "compose up -d postgres") ;;
  "compose exec -T postgres pg_isready -U multica -d postgres") ;;
  "compose exec -T postgres psql "*)
    grep -Fq "datname = :'db_name'" || exit 3
    printf '%s\n' 1
    ;;
  *) echo "unexpected docker command: $*" >&2; exit 2 ;;
esac
EOF
  cat >"$BIN_DIR/container" <<'EOF'
#!/usr/bin/env bash
echo "Apple CLI must not be used by the default runtime" >&2
exit 99
EOF
  chmod +x "$BIN_DIR/docker" "$BIN_DIR/container"

  run_successfully ensure "default Docker ensure failed"
  assert_call "compose up -d postgres" "default runtime did not start Docker Compose PostgreSQL"
  assert_output "PostgreSQL ready (local Docker)" "Docker readiness was not reported"
}

test_apple_runtime_starts_an_unregistered_system_service() {
  setup_sandbox
  write_apple_env
  stub_supported_apple_host
  cat >"$BIN_DIR/container" <<'EOF'
#!/usr/bin/env bash
set -euo pipefail
printf '%s\n' "$*" >>"$MULTICA_TEST_CALLS"
case "$*" in
  "system status --format json")
    if [ -f "${MULTICA_TEST_CALLS}.started" ]; then
      printf '%s\n' '{"status":"running"}'
    else
      printf '%s\n' '{"status":"unregistered"}'
    fi
    ;;
  "system start") touch "${MULTICA_TEST_CALLS}.started" ;;
  "list --all --quiet"|"list --quiet"|"run "*) ;;
  "exec multica-postgres pg_isready -U multica -d postgres") ;;
  "exec --interactive multica-postgres psql "*)
    grep -Fq "datname = :'db_name'" || exit 3
    printf '%s\n' 1
    ;;
  *) echo "unexpected container command: $*" >&2; exit 2 ;;
esac
EOF
  chmod +x "$BIN_DIR/container"

  run_successfully ensure "Apple Container ensure failed for an unregistered system service"
  assert_call "system start" "unregistered Apple Container system service was not started"
}

test_apple_down_does_not_start_an_unregistered_system_service() {
  setup_sandbox
  write_apple_env
  stub_supported_apple_host
  cat >"$BIN_DIR/container" <<'EOF'
#!/usr/bin/env bash
set -euo pipefail
printf '%s\n' "$*" >>"$MULTICA_TEST_CALLS"
case "$*" in
  "system status --format json") printf '%s\n' '{"status":"unregistered"}' ;;
  *) echo "unexpected container command while stopping: $*" >&2; exit 2 ;;
esac
EOF
  chmod +x "$BIN_DIR/container"

  run_successfully down "Apple Container down failed for an already-stopped system service"
  ! grep -Fxq "system start" "$CALLS_FILE" || fail "Apple Container down started the system service"
}

test_apple_runtime_rejects_an_existing_container_with_the_wrong_port() {
  local status
  setup_sandbox
  write_apple_env
  stub_supported_apple_host
  forbid_docker
  cat >"$BIN_DIR/container" <<'EOF'
#!/usr/bin/env bash
set -euo pipefail
printf '%s\n' "$*" >>"$MULTICA_TEST_CALLS"
case "$*" in
  "system status --format json") printf '%s\n' '{"status":"running"}' ;;
  "list --all --quiet"|"list --quiet") printf '%s\n' multica-postgres ;;
  "inspect multica-postgres")
    printf '%s\n' '{"configuration":{"image":{"reference":"docker.io/pgvector/pgvector:pg17"},"initProcess":{"environment":["PGDATA=/var/lib/postgresql/data/pgdata"]},"mounts":[{"type":{"volume":{"name":"multica-postgres-pg17"}}}],"publishedPorts":[{"containerPort":5432,"hostAddress":"127.0.0.1","hostPort":5444}]}}'
    ;;
  "exec multica-postgres pg_isready -U multica -d postgres") ;;
  "exec --interactive multica-postgres psql "*) printf '%s\n' 1 ;;
  *) echo "unexpected container command: $*" >&2; exit 2 ;;
esac
EOF
  chmod +x "$BIN_DIR/container"

  set +e
  PATH="$BIN_DIR:/usr/bin:/bin" MULTICA_TEST_CALLS="$CALLS_FILE" \
    bash "$ROOT_DIR/scripts/postgres.sh" ensure "$ENV_FILE" >"$OUTPUT_FILE" 2>&1
  status=$?
  set -e

  [ "$status" -ne 0 ] || fail "mismatched Apple container configuration was accepted"
  assert_output "does not match the selected local PostgreSQL configuration" "configuration mismatch was not explained"
  ! grep -Fq "exec multica-postgres" "$CALLS_FILE" || fail "mismatched Apple container was used"
}

test_exec_rejects_an_unknown_runtime() {
  local status
  setup_sandbox
  cat >"$ENV_FILE" <<'EOF'
MULTICA_POSTGRES_RUNTIME=unknown
DATABASE_URL=postgres://multica:multica@localhost:5432/multica_feature?sslmode=disable
EOF

  set +e
  PATH="$BIN_DIR:/usr/bin:/bin" \
    bash "$ROOT_DIR/scripts/postgres.sh" exec "$ENV_FILE" psql -V >"$OUTPUT_FILE" 2>&1
  status=$?
  set -e

  [ "$status" -ne 0 ] || fail "exec silently accepted an unknown PostgreSQL runtime"
  assert_output "Unsupported MULTICA_POSTGRES_RUNTIME: unknown" "exec did not explain the unknown runtime"
}

test_apple_runtime_starts_an_existing_container
test_apple_runtime_rejects_an_unsupported_host
test_apple_runtime_creates_a_persistent_pgvector_container
test_default_runtime_remains_docker
test_apple_runtime_starts_an_unregistered_system_service
test_apple_down_does_not_start_an_unregistered_system_service
test_apple_runtime_rejects_an_existing_container_with_the_wrong_port
test_exec_rejects_an_unknown_runtime
echo "postgres.test.sh: PASS"
