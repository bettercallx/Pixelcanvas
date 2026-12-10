# Pixelcanvas

A distributed collaborative pixel canvas

## Architecture

![System Architecture](Assets/architecture.png)

The canvas is infinite, split into square chunks (`ChunkSize` in `chunk.go`, 16×16; the browser and load tester read it from `GET /api/config`). Each chunk is one Redis key (3 bytes RGB per pixel).

### Pixel flow

```
browser --WebSocket--> server (handleMessage)
  -> ConflictResolver: Lua script in Redis, atomic: check chunk open, stamp/compare order, write, log to canvas events
  -> Publish pixels
  -> every subscriber -> hub -> its browsers
```

## Run locally

```
docker run -d --name redis -p 6379:6379 redis:7
go run .                          # :8080
PORT=8081 SERVER_ID=s2 go run .   # second server
go test ./...                     # uses in-memory miniredis
TEST_REDIS_ADDR=localhost:6390 go test ./...   # same tests on a real, throwaway Redis (they FLUSHDB it)
```

Config is via env vars: `PORT`, `SERVER_ID`, `REDIS_ADDR`, `MAX_CHUNKS`, `CHUNK_POLICY` (adjacent|free), `BROADCAST_MODE` (global), `CONFLICT_MODE` (sequencer|lww), `BROADCAST_BATCH_MS` (0 = send each event at once; >0 = each client gets one `{"type":"batch","events":[...]}` frame per interval).

## Run with Docker (Redis + N servers + Nginx)

```
docker compose up --build --scale server=4  # Nginx on :80, one CPU per server
CONFLICT_MODE=lww BROADCAST_BATCH_MS=50 docker compose up --build --scale server=2
go run ./cmd/loadtest -servers ws://localhost/ws -clients 200
```

Run `docker stop redis` first if the Redis from "Run locally" is up.

## Metrics

`docker compose --profile monitoring up --build --scale server=2` also starts Prometheus (:9090) and
Grafana (:3000, Prometheus already added as a data source). On EC2 the profile is on by default.

Each server serves `/metrics` (blocked at Nginx). Every series has a `server_id` label.

| metric | what |
|---|---|
| `pixelcanvas_connections` | open WebSockets |
| `pixelcanvas_writes_total{result}` | pixel writes: `applied`, `stale` (lww lost to a newer write), `rejected`, `error` |
| `pixelcanvas_broadcast_delay_seconds` | write accepted (on any server) to queued for this server's clients; 1 ms resolution |
| `pixelcanvas_redis_seconds{op}` | Redis latency for `apply` (the write) and `publish` |
| `pixelcanvas_messages_sent_total` | frames queued to clients |
| `pixelcanvas_batch_events` | events per batch frame |
| `pixelcanvas_slow_clients_dropped_total` | clients dropped for a full send buffer |

### Live stats panel

The **Stats** button (top left of the page) opens a panel with players online, pixels/s, frames/s, p50/p95/p99 latencies, write results and a per-server table, refreshed every 2 s while it is open.

Browsers can't read `/metrics` (blocked at Nginx, one replica each), so `GET /api/stats` asks Prometheus (`PROMETHEUS_URL`, set to `http://prometheus:9090` in `docker-compose.yml`) and returns one JSON summary, cached for 1 s however many tabs are open. Without `--profile monitoring` it answers 503 and the panel says how to start Prometheus. Locally: `PROMETHEUS_URL=http://localhost:9090 go run .`. Queries are in `stats.go`.

## Deployment

see [infra/README.md](infra/README.md)

## Conflict resolution

Two servers can write the same pixel at once. Redis applies them in one order, but each server publishes its own event, so clients can get the two messages in the opposite order. Every pixel event carries an ordering stamp, and **clients keep a pixel event only if it supersedes the one they have** (`Supersedes` in `conflict.go`):

| `CONFLICT_MODE` | stamp | rule |
|---|---|---|
| `sequencer` (default) | `seq`: Redis `INCR canvas:seq` inside the write script | bigger `seq` wins |
| `lww` | `lamport` + `server_id`: each server's Lamport clock, advanced on every event it hears over Pub/Sub | bigger `(lamport, server_id)` wins; Redis also refuses to store a write whose stamp is not bigger than the pixel's stored one (`canvas:clock:cx:cy`) |

- Sequencer: one central place decides a total order; clients converge to exactly Redis' apply order.
- LWW: the result doesn't depend on the order writes arrive (a per-pixel LWW register, a simple CRDT). A write that arrives with an older stamp than the stored one is dropped (no broadcast, no log entry). `SERVER_ID` must be unique per server in this mode.
- `GET /api/chunk/:cx/:cy` returns `X-Canvas-Seq`. In sequencer mode, a client that loads a chunk should ignore pixel events with `seq` at or below that number, because they're already in the bytes.
- Rollback in lww mode: pixels it restores need fresh stamps, bigger than the ones stored, or the restore writes will be dropped.

## Load testing

`cmd/loadtest` opens many WebSocket clients, has each draw at a fixed rate, then checks that every client's canvas matches Redis.

```
go run ./cmd/loadtest -servers ws://localhost:8080/ws,ws://localhost:8081/ws -clients 200 -rate 1 -duration 30s
go run ./cmd/loadtest -hot 1 ...            # every write hits one pixel (worst-case contention)
go run ./cmd/loadtest -json out.json -csv series.csv ...
go run ./cmd/loadtest -rollback-at 4s -redis localhost:6379 ...   # undo everything drawn in the first 4s, mid-test
```

- Clients are spread round-robin across `-servers`. Writes go anywhere in `-region` (default chunk 0,0), or only to `-hot` pixels.
- Reports echo latency (sender gets its own pixel back), delivery latency (any client gets it), writes/s, deliveries/s, disconnects/reconnects, and convergence. `not_echoed` counts writes that never came back: rejected as stale in lww mode, or lost.
- `-csv` writes a time series (every `-sample`, default 1s) of sent/echoed/received per second, disconnects and connected clients, which is useful for watching recovery when a server is killed.
- With `-reconnect` (on by default), a dropped client moves to the next server and reloads the region over HTTP. Clients also reload when they get a `rollback` message.
- Handles batched broadcasts and reports events per frame.
- Exits with status 2 if any client didn't converge. Raise `ulimit -n` for large `-clients`.

## API

| | |
|---|---|
| `GET /api/chunks` | open chunks `[{"cx":0,"cy":0}]` |
| `GET /api/chunk/:cx/:cy` | raw RGB bytes of one chunk |
| `POST /api/chunks` `{"cx":1,"cy":0}` | open a chunk (201 / 403 / 409 / 507) |
| `GET /ws` | WebSocket |

WebSocket messages are JSON with a `type`:
- send: `{"type":"pixel","x":10,"y":-3,"color":"#ff8800"}`
- receive: `pixel` (same fields + `user_id`, `timestamp`, and `seq` or `lamport`/`server_id`), `chunk_added`, `error`

## Adding rollback

Every change is in the Redis Stream `canvas:events`:

```
<id>  type=pixel x=10 y=10 color=#0000ff prev_color=#ff0000 user_id=... timestamp=... seq=42   (or lamport=17 server_id=s1)
<id>  type=chunk_added cx=0 cy=1
```

Read it with `NewEventLog(rdb).Range(...)` / `.RevRange(...)` in `eventlog.go`.

The stream ID is the global sequence number. Order by it, not by `timestamp`.

Each entry has both `color` and `prev_color`, so either rollback style works:
- Replay (planned): start from the nearest snapshot and apply `color` forward up to the target ID. Snapshots are not built yet.
- Reverse undo: walk newest first and set each pixel back to `prev_color`.

## Tech Stack
- Go + Gin
- WebSocket (gorilla/websocket)
- Redis (state + Pub/Sub + Streams)
- Nginx (load balancer)

## Team
- Xiang Li
- Alexandra Descoteaux
- William Beeker
