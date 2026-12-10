#!/usr/bin/env python3
"""Turns experiments/run.sh output into tables and plots.

    python3 experiments/summarize.py [results]

Writes <results>/<exp>/summary.csv, <results>/summary.md and <results>/plots/*.png.
Repeated runs (_r1, _r2, ...) are averaged.
"""
import csv
import json
import re
import statistics
import sys
from collections import defaultdict
from pathlib import Path

try:
    import matplotlib

    matplotlib.use("Agg")
    import matplotlib.pyplot as plt
except ImportError:
    plt = None


def load(exp_dir):
    """{run name without _rN: [result dicts]}"""
    runs = defaultdict(list)
    for f in sorted(exp_dir.glob("*.json")):
        name = re.sub(r"_r\d+$", "", f.stem)
        res = json.loads(f.read_text())
        res["_file"] = f
        runs[name].append(res)
    return runs


def row(name, results, **params):
    """One summary row, averaged over repeats."""
    avg = lambda f: statistics.mean(f(r) for r in results)
    sent = avg(lambda r: r["sent"])
    conv = [r["convergence"] for r in results]
    return {
        **params,
        "runs": len(results),
        "writes_per_sec": round(avg(lambda r: r["writes_per_sec"])),
        "deliveries_per_sec": round(avg(lambda r: r["deliveries_per_sec"])),
        "p50_ms": round(avg(lambda r: r["delivery_latency"]["p50_ms"]), 2),
        "p95_ms": round(avg(lambda r: r["delivery_latency"]["p95_ms"]), 2),
        "p99_ms": round(avg(lambda r: r["delivery_latency"]["p99_ms"]), 2),
        "not_echoed_pct": round(100 * avg(lambda r: r["not_echoed"]) / sent, 2) if sent else 0,
        "converged": f'{sum(c["clients_converged"] for c in conv)}/{sum(c["clients_checked"] for c in conv)}',
        "disconnects": round(avg(lambda r: r["disconnects"]), 1),
        "reconnect_p50_ms": round(avg(lambda r: r["reconnect_latency"]["p50_ms"]), 1),
        "events_per_frame": round(avg(lambda r: r["received"] / r["batches"] if r["batches"] else 1), 1),
    }


def write_csv(path, rows):
    if not rows:
        return
    with open(path, "w", newline="") as f:
        w = csv.DictWriter(f, fieldnames=list(rows[0]))
        w.writeheader()
        w.writerows(rows)


def markdown(title, rows, cols):
    if not rows:
        return ""
    out = [f"## {title}", "", "| " + " | ".join(cols) + " |", "|" + "---|" * len(cols)]
    out += ["| " + " | ".join(str(r[c]) for c in cols) + " |" for r in rows]
    return "\n".join(out) + "\n"


def exp1(results_dir, plots):
    rows = []
    for name, res in load(results_dir / "exp1").items():
        m = re.match(r"servers(\d+)_rate(\d+)", name)
        rows.append(row(name, res, servers=int(m.group(1)), rate=int(m.group(2))))
    rows.sort(key=lambda r: (r["servers"], r["rate"]))
    write_csv(results_dir / "exp1" / "summary.csv", rows)

    if plt and rows:
        fig, axes = plt.subplots(1, 2, figsize=(11, 4))
        for n in sorted({r["servers"] for r in rows}):
            pts = [r for r in rows if r["servers"] == n]
            xs = [r["writes_per_sec"] for r in pts]
            label = f"{n} server{'s' if n > 1 else ''}"
            axes[0].plot(xs, [r["p99_ms"] for r in pts], "-o", label=label)
            axes[1].plot(xs, [r["deliveries_per_sec"] for r in pts], "-o", label=label)
        axes[0].set(title="Delivery latency (p99)", xlabel="writes/s", ylabel="ms", yscale="log")
        axes[1].set(title="Deliveries per second", xlabel="writes/s", ylabel="messages/s")
        for ax in axes:
            ax.legend()
            ax.grid(alpha=0.3)
        fig.tight_layout()
        fig.savefig(plots / "exp1_scaling.png", dpi=150)
        plt.close(fig)

    return markdown("Experiment 1: horizontal scaling behind Nginx", rows,
                    ["servers", "rate", "writes_per_sec", "deliveries_per_sec", "p50_ms", "p99_ms", "converged"])


def exp2(results_dir, plots):
    rows = []
    for name, res in load(results_dir / "exp2").items():
        m = re.match(r"(\w+)_hot(\d+)_rate(\d+)", name)
        mode, hot, rate = m.group(1), int(m.group(2)), int(m.group(3))
        rows.append(row(name, res, mode=mode, hot=hot if hot else "spread", rate=rate))
    order = lambda r: (r["mode"], r["rate"], r["hot"] == "spread", r["hot"] if r["hot"] != "spread" else 0)
    rows.sort(key=order)
    write_csv(results_dir / "exp2" / "summary.csv", rows)

    if plt and rows:
        labels = ["1", "4", "64", "spread"]
        fig, axes = plt.subplots(1, 2, figsize=(11, 4))
        for rate in sorted({r["rate"] for r in rows}):
            for mode, style in (("sequencer", "-o"), ("lww", "--s")):
                pts = {str(r["hot"]): r for r in rows if r["mode"] == mode and r["rate"] == rate}
                xs = [l for l in labels if l in pts]
                axes[0].plot(xs, [pts[x]["p99_ms"] for x in xs], style, label=f"{mode}, {rate} px/s")
                axes[1].plot(xs, [pts[x]["not_echoed_pct"] for x in xs], style, label=f"{mode}, {rate} px/s")
        axes[0].set(title="Delivery latency (p99)", xlabel="pixels written to (contention)", ylabel="ms")
        axes[1].set(title="Writes not applied (lww: lost to a newer write)", xlabel="pixels written to", ylabel="% of writes")
        for ax in axes:
            ax.legend()
            ax.grid(alpha=0.3)
        fig.tight_layout()
        fig.savefig(plots / "exp2_conflict.png", dpi=150)
        plt.close(fig)

    return markdown("Experiment 2: conflict resolution under contention", rows,
                    ["mode", "hot", "rate", "writes_per_sec", "p50_ms", "p99_ms", "not_echoed_pct", "converged"])


def exp3(results_dir, plots):
    rows = []
    for name, res in load(results_dir / "exp3").items():
        m = re.match(r"batch(\d+)_rate(\d+)", name)
        rows.append(row(name, res, batch_ms=int(m.group(1)), rate=int(m.group(2))))
    rows.sort(key=lambda r: (r["rate"], r["batch_ms"]))
    write_csv(results_dir / "exp3" / "summary.csv", rows)

    if plt and rows:
        fig, axes = plt.subplots(1, 2, figsize=(11, 4))
        for rate in sorted({r["rate"] for r in rows}):
            pts = [r for r in rows if r["rate"] == rate]
            xs = [r["batch_ms"] for r in pts]
            label = f"{pts[0]['writes_per_sec']} writes/s"
            axes[0].plot(xs, [r["p50_ms"] for r in pts], "-o", label=label)
            axes[1].plot(xs, [r["deliveries_per_sec"] for r in pts], "-o", label=label)
        axes[0].set(title="Delivery latency (p50)", xlabel="batch interval (ms, 0 = immediate)", ylabel="ms", yscale="log")
        axes[1].set(title="Deliveries per second", xlabel="batch interval (ms)", ylabel="messages/s")
        for ax in axes:
            ax.legend()
            ax.grid(alpha=0.3)
        fig.tight_layout()
        fig.savefig(plots / "exp3_batching.png", dpi=150)
        plt.close(fig)

    return markdown("Experiment 3: immediate vs batched broadcast", rows,
                    ["batch_ms", "rate", "writes_per_sec", "deliveries_per_sec", "events_per_frame", "p50_ms", "p99_ms", "converged"])


def exp4(results_dir, plots):
    rows = []
    runs = load(results_dir / "exp4")
    for name, res in runs.items():
        rows.append(row(name, res, mode=name.split("_")[0]))
    rows.sort(key=lambda r: r["mode"])
    write_csv(results_dir / "exp4" / "summary.csv", rows)

    if plt and runs:
        fig, axes = plt.subplots(len(runs), 1, figsize=(9, 3.2 * len(runs)), squeeze=False)
        for ax, (name, res) in zip(axes[:, 0], sorted(runs.items())):
            r = res[0]  # plot the first repeat
            duration = float(r["config"]["duration"].rstrip("s"))
            s = [p for p in r["series"] if p["t"] <= duration + 0.05]
            ts = [p["t"] for p in s]
            ax.plot(ts, [p["sent"] for p in s], label="writes sent/s")
            ax.plot(ts, [p["echoed"] for p in s], label="writes echoed/s")
            ax2 = ax.twinx()
            ax2.bar(ts, [p["disconnects"] for p in s], width=0.08, color="red", alpha=0.5, label="clients dropped")
            ax2.set_ylabel("clients dropped")
            kill = next((p["t"] for p in s if p["disconnects"] > 0), None)
            if kill is not None:
                ax.axvline(kill, color="red", alpha=0.3, linestyle="--")
            ax.set(title=f"{name.split('_')[0]}: one server killed "
                         f"(reconnect p50 {r['reconnect_latency']['p50_ms']:.0f} ms)",
                   xlabel="seconds", ylabel="writes/s", ylim=(0, None))
            lines = ax.get_legend_handles_labels()
            lines2 = ax2.get_legend_handles_labels()
            ax.legend(lines[0] + lines2[0], lines[1] + lines2[1], loc="lower right")
            ax.grid(alpha=0.3)
        fig.tight_layout()
        fig.savefig(plots / "exp4_failover.png", dpi=150)
        plt.close(fig)

    return markdown("Experiment 4: server killed mid-test", rows,
                    ["mode", "writes_per_sec", "disconnects", "reconnect_p50_ms", "p99_ms", "not_echoed_pct", "converged"])


def main():
    results_dir = Path(sys.argv[1] if len(sys.argv) > 1 else "results")
    plots = results_dir / "plots"
    plots.mkdir(parents=True, exist_ok=True)
    parts = []
    for exp in (exp1, exp2, exp3, exp4):
        if (results_dir / exp.__name__).is_dir():
            parts.append(exp(results_dir, plots))
    md = "\n".join(p for p in parts if p)
    (results_dir / "summary.md").write_text(md)
    print(md)
    if not plt:
        print("matplotlib not installed: skipped plots", file=sys.stderr)


if __name__ == "__main__":
    main()
