# Implementation notes

This file answers 4 questions:

how the system is put together?

where conflicts happen and how each is handled?

how rollback works step by step?

how the data stays consistent?

## 1. Overall structure

### Components

| component | job | code |
|---|---|---|
| Browser | draws the canvas, sends pixels over WebSocket, applies broadcasts | `web/app.js` |
| Nginx | the only public entry (:80); spreads HTTP and WebSocket connections over the servers (`least_conn`) | `nginx.conf` |
| Go servers ×N | check and forward requests; hold no canvas state | root package |
| Redis | the single source of truth: stores the canvas, decides the order of writes, fans events out to every server, logs every change | — |
| Prometheus + Grafana | collect metrics from every server | `monitoring/` |
| Load tester | many WebSocket clients, then checks every client matches Redis | `cmd/loadtest` |

### Inside one server

| part | job | code |
|---|---|---|
| `ConflictResolver` | writes a pixel: one atomic Lua script per write (sequencer or lww) | `conflict.go` |
| `Broadcaster` | publishes events to Redis Pub/Sub and receives everyone's events | `pubsub.go` |
| `Hub` | the clients connected to this server; one goroutine owns the list, others talk to it over channels | `hub.go` |
| `Client` | one WebSocket: `readPump` reads, `writePump` is the only writer | `client.go` |
| `ChunkPolicy` | may a new chunk open here? (`adjacent` or `free`) | `policy.go` |
| `Canvas` | chunk reads, opening chunks | `canvas.go` |
| `ReverseUndoRollback` | rollback | `rollback_reverse.go`, `rollback_lock.go`, `canvas_version.go` |
| `EventLog` | reads the change log | `eventlog.go` |
| auth, stats, history | admin login, live stats, history for the admin page | `auth*.go`, `stats.go`, `history.go` |

### Redis keys

| key | type | holds |
|---|---|---|
| `canvas:active_version` | string | which version is live, e.g. `3` |
| `canvas:v{N}:chunks` | set | open chunks of version N, members like `0:0`, `-1:2` |
| `canvas:v{N}:chunk:{cx}:{cy}` | string | one chunk's pixels, 3 bytes RGB each (16×16×3 = 768 bytes) |
| `canvas:v{N}:clock:{cx}:{cy}` | hash | lww only: pixel offset → winning stamp `lamport:server_id` |
| `canvas:seq` | counter | sequencer stamp, `INCR` once per write |
| `canvas:events` | stream | every change: `pixel`, `chunk_added`, `rollback` |
| `canvas:rollback_lock` | string with TTL | rollback lock token |
| `canvas:version_counter` | counter | hands out new version numbers |
| `pixels` | Pub/Sub channel | every event, to every server |

### Why servers are stateless

Nginx can send each request to any server, so nothing about a user lives in one server's memory. The canvas, the write order and the log are in Redis. Admin login is a cookie signed with `SESSION_SECRET`, so any server can check it; all servers need the same secret. Servers can be added, removed or killed, and their clients reconnect to another one.

### Startup

1. Load config from environment variables (`config.go`).
2. Ping Redis; exit if it's unreachable.
3. If `canvas:active_version` is missing, create version 1 with a white chunk (0,0). Idempotent: the first server creates it, the rest find it.
4. Check that stored chunks match `ChunkSize`; exit if not (Redis must be flushed after changing the size).
5. Build the rollback, chunk policy and conflict resolver; start the hub.
6. Subscribe to `pixels` and wait for Redis to confirm, so the server never accepts clients before it can hear the other servers.
7. Set up admin auth (off without a password hash), register routes, listen on `PORT`.

Any failure stops the server right away with a message (fail fast). Docker Compose starts servers only after Redis passes its healthcheck.

## 2. Conflicts and how each is handled

| # | situation | what could go wrong | how it's handled | where |
|---|---|---|---|---|
| 1 | Two users write the same pixel at once, through different servers | Steps interleave; the canvas, the stamp and the log disagree | Each write is one Lua script; Redis runs it with nothing in between | `conflict.go` |
| 2 | Same as 1: which write wins? | Servers or browsers pick different winners | **Sequencer:** `INCR canvas:seq`; bigger `seq` wins, i.e. the last to reach Redis. **LWW:** Lamport stamp `(lamport, server_id)`; Redis keeps the bigger one and refuses an older write | `conflict.go`; see below |
| 3 | Two broadcasts reach a browser in the opposite order to Redis' order | Browser ends on the losing color | Browser keeps an event only if it supersedes the stamp it has (`Supersedes`; same rule in Go, `app.js` and the load tester) | `applyPixel` in `web/app.js` |
| 4 | Sender draws its own pixel before knowing the order | Two users each see their own color on top | Sender draws nothing until the broadcast comes back, like everyone else | `placePixel` in `web/app.js` |
| 5 | Events arrive while a chunk is loading over HTTP | Events lost, or applied twice | Connect WebSocket first; queue events per chunk; chunk bytes come with `X-Canvas-Seq` read in the same script; replay the queue, skipping `seq` ≤ that | `loadChunk` in `web/app.js`, `getChunk` in `handler.go` |
| 6 | Two users open the same chunk at once | Chunk created twice | `WATCH` + `MULTI`; the second gets 409. Gap: the chunk set itself isn't watched, see Limits | `Canvas.AddChunk` |
| 7 | Writes during a rollback | Writes land on the old version and are lost when the pointer switches | Rollback lock; pixel and chunk writes check it in the same atomic step and are refused | `conflict.go`, `canvas.go` |
| 8 | Two admins roll back at once | Two staging copies, one overwrites the other | Lock taken with `SET NX`; only one rollback runs | `rollback_lock.go` |
| 9 | A rollback stalls, its lease expires, another rollback starts | The stale one switches the canvas or deletes the new lock | Lock token: renew, release and the final switch all check the token, and the switch also checks the live version is still the one it copied | `rollback_lock.go`, `rollback_reverse.go` |
| 10 | Many goroutines touch the client list / one socket | Go map crash; corrupted WebSocket frames | Only `Hub.Run` touches the list (channels, no locks); only `writePump` writes to a socket | `hub.go`, `client.go` |

### Sequencer vs LWW in detail

Two writes to the same pixel at the same moment:

- **Sequencer:** both are stored and broadcast, with `seq` 5 and 6. Clients end on the one that reached Redis last. One central counter gives one total order.
- **LWW:** each server stamps its write with its Lamport clock (`Tick` adds 1) and moves the clock forward past every stamp it hears over Pub/Sub (`Observe`). Redis stores the winning stamp per pixel in `canvas:v{N}:clock:...` and refuses a write whose stamp isn't bigger: the loser isn't written, broadcast or logged, and the losing server moves its clock past the winner. Equal Lamport values are broken by `server_id`, so everyone picks the same winner. The result doesn't depend on arrival order (a per-pixel last-writer-wins register).

The difference shows up in exp2: with everyone on one pixel, lww drops 5–15% of writes because a write with a newer stamp already won; the sequencer drops none. The diagram is under [Conflict resolution](../README.md#conflict-resolution).

## 3. Rollback

Admin picks an event in History and clicks **Restore this version**. The canvas goes back to just after that event, for everyone. Diagram: [Event log and rollback](../README.md#event-log-and-rollback).

**Background: versions.** Every canvas key carries a version number (`canvas:v{N}:...`), and `canvas:active_version` says which one is live. Every read and write goes through that pointer. This lets rollback build the new canvas on the side and switch to it in one step.

1. **Check the admin.** `POST /api/rollback {"target_id": ...}`. `requireAdmin` checks the signed session cookie; no valid session → 401.
2. **Take the lock.** `SET canvas:rollback_lock <random token> NX PX 10000`. If it's already held, the rollback fails. From now on every pixel write and chunk open is refused with "canvas rollback is in progress". A background goroutine renews the lease every 3 s while the rollback runs.
3. **Check the target.** The event ID must exist in `canvas:events`; otherwise 400.
4. **Copy the canvas.** Remember the live version (say v1). A Lua script takes a new number from `canvas:version_counter` (say v2) and copies v1's chunk set, chunks and lww clocks into it. Users still see v1.
5. **Read what to undo.** `XREVRANGE canvas:events + (target`: every event after the target, newest first.
6. **Undo on the copy.** For each event:
   - `pixel` → write `prev_color` back into v2. Newest first, so a pixel changed several times ends at the color it had right after the target.
   - `chunk_added` → delete that chunk from v2 (and its lww clock), and remove it from v2's chunk set.
   - `rollback` → stop with "unsupported event" (422): rolling back past an earlier rollback isn't supported.
7. **Switch, atomically.** One Lua script checks the lock token is still ours and the live version is still v1, then sets `canvas:active_version = v2` and appends `type=rollback target_id=...` to the log. Readers see either all of v1 or all of v2, never a half-undone canvas.
8. **Clean up (deferred, runs on every exit).** If the switch didn't happen, delete v2. Stop the renewal. Release the lock (only if the token still matches).
9. **Tell everyone.** Publish `{"type":"rollback"}` on `pixels`. Every server forwards it to its browsers, which show a toast and reload all chunks from v2. Return 200 to the admin.

In lww mode the restored pixels keep the stamps stored in the copy; Lamport clocks only move forward, so later writes still win.

## 4. Keeping data consistent

"Consistent" here means two things: Redis' canvas and its log always agree, and every browser ends up showing exactly what Redis holds.

**Redis is the only source of truth.** Servers keep no canvas state, so there's nothing on a server that can drift. Redis runs commands one at a time, so it applies writes in one order.

**The canvas and the log never disagree.** A pixel write, its stamp and its log entry are in one Lua script; opening a chunk and its log entry are in one `MULTI`; the rollback switch and its log entry are in one script. Either both happen or neither, so rollback can trust the log.

**Every browser applies the same order.** Each event carries its stamp. Browsers draw only on echo (no local guess), and keep an event only if it supersedes the one they have, using the same rule as the server. So arrival order doesn't matter: every browser ends at Redis' winner for each pixel.

**Nothing falls between the snapshot and the stream.** WebSocket first, then chunk bytes with `X-Canvas-Seq`, then replay of the queued events (conflict 5 above).

Pub/Sub delivers at most once and keeps nothing. Every time a browser might have missed events, it throws away its copy and reloads from Redis:
- after (re)connecting, including after a server dies;
- after being dropped as a slow client (send queue full), which closes its socket;
- after a `rollback` message.

**The whole canvas changes in one step.** Rollback builds the new canvas on a copy, blocks writes with a lock, and switches with one atomic pointer change.

The load tester ends every run by comparing every client's canvas with Redis, pixel by pixel, and exits with status 2 if any client differs. Every experiment run converged (600/600 clients), including exp4, where a server is killed mid-run, except one overloaded run: 4 servers at 976 writes/s, p99 5.6 s, where 599/600 matched ([results/summary.md](../results/summary.md)).

### Limits

- **A publish that fails after a write.** The pixel is in Redis, but if all 3 publish attempts fail, browsers don't get it until they reload.
- **A missed rollback message.** Browsers that miss it keep showing the old canvas until they reload.
- **Single Redis.** Redis is a single point of failure, and it runs in memory only (no persistence), so a Redis restart empties the canvas.

## 5. Other flows

### Batched broadcasts (exp3)

With `BROADCAST_BATCH_MS=0`, the hub sends every event to every client at once: one WebSocket frame per event per client. With a value above 0, the hub collects events and, on each tick, sends each client one `{"type":"batch","events":[...]}` frame (or sooner, once 500 events are waiting). Fewer frames means less CPU per event, at the cost of up to one interval of extra latency. The browser and the load tester unpack the batch and handle the events in order. `hub.go` (`Run`, `flushBatch`).

### Metrics and the live stats panel

Data moves in two directions:
1. **Prometheus pulls** `/metrics` from every server every 2 s. Each series has a `server_id` label. Nginx blocks `/metrics` from outside.
2. **The server queries Prometheus.** The Stats panel calls `GET /api/stats` every 2 s; the server runs PromQL queries against `PROMETHEUS_URL`, adds up all servers, and returns one JSON summary, cached for 1 s.

The detour is needed because each server only knows its own numbers. Without Prometheus, `/api/stats` answers 503. `metrics.go`, `stats.go`, `web/stats.js`, `monitoring/`.

### Server failure and failover (exp4)

When a server dies, its WebSockets close. Each client retries with exponential backoff (1 s, 2 s, 4 s, ... up to 10 s), so thousands of clients don't hit the remaining servers in lockstep. Nginx sends the new connection to a server that's still up (a connection to the dead one fails and Nginx moves on to the next; it re-resolves the server list every 5 s). After reconnecting, the client reloads every chunk. Clients of other servers aren't affected. `nginx.conf`, `connect` in `web/app.js`, `-reconnect` in `cmd/loadtest`.

### Heartbeat and slow clients

- The server pings each browser every 54 s. If nothing arrives from the browser for 60 s, the client is removed. Nginx's proxy timeouts are 120 s so they never cut a healthy idle connection first.
- Each client has a send queue of 256 messages. If it's full, the hub drops that client instead of letting it hold up everyone else (`pixelcanvas_slow_clients_dropped_total`). The browser reconnects and reloads.

`client.go`, `Hub.deliver` in `hub.go`.

### History preview

Admin only. Opening History calls `GET /api/events` once for the last 2000 log entries. Each pixel entry has its color before and after, so moving the slider repaints only the changed pixels in the browser, without calling the server. The preview is a frozen copy: changes made meanwhile are counted but not drawn. **Restore this version** starts a rollback (section 3). `history.go`, `web/timeline.js`.

### Admin login

`POST /api/login` checks the password against `ADMIN_PASSWORD_HASH` (bcrypt) and sets a signed cookie valid for 4 hours (`HttpOnly`, `SameSite=Strict`, `Secure` over HTTPS). `requireAdmin` checks its signature and expiry on `/api/rollback` and `/api/events`. After 5 failed logins from one address within a minute, that address gets 429 for a minute; the count is per server. `auth.go`, `auth_handlers.go`.
