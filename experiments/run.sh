#!/usr/bin/env bash
# Runs the PixelCanvas experiments.
#
#   experiments/run.sh exp1|exp2|exp3|exp4|all
#
# Two ways to run:
#   SERVER_HOST=<ip> (AWS): run this on the load generator. Every run restarts the docker compose stack
#     (Redis + Nginx + servers) on SERVER_HOST over SSH and the load tester connects through Nginx.
#   no SERVER_HOST (laptop): exp1 runs the compose stack locally; exp2-4 run Redis in Docker and the
#     servers as local processes. Numbers are only good for checking the script works.
#
# Env: CLIENTS (200), DURATION (20s), REPEAT (1), SERVERS (2, for exp2-4), OUT (results),
#      SSH_KEY (~/.ssh/labsuser.pem), SSH_USER (ec2-user), REMOTE_DIR (Pixelcanvas),
#      REMOTE_CHECKOUT (1; 0 = server box already has the code, e.g. copied with rsync),
#      REDIS_PORT (6390), BASE_PORT (8090) for local process mode
# Each run writes OUT/<exp>/<run>.json and .csv; then experiments/summarize.py OUT makes the tables.
set -uo pipefail

ROOT="$(cd "$(dirname "$0")/.." && pwd)"
CLIENTS="${CLIENTS:-200}"
DURATION="${DURATION:-20s}"
REPEAT="${REPEAT:-1}"
SERVERS="${SERVERS:-2}"
OUT="${OUT:-$ROOT/results}"
SERVER_HOST="${SERVER_HOST:-}"
SSH_KEY="${SSH_KEY:-$HOME/.ssh/labsuser.pem}"
SSH_USER="${SSH_USER:-ec2-user}"
REMOTE_DIR="${REMOTE_DIR:-Pixelcanvas}"
REMOTE_CHECKOUT="${REMOTE_CHECKOUT:-1}"
REDIS_PORT="${REDIS_PORT:-6390}"
BASE_PORT="${BASE_PORT:-8090}"
BIN="$ROOT/experiments/bin"
REDIS_CONTAINER=pixelcanvas-exp-redis
LOCAL_COMPOSE=(docker compose -f "$ROOT/docker-compose.yml" -p pixelcanvas-exp)
STACK="" # what is running: compose | procs | ""
PIDS=()

log() { echo "[$(date +%H:%M:%S)] $*" >&2; }

remote() {
  ssh -i "$SSH_KEY" -o BatchMode=yes -o StrictHostKeyChecking=accept-new "$SSH_USER@$SERVER_HOST" "cd $REMOTE_DIR && $*"
}

# go build, or inside the golang image when Go isn't installed (the load generator)
gobuild() {
  if command -v go >/dev/null; then
    (cd "$ROOT" && CGO_ENABLED=0 go build -o "$@")
  else
    docker run --rm -v "$ROOT:/src" -w /src -e CGO_ENABLED=0 golang:1.27-alpine go build -buildvcs=false -o "$@"
  fi
}

build() {
  mkdir -p "$BIN" "$OUT/logs"
  gobuild experiments/bin/loadtest ./cmd/loadtest || exit 1
  if [[ -n $SERVER_HOST ]]; then
    local checkout=""
    if [[ $REMOTE_CHECKOUT == 1 ]]; then
      local rev
      rev="$(git -C "$ROOT" rev-parse HEAD)"
      checkout="git fetch -q origin && git checkout -q --detach $rev && "
      log "server box: checking out $rev"
    fi
    log "server box: building images"
    remote "${checkout}docker compose build -q" \
      >>"$OUT/logs/compose.log" 2>&1 || { echo "remote build failed (see $OUT/logs/compose.log)" >&2; exit 1; }
  else
    gobuild experiments/bin/server . || exit 1
  fi
}

# ---- compose stack (remote or local): Nginx in front of N servers, 1 CPU each ----

host() { echo "${SERVER_HOST:-localhost}"; }

# compose_up <servers> <conflict_mode> <batch_ms>
compose_up() {
  if [[ -n $SERVER_HOST ]]; then
    remote "docker compose down -v -t 2 >/dev/null 2>&1; CONFLICT_MODE=$2 BROADCAST_BATCH_MS=$3 docker compose up -d --scale server=$1" \
      >>"$OUT/logs/compose.log" 2>&1 || exit 1
  else
    "${LOCAL_COMPOSE[@]}" down -v -t 2 >/dev/null 2>&1
    CONFLICT_MODE="$2" BROADCAST_BATCH_MS="$3" "${LOCAL_COMPOSE[@]}" up -d --build --scale server="$1" \
      >>"$OUT/logs/compose.log" 2>&1 || exit 1
  fi
  STACK=compose
  until curl -sf "http://$(host)/api/chunks" >/dev/null; do sleep 0.2; done
  sleep 6 # nginx re-resolves "server" every 5s; wait until it sees every replica
}

compose_down() {
  if [[ -n $SERVER_HOST ]]; then
    remote "docker compose down -v -t 2"
  else
    "${LOCAL_COMPOSE[@]}" down -v -t 2
  fi >>"$OUT/logs/compose.log" 2>&1
}

compose_kill_one() {
  if [[ -n $SERVER_HOST ]]; then
    remote 'docker kill $(docker compose ps -q server | head -n1)'
  else
    docker kill "$("${LOCAL_COMPOSE[@]}" ps -q server | head -n1)"
  fi >>"$OUT/logs/compose.log" 2>&1 || log "kill failed: see $OUT/logs/compose.log"
}

# ---- local processes: Redis in Docker, servers on BASE_PORT, BASE_PORT+1, ... ----

start_redis() {
  docker rm -f "$REDIS_CONTAINER" >/dev/null 2>&1
  docker run -d --rm --name "$REDIS_CONTAINER" -p "$REDIS_PORT:6379" redis:7 >/dev/null || exit 1
  until docker exec "$REDIS_CONTAINER" redis-cli ping >/dev/null 2>&1; do sleep 0.2; done
}

# procs_up <servers> <conflict_mode> <batch_ms>
procs_up() {
  [[ -z $(docker ps -q -f name="$REDIS_CONTAINER") ]] && start_redis
  docker exec "$REDIS_CONTAINER" redis-cli FLUSHALL >/dev/null
  PIDS=()
  for ((i = 0; i < $1; i++)); do
    local port=$((BASE_PORT + i))
    GIN_MODE=release REDIS_ADDR="localhost:$REDIS_PORT" PORT=$port SERVER_ID="s$((i + 1))" \
      CONFLICT_MODE="$2" BROADCAST_BATCH_MS="$3" "$BIN/server" >"$OUT/logs/server-$port.log" 2>&1 &
    PIDS+=($!)
  done
  STACK=procs
  for ((i = 0; i < $1; i++)); do
    until curl -sf "http://localhost:$((BASE_PORT + i))/api/chunks" >/dev/null; do sleep 0.1; done
  done
}

procs_down() {
  for pid in ${PIDS[@]+"${PIDS[@]}"}; do kill "$pid" 2>/dev/null; done
  wait ${PIDS[@]+"${PIDS[@]}"} 2>/dev/null
  PIDS=()
}

# ---- one interface for the experiments ----

# up <servers> <conflict_mode> <batch_ms> [compose]: compose is forced for exp1, and always used on AWS
up() {
  if [[ -n $SERVER_HOST || ${4:-} == compose ]]; then compose_up "$1" "$2" "$3"; else procs_up "$1" "$2" "$3"; fi
}

down() {
  case "$STACK" in
  compose) compose_down ;;
  procs) procs_down ;;
  esac
  STACK=""
}

kill_one() {
  case "$STACK" in
  compose) compose_kill_one ;;
  procs) kill -9 "${PIDS[$((${#PIDS[@]} - 1))]}" 2>/dev/null ;;
  esac
}

targets() {
  if [[ $STACK == compose ]]; then
    echo "ws://$(host)/ws"
  else
    local urls=()
    for ((i = 0; i < ${#PIDS[@]}; i++)); do urls+=("ws://localhost:$((BASE_PORT + i))/ws"); done
    (IFS=,; echo "${urls[*]}")
  fi
}

# loadtest <out_file_without_ext> <extra loadtest flags...>
loadtest() {
  local out="$1"; shift
  mkdir -p "$(dirname "$out")"
  "$BIN/loadtest" -servers "$(targets)" -clients "$CLIENTS" -duration "$DURATION" \
    -json "$out.json" -csv "$out.csv" "$@" 2>>"$OUT/logs/loadtest.log" | grep -E "^(rate|converged|  echo)" >&2
}

# Experiment 1: 1, 2 and 4 servers behind Nginx at increasing load
exp1() {
  for r in $(seq "$REPEAT"); do
    for n in 1 2 4; do
      for rate in 1 2 3 5; do
        log "exp1 servers=$n rate=$rate (run $r)"
        up "$n" sequencer 0 compose
        loadtest "$OUT/exp1/servers${n}_rate${rate}_r$r" -rate "$rate"
        down
      done
    done
  done
}

# Experiment 2: sequencer vs lww under different contention. hot=0 means writes spread over the chunk.
exp2() {
  for r in $(seq "$REPEAT"); do
    for mode in sequencer lww; do
      for hot in 1 4 64 0; do
        for rate in 1 2; do
          log "exp2 mode=$mode hot=$hot rate=$rate (run $r)"
          up "$SERVERS" "$mode" 0
          loadtest "$OUT/exp2/${mode}_hot${hot}_rate${rate}_r$r" -hot "$hot" -rate "$rate"
          down
        done
      done
    done
  done
}

# Experiment 3: immediate vs batched broadcast at light, medium and heavy load
exp3() {
  for r in $(seq "$REPEAT"); do
    for batch in 0 5 10 25 50; do
      for rate in 1 3 5; do
        log "exp3 batch=${batch}ms rate=$rate (run $r)"
        up "$SERVERS" sequencer "$batch"
        loadtest "$OUT/exp3/batch${batch}_rate${rate}_r$r" -rate "$rate"
        down
      done
    done
  done
}

# Experiment 4: kill one server a third of the way in; its clients reconnect to the others
exp4() {
  local secs=${DURATION%s}
  local kill_at=$((secs / 3))
  for r in $(seq "$REPEAT"); do
    for mode in sequencer lww; do
      log "exp4 mode=$mode kill 1 of $SERVERS servers at ${kill_at}s (run $r)"
      up "$SERVERS" "$mode" 0
      loadtest "$OUT/exp4/${mode}_kill_r$r" -rate 2 -sample 100ms -settle 30s &
      local lt=$!
      sleep $((kill_at + 1)) # +1: the load tester connects before drawing starts
      kill_one
      wait "$lt"
      down
    done
  done
}

main() {
  local which="${1:-}"
  case "$which" in exp1 | exp2 | exp3 | exp4 | all) ;; *)
    echo "usage: $0 exp1|exp2|exp3|exp4|all" >&2
    exit 1
    ;;
  esac
  if ((SERVERS < 2)) && [[ $which == exp4 || $which == all ]]; then
    echo "exp4 needs SERVERS >= 2" >&2
    exit 1
  fi
  trap 'down; docker rm -f "$REDIS_CONTAINER" >/dev/null 2>&1' EXIT
  if command -v caffeinate >/dev/null; then caffeinate -ims -w $$ & fi # macOS: sleeping mid-run ruins the numbers
  build
  ulimit -n 65535 2>/dev/null || ulimit -n 10240 2>/dev/null
  log "clients=$CLIENTS duration=$DURATION servers=$SERVERS repeat=$REPEAT host=$(host) -> $OUT"
  if [[ $which == all ]]; then exp1; exp2; exp3; exp4; else "$which"; fi
  log "done; summarize with: python3 experiments/summarize.py $OUT"
}

main "$@"
