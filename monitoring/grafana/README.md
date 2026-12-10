# Grafana

Grafana shows the Prometheus metrics the servers expose (metric names are in the main README). Everything here is loaded automatically when Grafana starts, so there is nothing to click through on first run.

```
docker compose --profile monitoring up --build --scale server=2
```

Open http://localhost:3000 (on EC2: the `grafana_url` Terraform output, port 3000, open only to `my_ip`). Anyone can view; log in as `admin` / `admin` to edit.

## Layout

```
monitoring/grafana/
└── provisioning/                  mounted read-only at /etc/grafana/provisioning
    ├── datasources/
    │   └── prometheus.yml         the Prometheus data source
    └── dashboards/
        ├── dashboards.yml         tells Grafana to load dashboard files from this folder
        └── pixelcanvas.json       the "PixelCanvas overview" dashboard
```

- **Data source**: `Prometheus` (uid `prometheus`, default) at `http://prometheus:9090`, scrape interval hint `2s` to match `monitoring/prometheus.yml`. Dashboard panels refer to it by that uid.
- **Dashboard**: `PixelCanvas overview`, uid `pixelcanvas-overview`. Find it under Dashboards, or open `/d/pixelcanvas-overview`.

## The dashboard

Default range is the last 15 minutes, refreshed every 5 s. The **Server** dropdown (`server_id`, multi-select, default All) filters every panel except "Servers up". Rates use Grafana's `$__rate_interval`.

| panel | what it shows |
|---|---|
| Players online | open WebSockets, summed over the selected servers |
| Servers up | number of servers Prometheus is scraping (ignores the dropdown) |
| Pixels / sec (applied) | writes that were stored |
| Frames sent / sec | frames queued to clients |
| Connections by server | one line per server |
| Writes / sec by result | `applied`, `stale` (lww lost to a newer write), `rejected` (chunk not open), `error` (Redis failure) |
| Broadcast delay | p50 / p95 / p99, write accepted on any server to queued for this server's clients; compared across hosts, so it includes clock differences between machines |
| Redis latency p95 by op | `apply` (the write) and `publish` |
| Frames sent / sec by server | per-server load balance |
| Average events per batch frame | only has data when `BROADCAST_BATCH_MS` is above 0 |
| Slow clients dropped (per minute) | clients disconnected for a full send buffer |

Panels are empty until something happens. Open the canvas (http://localhost) in a few tabs and draw, or run `go run ./cmd/loadtest -servers ws://localhost/ws -clients 200`, then wait ~10 s.

## Changing the dashboard

Grafana reads these files **when it starts**. After editing them:

```
docker compose --profile monitoring restart grafana
```

You can also edit panels in the Grafana UI (`allowUiUpdates` is on), but those edits live only in Grafana's own storage and are lost when the container is recreated. To keep a change: Dashboard settings → JSON Model (or Export → Save to file), then replace `pixelcanvas.json` with it and commit.

## Troubleshooting

- **Dashboard is not listed**: check `docker compose --profile monitoring logs grafana | grep provisioning.dashboard`. `can't read dashboard provisioning files ... no such file or directory` means `provisioning/dashboards/` is missing, either from your checkout or, on EC2, from the pushed branch (the instance clones the branch).
- **Panels say "No data"**: first make sure something is happening (see above). Then open http://localhost:9090/targets: every server should be **UP**. Check the time range at the top right and that the Server dropdown is not empty.
- **Data source errors**: Grafana must reach Prometheus at `http://prometheus:9090`, which only exists with `--profile monitoring`.
- **Grafana exits with code 139 at startup**: seen with `grafana/grafana:12.1.0` on Docker Desktop for Mac (arm64), even with no config. The compose file uses `12.2.0`, which ran there. If you change the version, check `docker run --rm grafana/grafana:<tag>` stays up and prints log lines before relying on it.
