# Project management

## Team and roles

| | planned in the proposal | what they ended up owning |
|---|---|---|
| **Xiang Li** | repo, architecture, core backend | repo and architecture; WebSocket hub, Redis canvas and Pub/Sub; Docker, Nginx and multi-server setup; Terraform for EC2; browser frontend; final code walkthrough, flow diagrams and implementation notes |
| **Alexandra Descoteaux** | conflict resolution, load tester, experiments | both conflict resolution modes; load tester; broadcast batching; experiments on EC2 and the fix for lost broadcasts under load; Prometheus metrics and Grafana; README and fixes; experiments report and figures |
| **William Beeker** | rollback, live stats dashboard, testing | rollback with canvas versions, a Redis lock and tests; live stats panel and Grafana dashboards; admin login, History view and rollback UI; community engagement |

## How we broke the problem down

We split the system along its layers, so each piece could be built and tested on its own:

1. **Core backend** (Xiang): one server that accepts WebSockets, stores chunks in Redis and fans events out over Pub/Sub. Everything else builds on this, so it came first.
2. **Conflict resolution** (Alex): behind a `ConflictResolver` interface, so sequencer and LWW can be swapped with one environment variable.
3. **Event log and rollback** (William): the backend logs every change to a Redis Stream; rollback only reads that log, so it could be built in parallel.
4. **Load tester** (Alex): needed before any experiment, and doubles as an end-to-end correctness check (every client must match Redis).
5. **Deployment** (Xiang): Docker Compose with N servers behind Nginx, then Terraform for EC2.
6. **Observability** (Alex, William): Prometheus metrics first, then the live stats panel and Grafana dashboards on top.
7. **Frontend** (Xiang), **admin and History UI** (William).
8. **Experiments and report** (Alex), **docs, diagrams and slides** (everyone).

Every piece went in as its own branch and pull request (`<name>/<feature>`), reviewed before merging into `main`.

## Timeline

Planned (from the proposal):

| week | plan |
|---|---|
| Nov 17 | core WebSocket hub, canvas, Redis and Pub/Sub (Xiang) |
| Nov 24 | conflict resolution and start of the load tester (Alex), rollback (William) |
| Dec 1 | Nginx + multi-server deployment (Xiang), experiments running (everyone), live dashboard (William) |
| Dec 7 | finish experiments, write up results, final report |

```mermaid
gantt
    title PixelCanvas, by merged pull request
    dateFormat YYYY-MM-DD
    axisFormat %b %d

    section Xiang
    Repo, architecture diagram (#1 #2)      :done, 2026-10-22, 2026-10-27
    WebSocket + Redis + Pub/Sub (#3)        :done, 2026-11-17, 2026-11-21
    Docker + Nginx (#9)                     :done, 2026-12-06, 2026-12-07
    Terraform on EC2 (#10)                  :done, 2026-12-07, 2026-12-08
    Frontend (#11)                          :done, 2026-12-07, 2026-12-08
    Walkthrough, flow diagrams, docs        :done, 2026-12-13, 2026-12-14

    section Alex
    Conflict resolution (#4)                :done, 2026-11-21, 2026-11-22
    Load tester, batching (#6 #7)           :done, 2026-11-28, 2026-12-06
    EC2 experiments, broadcast fix (#12)    :done, 2026-12-08, 2026-12-09
    Prometheus + Grafana (#13)              :done, 2026-12-08, 2026-12-09
    README, fixes (#16)                     :done, 2026-12-10, 2026-12-11
    Report figures, experiments report (#17) :done, 2026-12-12, 2026-12-13

    section William
    Rollback, canvas versions (#5)          :done, 2026-11-22, 2026-11-28
    Rollback fixes (#8)                     :done, 2026-12-05, 2026-12-06
    Live stats panel, Grafana (#14)         :done, 2026-12-09, 2026-12-10
    Admin login, History, rollback UI (#15) :done, 2026-12-10, 2026-12-11
    Community engagement                    :done, 2026-12-11, 2026-12-14
```

## What changed from the plan

| proposal | final | why |
|---|---|---|
| Event log with periodic snapshots; rollback replays forward from a snapshot | Rollback walks the log backwards and restores each pixel's previous colour, on a copy of the canvas, then switches to the copy in one step | Every log entry already stores the colour before the write, so undo needs no snapshots. Working on a copy means users never see a half-finished rollback. |
| Rollback, scope not decided | Whole canvas, admin only | We discussed per-user undo, but it conflicts with later writes by other people to the same pixels. Undoing the whole canvas is well defined. Once rollback worked, anyone could call it, so we added an admin login (bcrypt password, signed cookie). |
| A basic HTML page for testing | A full frontend: pan, zoom, grid, palette, opening new chunks, History view, live stats panel | We needed to see the canvas to check correctness by eye and for the demo. |
| 64×64 chunks | 16×16 chunks, set in one place (`ChunkSize`) and read by the browser and load tester from `GET /api/config` | 64×64 was too much to fill by hand when testing. Making it one constant let us change it without touching three codebases. |
| Live dashboard | Stats panel in the page, backed by Prometheus, plus Grafana dashboards | Each server only knows its own numbers; Prometheus already has all of them. |
| Experiment 1 with 1, 2 and 4 servers on EC2 | Same, run on two c5.large instances: one for the servers, one for the load generator | The AWS Learner Lab only allows up to `large` instances (2 vCPUs), and load generation had to run inside AWS (see below). |

## Problems we encounter

| problem | what we did | who |
|---|---|---|
| Rollback introduced canvas versions (`canvas:v{N}:...`), and code written before it still used the old keys (`IsOpen`) | Fixed in a follow-up PR; after that, every read and write goes through `canvas:active_version` | William |
| Under load, some pixels were saved in Redis but never broadcast: the publish shared a timeout with the write and gave up | Publish got its own timeout and retries (`publishSaved`), with a test | Alex |
| The load tester's rollback broke once rollback needed an admin login | The load tester logs in first | Alex |
| Docker Compose started servers before Redis was ready; they exited with "no such host" | Redis healthcheck, and servers wait for it | Xiang |
| Learner Lab refused `t3.xlarge` (explicit deny on anything above `large`) | Switched to `c5.large`, which is not burstable, so CPU results are stable | Xiang |
| Load tests from the campus Wi-Fi lost about 3% of writes. Server logs showed nothing, and the writes never reached Redis | Traced it to the campus network interfering with plain `ws://`; the same test from inside AWS lost nothing. All experiments run from a load generator in AWS | Xiang, Alex |
| After changing the chunk size, Redis still held 64×64 chunks, and the canvas would have been garbled silently | Servers check the stored chunk size at startup and refuse to run with a clear message; Redis in Compose keeps nothing on disk, so each start is a clean canvas | Xiang |
| One overloaded run (4 servers, 976 writes/s, p99 5.6 s) ended with 599 of 600 clients matching Redis | Reported as-is in the results | Alex |
