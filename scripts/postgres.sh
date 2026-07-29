#!/usr/bin/env bash
set -euo pipefail

ROOT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
ACTION="${1:-ensure}"
ENV_FILE="${2:-.env}"

if [ ! -f "$ENV_FILE" ]; then
  echo "Missing env file: $ENV_FILE"
  echo "Create .env from .env.example, or run 'make worktree-env' and use .env.worktree."
  exit 1
fi

set -a
# shellcheck disable=SC1090
. "$ENV_FILE"
set +a

POSTGRES_DB="${POSTGRES_DB:-multica}"
POSTGRES_USER="${POSTGRES_USER:-multica}"
POSTGRES_PASSWORD="${POSTGRES_PASSWORD:-multica}"
POSTGRES_PORT="${POSTGRES_PORT:-5432}"
DATABASE_URL="${DATABASE_URL:-}"
MULTICA_POSTGRES_RUNTIME="${MULTICA_POSTGRES_RUNTIME:-docker}"
MULTICA_POSTGRES_CONTAINER_NAME="${MULTICA_POSTGRES_CONTAINER_NAME:-multica-postgres}"
MULTICA_POSTGRES_VOLUME="${MULTICA_POSTGRES_VOLUME:-multica-postgres-pg17}"
MULTICA_POSTGRES_IMAGE="${MULTICA_POSTGRES_IMAGE:-docker.io/pgvector/pgvector:pg17}"
MULTICA_POSTGRES_READY_TIMEOUT="${MULTICA_POSTGRES_READY_TIMEOUT:-60}"

export PGPASSWORD="$POSTGRES_PASSWORD"

db_host=""
db_port="$POSTGRES_PORT"
db_name="$POSTGRES_DB"

parse_database_url() {
  local rest authority hostport path port_part

  rest="${DATABASE_URL#*://}"
  rest="${rest%%\?*}"
  authority="${rest%%/*}"
  path="${rest#*/}"

  if [ "$authority" = "$rest" ]; then
    path=""
  fi

  hostport="${authority##*@}"

  if [[ "$hostport" == \[* ]]; then
    db_host="${hostport#\[}"
    db_host="${db_host%%]*}"
    port_part="${hostport#*\]}"
    if [[ "$port_part" == :* ]] && [ -n "${port_part#:}" ]; then
      db_port="${port_part#:}"
    fi
  else
    db_host="${hostport%%:*}"
    if [[ "$hostport" == *:* ]] && [ -n "${hostport##*:}" ]; then
      db_port="${hostport##*:}"
    fi
  fi

  if [ -n "$path" ]; then
    db_name="${path%%/*}"
  fi
}

if [ -n "$DATABASE_URL" ]; then
  parse_database_url
fi

is_local() {
  [ -z "$DATABASE_URL" ] || [ "$db_host" = "localhost" ] || [ "$db_host" = "127.0.0.1" ] || [ "$db_host" = "::1" ]
}

require_command() {
  local command_name="$1" install_hint="$2"
  if ! command -v "$command_name" >/dev/null 2>&1; then
    echo "Missing prerequisite: $command_name"
    echo "$install_hint"
    exit 1
  fi
}

apple_container_ids() {
  local scope="$1"
  if [ "$scope" = "all" ]; then
    container list --all --quiet
  else
    container list --quiet
  fi
}

apple_container_exists() {
  apple_container_ids all | grep -Fxq "$MULTICA_POSTGRES_CONTAINER_NAME"
}

apple_container_running() {
  apple_container_ids running | grep -Fxq "$MULTICA_POSTGRES_CONTAINER_NAME"
}

validate_apple_container_configuration() {
  local config_compact

  if ! config_compact="$(container inspect "$MULTICA_POSTGRES_CONTAINER_NAME" 2>/dev/null | tr -d '\\' | tr -d '[:space:]')"; then
    echo "Could not inspect existing Apple container '$MULTICA_POSTGRES_CONTAINER_NAME'."
    exit 1
  fi

  if ! grep -Fq "\"reference\":\"$MULTICA_POSTGRES_IMAGE\"" <<<"$config_compact" ||
    ! grep -Fq "\"PGDATA=/var/lib/postgresql/data/pgdata\"" <<<"$config_compact" ||
    ! grep -Fq "\"name\":\"$MULTICA_POSTGRES_VOLUME\"" <<<"$config_compact" ||
    ! grep -Fq '"containerPort":5432' <<<"$config_compact" ||
    ! grep -Fq '"hostAddress":"127.0.0.1"' <<<"$config_compact" ||
    ! grep -Fq "\"hostPort\":$db_port" <<<"$config_compact"; then
    echo "Existing Apple container '$MULTICA_POSTGRES_CONTAINER_NAME' does not match the selected local PostgreSQL configuration."
    echo "Expected image '$MULTICA_POSTGRES_IMAGE', volume '$MULTICA_POSTGRES_VOLUME', and 127.0.0.1:${db_port}:5432."
    echo "Choose the matching checkout env or migrate the data before replacing the existing container."
    exit 1
  fi
}

validate_apple_host() {
  local macos_major
  if [ "$(uname -s)" != "Darwin" ] || [ "$(uname -m)" != "arm64" ]; then
    echo "MULTICA_POSTGRES_RUNTIME=apple-container requires macOS on Apple silicon."
    exit 1
  fi
  macos_major="$(sw_vers -productVersion | cut -d. -f1)"
  if [ "$macos_major" -lt 26 ]; then
    echo "MULTICA_POSTGRES_RUNTIME=apple-container requires macOS 26 or newer."
    exit 1
  fi
}

apple_system_running() {
  local system_status
  system_status="$(container system status --format json 2>/dev/null || true)"
  grep -Eq '"status"[[:space:]]*:[[:space:]]*"running"' <<<"$system_status"
}

ensure_apple_system() {
  validate_apple_host
  require_command container "Install Apple's container CLI from https://github.com/apple/container/releases, then run: container system start"
  if ! apple_system_running; then
    echo "==> Starting Apple Container system service..."
    if ! container system start; then
      echo "Apple Container initialization failed. Run 'container system start' interactively once, then retry."
      exit 1
    fi
  fi
  if ! apple_system_running; then
    echo "Apple Container system service did not report a running state."
    exit 1
  fi
}

start_local_postgres() {
  case "$MULTICA_POSTGRES_RUNTIME" in
    docker)
      require_command docker "Install Docker with the Compose CLI plugin, or set MULTICA_POSTGRES_RUNTIME=apple-container on supported macOS hosts."
      echo "==> Ensuring shared PostgreSQL container is running on localhost:$db_port..."
      (cd "$ROOT_DIR" && docker compose up -d postgres)
      ;;
    apple-container)
      ensure_apple_system
      echo "==> Ensuring shared PostgreSQL container is running on localhost:$db_port..."
      if apple_container_exists; then
        validate_apple_container_configuration
        if ! apple_container_running; then
          container start "$MULTICA_POSTGRES_CONTAINER_NAME"
        fi
      else
        container run --detach \
          --name "$MULTICA_POSTGRES_CONTAINER_NAME" \
          --publish "127.0.0.1:${db_port}:5432" \
          --env "POSTGRES_DB=$POSTGRES_DB" \
          --env "POSTGRES_USER=$POSTGRES_USER" \
          --env "POSTGRES_PASSWORD=$POSTGRES_PASSWORD" \
          --env "PGDATA=/var/lib/postgresql/data/pgdata" \
          --volume "${MULTICA_POSTGRES_VOLUME}:/var/lib/postgresql/data" \
          "$MULTICA_POSTGRES_IMAGE"
      fi
      ;;
    *)
      echo "Unsupported MULTICA_POSTGRES_RUNTIME: $MULTICA_POSTGRES_RUNTIME"
      echo "Supported values: docker, apple-container"
      exit 1
      ;;
  esac
}

postgres_exec() {
  case "$MULTICA_POSTGRES_RUNTIME" in
    docker)
      (cd "$ROOT_DIR" && docker compose exec -T postgres "$@")
      ;;
    apple-container)
      container exec "$MULTICA_POSTGRES_CONTAINER_NAME" "$@"
      ;;
    *)
      echo "Unsupported MULTICA_POSTGRES_RUNTIME: $MULTICA_POSTGRES_RUNTIME" >&2
      return 1
      ;;
  esac
}

postgres_exec_stdin() {
  case "$MULTICA_POSTGRES_RUNTIME" in
    docker)
      (cd "$ROOT_DIR" && docker compose exec -T postgres "$@")
      ;;
    apple-container)
      container exec --interactive "$MULTICA_POSTGRES_CONTAINER_NAME" "$@"
      ;;
    *)
      echo "Unsupported MULTICA_POSTGRES_RUNTIME: $MULTICA_POSTGRES_RUNTIME" >&2
      return 1
      ;;
  esac
}

wait_until_ready() {
  local elapsed=0
  echo "==> Waiting for PostgreSQL to be ready..."
  until postgres_exec pg_isready -U "$POSTGRES_USER" -d postgres >/dev/null 2>&1; do
    sleep 1
    elapsed=$((elapsed + 1))
    if [ "$elapsed" -ge "$MULTICA_POSTGRES_READY_TIMEOUT" ]; then
      echo "PostgreSQL did not become ready within ${MULTICA_POSTGRES_READY_TIMEOUT}s."
      exit 1
    fi
  done
}

ensure_database() {
  local db_exists
  echo "==> Ensuring database '$POSTGRES_DB' exists..."
  db_exists="$(printf '%s\n' "SELECT 1 FROM pg_database WHERE datname = :'db_name'" | \
    postgres_exec_stdin psql -U "$POSTGRES_USER" -d postgres -v "db_name=$POSTGRES_DB" -Atq)"

  if [ "$db_exists" != "1" ]; then
    postgres_exec createdb -U "$POSTGRES_USER" "$POSTGRES_DB"
  fi
}

ensure_local() {
  start_local_postgres
  wait_until_ready
  ensure_database

  case "$MULTICA_POSTGRES_RUNTIME" in
    docker) echo "✓ PostgreSQL ready (local Docker). Database: $POSTGRES_DB" ;;
    apple-container) echo "✓ PostgreSQL ready (local Apple Container). Database: $POSTGRES_DB" ;;
  esac
}

ensure_remote() {
  echo "==> Remote database detected (host: $db_host). Skipping local container runtime."
  if command -v pg_isready >/dev/null 2>&1; then
    echo "==> Waiting for PostgreSQL at $db_host:$db_port to be ready..."
    until pg_isready -d "$DATABASE_URL" >/dev/null 2>&1; do
      sleep 1
    done
    echo "✓ PostgreSQL ready (remote: $db_host:$db_port). Database: $db_name"
  else
    echo "==> pg_isready not found. Skipping remote connectivity preflight."
    echo "✓ PostgreSQL configured (remote: $db_host:$db_port). Database: $db_name"
  fi
}

require_local() {
  if ! is_local; then
    echo "Refusing to $ACTION: DATABASE_URL points at a remote host."
    exit 1
  fi
}

case "$ACTION" in
  ensure)
    if is_local; then
      ensure_local
    else
      ensure_remote
    fi
    ;;
  up)
    require_local
    start_local_postgres
    wait_until_ready
    ;;
  down)
    require_local
    case "$MULTICA_POSTGRES_RUNTIME" in
      docker)
        require_command docker "Install Docker with the Compose CLI plugin."
        (cd "$ROOT_DIR" && docker compose down)
        ;;
      apple-container)
        validate_apple_host
        require_command container "Install Apple's container CLI from https://github.com/apple/container/releases."
        if apple_system_running; then
          if apple_container_running; then
            container stop "$MULTICA_POSTGRES_CONTAINER_NAME"
          fi
        else
          echo "✓ Apple Container system service is already stopped."
        fi
        ;;
      *)
        echo "Unsupported MULTICA_POSTGRES_RUNTIME: $MULTICA_POSTGRES_RUNTIME"
        exit 1
        ;;
    esac
    ;;
  reset)
    require_local
    ensure_local
    echo "==> Dropping and recreating database '$POSTGRES_DB'..."
    postgres_exec dropdb --force --if-exists -U "$POSTGRES_USER" "$POSTGRES_DB"
    postgres_exec createdb -U "$POSTGRES_USER" "$POSTGRES_DB"
    ;;
  exec)
    require_local
    shift 2
    if [ "$#" -eq 0 ]; then
      echo "Usage: $0 exec ENV_FILE COMMAND [ARG ...]" >&2
      exit 2
    fi
    postgres_exec "$@"
    ;;
  *)
    echo "Usage: $0 {ensure|up|down|reset|exec} [ENV_FILE] [COMMAND ...]" >&2
    exit 2
    ;;
esac
