# Pixelcanvas

A shared pixel canvas that many people draw on at once in the browser, served by several Go servers behind a load balancer.

<img src="Assets/canvas.png" alt="PixelCanvas in the browser" width="700">

We built it to study the problems that appear once a real-time app runs on more than one server:

- **Ordering concurrent writes.** Two people paint the same pixel through different servers at the same time. We compare a central Redis sequence number with Lamport-clock last-writer-wins.
- **Fan-out.** Every pixel goes to every connected browser. We measure how far that scales with more servers, and whether batching broadcasts helps.
- **Failure.** When a server dies mid-session, its users have to reconnect and catch up without losing or garbling the canvas.
- **History.** Every change is logged, so an admin can roll the whole canvas back to an earlier point.

The stack is Go (Gin, gorilla/websocket), Redis (Lua scripts, Pub/Sub, Streams), Nginx, Docker Compose, Terraform on AWS EC2, and Prometheus with Grafana. A load tester in `cmd/loadtest` drives the experiments.

## Submission

| graded part | where |
|---|---|
| Code | this repository: the server is the Go package at the root, the browser client is in `web/`, and the load tester is in `cmd/loadtest/`. Commit and PR history show how it was built. |
| Project management | [docs/project-management.md](docs/project-management.md) |
| Experiments report (PDF) | [PixelCanvas_ Experiments Report.pdf](PixelCanvas_%20Experiments%20Report.pdf) |
| Slides (PDF) | [docs/PixelCanvas_newest.pdf](docs/PixelCanvas_newest.pdf) |
| Community engagement | [Piazza post](https://piazza.com/class/mtjky38bxxi60o/post/1192) |

## Architecture

![System Architecture](Assets/architecture.png)

The canvas is infinite, split into square chunks (`ChunkSize` in `chunk.go`, 16×16; the browser and load tester read it from `GET /api/config`). Each chunk is one Redis key (3 bytes RGB per pixel).

Servers keep no canvas state. Redis holds the canvas, decides the order of writes, fans events out to every server (Pub/Sub) and logs every change (Stream).

### Drawing a pixel

The sender draws its pixel only when the broadcast comes back, so every browser applies writes in Redis' order.

```mermaid
sequenceDiagram
    participant B1 as Browser A
    participant N as Nginx
    participant S1 as Server 1
    participant R as Redis
    participant S2 as Server 2
    participant B2 as Browser B

    B1->>N: WS {"type":"pixel",x,y,color}
    N->>S1: forward (least_conn)
    Note over S1: readPump → handleMessage<br/>set user_id, timestamp
    S1->>R: EVAL Lua (atomic)
    Note over R: check rollback lock<br/>check chunk open<br/>INCR seq<br/>SETRANGE pixel<br/>XADD canvas:events
    R-->>S1: seq
    S1->>R: PUBLISH pixels {pixel, seq}
    R-->>S1: message
    R-->>S2: message
    S1->>B1: hub → writePump
    S2->>B2: hub → writePump
    Note over B1,B2: draw only if seq > stored seq
```

### Opening the page and reconnecting

The browser connects the WebSocket before loading chunks, so no event falls between the snapshot and the stream. Events that arrive while a chunk loads are queued, then replayed, skipping those already in the bytes (`seq` ≤ `X-Canvas-Seq`). Pub/Sub keeps no messages, so after a reconnect the browser reloads everything.

```mermaid
sequenceDiagram
    participant B as Browser
    participant S as Server
    participant R as Redis

    B->>S: GET /api/config
    S-->>B: {chunk_size: 16}
    B->>S: WS /ws (connect first)
    Note over B: events now arrive,<br/>queued in pending until chunk loads
    B->>S: GET /api/chunks
    S->>R: SMEMBERS canvas:v{N}:chunks
    S-->>B: [{0,0},{1,0}]
    par each chunk
        B->>S: GET /api/chunk/cx/cy
        S->>R: Lua: GET chunk bytes + GET canvas:seq (atomic)
        S-->>B: RGB bytes + X-Canvas-Seq: 100
    end
    Note over B: draw bytes, baseSeq = 100<br/>replay pending: skip seq ≤ 100, apply the rest

    Note over B,S: connection lost
    B-->>B: retry after 1s, 2s, 4s … max 10s
    B->>S: WS /ws (reconnect)
    Note over B: reload all chunks (Pub/Sub missed events are gone)
```

### Opening a chunk

Like pixels, the new chunk appears for the opener only when the `chunk_added` broadcast comes back.

```mermaid
sequenceDiagram
    participant B as Browser
    participant S as Server
    participant R as Redis
    participant O as Other browsers

    B->>S: POST /api/chunks {cx:1, cy:0}
    S->>R: policy: any neighbor open?
    alt not adjacent
        S-->>B: 403
    end
    S->>R: WATCH, check lock / open / count
    S->>R: MULTI: SET white chunk, SADD chunks, XADD chunk_added, EXEC
    alt full / already open / rollback
        S-->>B: 507 / 409 / error
    end
    S->>R: PUBLISH chunk_added
    R-->>S: to every server
    S-->>B: chunk_added
    S-->>O: chunk_added
    Note over B,O: addChunk → GET /api/chunk/1/0
```

Rollback has its own diagram under [Event log and rollback](#event-log-and-rollback).

## Run locally

```
docker run -d --name redis -p 6379:6379 redis:7
go run .                          # :8080
PORT=8081 SERVER_ID=s2 go run .   # second server
go test ./...                     # uses in-memory miniredis
TEST_REDIS_ADDR=localhost:6390 go test ./...   # same tests on a real, throwaway Redis (they FLUSHDB it)
```

Config is via env vars: `PORT`, `SERVER_ID`, `REDIS_ADDR`, `MAX_CHUNKS`, `CHUNK_POLICY` (adjacent|free), `BROADCAST_MODE` (global), `CONFLICT_MODE` (sequencer|lww), `BROADCAST_BATCH_MS` (0 = send each event at once; >0 = each client gets one `{"type":"batch","events":[...]}` frame per interval). `ADMIN_PASSWORD_HASH` and `SESSION_SECRET` switch on the admin login that history and rollback need; see [Admin login](#admin-login-history-and-rollback).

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

## Admin login (history and rollback)

Rolling the canvas back is admin-only. There is one account, username `admin`. Its password is stored only as a bcrypt hash in the environment: there is no user database.

### Set it up

1. Make the two values (type the password when asked; at least 12 characters):

   ```
   go run ./cmd/hashpw
   ```

   To keep the typed password hidden: `stty -echo; go run ./cmd/hashpw; stty echo`.

2. Copy `.env.example` to `.env` and paste in the two lines it printed. **Keep the single quotes around the hash**: it contains `$` characters, and Docker Compose would otherwise treat them as variables and corrupt the hash. `.env` is in `.gitignore`; never commit it.

   ```
   ADMIN_PASSWORD_HASH='$2a$10$...'
   SESSION_SECRET=<64 hex characters>
   ```

   Whatever hash is in a deployment's `.env` decides which password works there. Developers can share one hash (and its password); `SESSION_SECRET` can differ per environment, and should be different in production.

3. Start as usual. Docker Compose reads `.env` by itself:

   ```
   docker compose --profile monitoring up --build --scale server=2
   ```

   Without Docker: `set -a; source .env; set +a; go run .`

Then open `http://localhost/admin`, log in, and the **History** button appears at the top of the canvas page.

### History

The **History** button opens a bar at the bottom of the canvas page. Drag the slider, or use the arrow buttons or left/right keys, to see the canvas as it was after any of the last 2000 changes. It is a read-only preview: drawing is off while it is open, and nothing changes for other users.

**Restore this version** asks for a confirmation, then calls `POST /api/rollback` with the chosen event's id. That undoes everything after that point **for everyone**, and the undone changes can't be brought back. All open pages reload when the rollback is published. Esc or **Close** leaves History mode without changing anything.

- `GET /api/events?limit=N` (default 2000, max 10000) returns the recent log entries, oldest first (`history.go`). Each pixel entry has the colour before and after, so the page steps back and forth locally by repainting only the pixels that changed (`web/timeline.js`). Scrubbing never calls the server.
- The preview is a frozen copy taken when you open it. Changes made by other people while it is open aren't drawn; the bar counts them. Close and reopen to refresh.
- The slider only covers history since the last rollback. `ReverseUndoRollback` stops with an "unsupported event" error when a rollback marker lies between the target and now, so older points aren't offered.

### How the login works

- `POST /api/rollback` and `GET /api/events` need an admin session. Everything else (drawing, viewing, `/api/stats`) is unchanged and public.
- A login sets a signed cookie (`HttpOnly`, `SameSite=Strict`, valid for 4 hours, `Secure` when served over HTTPS). It is signed with `SESSION_SECRET`, so every server replica accepts it without sharing any state. `SESSION_SECRET` must be the same on all replicas of one deployment; compose passes the same value to each.
- A session can't be revoked early, only by changing `SESSION_SECRET` (which logs everybody out). Log out clears the cookie in that browser. Changing the password does not end existing sessions.
- After 5 failed logins from one address within a minute, further attempts get HTTP 429 for a minute. The count is kept per server replica, so with N replicas an attacker gets up to N times that.
- If `ADMIN_PASSWORD_HASH` is empty, admin is off: History and rollback are unavailable to everyone (HTTP 403), and the server logs that at startup. A hash that isn't valid bcrypt, or a `SESSION_SECRET` shorter than 32 characters, stops the server at startup with a message saying what's wrong.

### On AWS

`.env` isn't in git, so the instance has to be given it by hand. Steps: [infra/README.md](infra/README.md#admin-login-history-and-rollback).

### Limits

- **The site is served over plain HTTP.** The admin password and cookie cross the network unencrypted, so anyone on the path could read them. Use a password you use nowhere else, and avoid logging in over networks you don't trust, until Nginx serves HTTPS (which needs a domain name for a normal certificate).
- It is one shared account with no audit trail. The log doesn't record who rolled back.
- Rollbacks can't be undone.

### Tests

`go test -race -run 'Auth|Login|Verify|Session|Limiter' ./...` covers token signing and expiry, tampered tokens, and the guess limit. `go test -run History ./...` covers the history endpoint's conversion and limits. `node webtest/timeline.core.test.js` and `node webtest/timeline.ui.test.js` cover the History slider logic and the button gating. The rollback test logs in first and also checks that rollback without a session gets 401.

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

Two writes to the same pixel at the same moment, in each mode:

- **Sequencer:** both are stored and both are broadcast, with `seq` 5 and 6. The one that reached Redis last wins.
- **LWW:** the bigger stamp wins, whichever arrives first. The loser is dropped in Redis and never broadcast, so its sender never sees it.

```mermaid
sequenceDiagram
    participant B1 as Browser A
    participant S1 as Server s1 (clock 4)
    participant R as Redis
    participant S2 as Server s2 (clock 6)
    participant B2 as Browser B

    par same pixel, same moment
        B1->>S1: pixel red
        Note over S1: Tick → lamport 5
    and
        B2->>S2: pixel blue
        Note over S2: Tick → lamport 7
    end
    S2->>R: Lua: (7,s2) beats stored stamp?
    Note over R: yes → write blue,<br/>HSET clock = 7:s2, XADD
    R-->>S2: {1} won
    S1->>R: Lua: (5,s1) beats stored stamp?
    Note over R: no, 5 < 7 → nothing written
    R-->>S1: {0, "7:s2"}
    Note over S1: Observe(7): next Tick is 8<br/>ErrStaleWrite: no broadcast, no log
    S2->>R: PUBLISH {blue, lamport 7, server_id s2}
    R-->>S1: message → Observe(7)
    R-->>S2: message
    S1->>B1: blue
    S2->>B2: blue
    Note over B1: red is never echoed<br/>(loadtest counts it as not_echoed)
```

With a sequencer, red would have reached Redis last and won. LWW drops it instead, because s1's clock was behind, which is why exp2 shows lww dropping writes on a hot pixel. Equal Lamport values are broken by `server_id`, so every server and browser picks the same winner.

- Rollback writes the restored colours straight into a new canvas version, without going through conflict resolution, and keeps the stored lww stamps. Later writes are still compared against those stamps, and Lamport clocks only move forward, so new writes still win.

## Load testing

`cmd/loadtest` opens many WebSocket clients, has each draw at a fixed rate, then checks that every client's canvas matches Redis.

```
go run ./cmd/loadtest -servers ws://localhost:8080/ws,ws://localhost:8081/ws -clients 200 -rate 1 -duration 30s
go run ./cmd/loadtest -hot 1 ...            # every write hits one pixel (worst-case contention)
go run ./cmd/loadtest -json out.json -csv series.csv ...
ADMIN_PASSWORD=... go run ./cmd/loadtest -rollback-at 4s -redis localhost:6379 ...   # 4s in, undo everything this test drew
```

- Clients are spread round-robin across `-servers`. Writes go anywhere in `-region` (default chunk 0,0), or only to `-hot` pixels.
- Reports echo latency (sender gets its own pixel back), delivery latency (any client gets it), writes/s, deliveries/s, disconnects/reconnects, and convergence. `not_echoed` counts writes that never came back: rejected as stale in lww mode, or lost.
- `-csv` writes a time series (every `-sample`, default 1s) of sent/echoed/received per second, disconnects and connected clients, which is useful for watching recovery when a server is killed.
- With `-reconnect` (on by default), a dropped client moves to the next server and reloads the region over HTTP. Clients also reload when they get a `rollback` message.
- Handles batched broadcasts and reports events per frame.
- `-rollback-at` rolls back to the newest event in the log when the test starts, so draw something first on a fresh canvas. Rollback is admin-only: it logs in with `-admin-password` (default `$ADMIN_PASSWORD`).
- Exits with status 2 if any client didn't converge. Raise `ulimit -n` for large `-clients`.

## Experiments

`experiments/run.sh` runs the four experiments against the compose stack, on EC2 or a laptop, and `experiments/summarize.py` turns the results into tables and plots. How to run them: [experiments/README.md](experiments/README.md).

Results from EC2 (two c5.large instances, 200 clients, every setting run 3 times, commit `b49a087`) are in [results/summary.md](results/summary.md), with plots in [results/plots/](results/plots/). In short:

- **Scaling (exp1):** one server falls behind at about 400 writes/s and two at about 600. With four, p99 stays at 227 ms at 600 writes/s, where one server is at 3.5 s.
- **Conflict resolution (exp2):** latency is the same in both modes. With everyone on one pixel, lww drops 5–15% of writes because a newer write already won; the sequencer drops none.
- **Batching (exp3):** without batching, latency collapses above about 600 writes/s. With batching, median latency stays near the batch interval at every load tested.
- **Failover (exp4):** killing one of two servers drops its clients, which reconnect through Nginx in 123–149 ms (median). Every client still ends up matching Redis.

## API

| | |
|---|---|
| `GET /api/chunks` | open chunks `[{"cx":0,"cy":0}]` |
| `GET /api/chunk/:cx/:cy` | raw RGB bytes of one chunk |
| `POST /api/chunks` `{"cx":1,"cy":0}` | open a chunk (201 / 403 / 409 / 507) |
| `GET /api/config` | `{"chunk_size":N}` |
| `GET /api/stats` | live stats summary from Prometheus (503 without `--profile monitoring`) |
| `POST /api/rollback` `{"target_id":"<event id>"}` | admin only: restore the canvas to just after that event |
| `GET /api/events?limit=N` | admin only: recent events, for History |
| `POST /api/login`, `POST /api/logout`, `GET /api/me` | admin session, see [Admin login](#admin-login-history-and-rollback) |
| `GET /metrics` | Prometheus metrics, per server (blocked at Nginx) |
| `GET /ws` | WebSocket |

WebSocket messages are JSON with a `type`:
- send: `{"type":"pixel","x":10,"y":-3,"color":"#ff8800"}`
- receive:
  - `pixel`: the same fields, plus `user_id`, `timestamp`, and `seq` (sequencer) or `lamport`/`server_id` (lww)
  - `batch`: `{"type":"batch","events":[...]}`, the same messages in order, when `BROADCAST_BATCH_MS` > 0
  - `chunk_added`: `{"type":"chunk_added","cx":1,"cy":0}`
  - `rollback`: `{"type":"rollback","target_id":"..."}`; reload the canvas
  - `error`: `{"type":"error","message":"..."}`

## Event log and rollback

Every change is appended to the Redis Stream `canvas:events`:

```
<id>  type=pixel x=10 y=10 color=#0000ff prev_color=#ff0000 user_id=... timestamp=... seq=42   (or lamport=17 server_id=s1)
<id>  type=chunk_added cx=0 cy=1
<id>  type=rollback target_id=<id>
```

The stream ID gives the global order, so order by it, not by `timestamp`. `eventlog.go` reads it.

`POST /api/rollback` undoes everything after `target_id` (`rollback_reverse.go`):

1. It takes a Redis lock (`rollback_lock.go`), so only one rollback runs at a time. Pixel writes are refused with an error while it's held.
2. It copies the canvas into a new version (`canvas:v<N>:...`, `canvas_version.go`) and works on the copy, so readers never see a half-finished rollback.
3. It walks the log newest first, setting each pixel back to its `prev_color` and removing chunks that were added.
4. In one Redis script, it makes the copy the active version and appends a `rollback` event to the log.
5. It broadcasts `{"type":"rollback"}` and every client reloads the canvas.

The lock lives in Redis because the servers share nothing else. It is a lease (10 s, renewed every 3 s) so a crashed server can't freeze the canvas forever, and it holds a random token so a server whose lease ran out can't renew or release someone else's lock.

```mermaid
sequenceDiagram
    participant A as Admin browser
    participant S1 as Server 1
    participant R as Redis
    participant S2 as Server 2
    participant U as User browser

    A->>S1: POST /api/login (password)
    S1-->>A: signed session cookie
    A->>S1: POST /api/rollback {target_id} + cookie
    Note over S1: requireAdmin checks cookie signature

    S1->>R: SET canvas:rollback_lock token NX PX 10s
    R-->>S1: OK (else the rollback fails: one is already running)
    loop every 3s while working
        S1->>R: renew lock if token matches
    end

    U->>S2: draw pixel
    S2->>R: Lua: lock exists?
    R-->>S2: -1 (rejected)
    S2-->>U: error "canvas rollback is in progress"

    S1->>R: clone active v1 → staging v2
    S1->>R: XREVRANGE events newer than target
    loop each event, newest first
        alt pixel
            S1->>R: SETRANGE v2 pixel = prev_color
        else chunk_added
            S1->>R: DEL v2 chunk, SREM from v2 chunks
        end
    end

    S1->>R: Lua: token still mine? active still v1?<br/>SET active_version = v2, XADD rollback event
    alt success
        S1->>R: DEL lock (if token matches)
        S1->>R: PUBLISH pixels {"type":"rollback"}
        R-->>S1: message
        R-->>S2: message
        S2-->>U: rollback
        Note over U: toast + reload all chunks from v2
        S1-->>A: 200 rolled_back
    else any step failed (defer)
        S1->>R: discard staging v2
        S1->>R: DEL lock (if token matches)
        S1-->>A: 4xx / 500
    end
```

A rollback can't go back past an earlier rollback event (it stops with an "unsupported event" error), and it can't be undone.

## Tech Stack
- Go + Gin
- WebSocket (gorilla/websocket)
- Redis (state, Lua scripts, Pub/Sub, Streams)
- Nginx (load balancer)
- Docker Compose, Terraform on AWS EC2
- Prometheus + Grafana

## Team
- Xiang Li
- Alexandra Descoteaux
- William Beeker
