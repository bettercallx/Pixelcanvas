#!/usr/bin/env python3
"""Figures for the experiments report, at print quality.

    python3 experiments/summarize.py results   # writes the summary.csv files this reads
    python3 experiments/report_figures.py [results]

Writes <results>/plots/report/fig1..fig4 as 300 dpi PNGs sized for a 6.5 inch wide page.
"""
import csv
import statistics
import sys
from pathlib import Path

import matplotlib

matplotlib.use("Agg")
import matplotlib.pyplot as plt
from matplotlib.ticker import FuncFormatter

BLUE = "#2b6cd4"
GREY = "#9aa0a6"
SIZE = (6.5, 2.1)

plt.rcParams.update({
    "font.size": 8.5,
    "axes.titlesize": 9.5,
    "axes.titleweight": "bold",
    "axes.titlelocation": "left",
    "axes.spines.top": False,
    "axes.spines.right": False,
    "axes.grid": True,
    "axes.grid.axis": "y",
    "grid.color": "#e6e6e6",
    "legend.frameon": False,
})


def read(path):
    with open(path) as f:
        return list(csv.DictReader(f))


def ms(v, _=None):
    return f"{round(v / 1000, 1):g} s" if v >= 1000 else f"{round(v):g} ms"


def shades(n):
    return [0.35 + 0.65 * i / max(n - 1, 1) for i in range(n)]


def fig1(results, out):
    rows = read(results / "exp1" / "summary.csv")
    fig, ax = plt.subplots(figsize=SIZE)
    servers = sorted({int(r["servers"]) for r in rows})
    for n, a in zip(servers, shades(len(servers))):
        pts = sorted((200 * int(r["rate"]), float(r["p99_ms"])) for r in rows if int(r["servers"]) == n)
        xs, ys = zip(*pts)
        ax.plot(xs, ys, "o-", color=BLUE, alpha=a, lw=2, ms=4, label=f"{n} server{'s' if n > 1 else ''}")
        ax.annotate(ms(round(ys[2])), (xs[2], ys[2]), xytext=(6, -10), textcoords="offset points", fontsize=8)
    ax.set_yscale("log")
    ax.set_ylim(10, 20000)
    ax.yaxis.set_major_formatter(FuncFormatter(ms))
    ax.set_xticks([200, 400, 600, 1000])
    ax.set_xlabel("offered load (writes/s, 200 clients)")
    ax.set_ylabel("p99 latency")
    ax.set_title("p99 latency by number of servers")
    ax.legend(loc="upper left")
    fig.tight_layout()
    fig.savefig(out / "fig1_scaling.png", dpi=300)


def fig2(results, out):
    rows = read(results / "exp2" / "summary.csv")
    hots = ["1", "4", "64", "spread"]
    names = {"1": "1 pixel", "4": "4 pixels", "64": "64 pixels", "spread": "spread (256)"}
    series = [("lww", 1, BLUE, 0.45), ("lww", 2, BLUE, 1), ("sequencer", 1, GREY, 0.5), ("sequencer", 2, GREY, 1)]
    fig, ax = plt.subplots(figsize=SIZE)
    w = 0.2
    for i, (mode, rate, color, a) in enumerate(series):
        vals = [next(float(r["not_echoed_pct"]) for r in rows
                     if r["mode"] == mode and r["hot"] == h and int(r["rate"]) == rate) for h in hots]
        xs = [j + (i - 1.5) * w for j in range(len(hots))]
        label = f"{'LWW' if mode == 'lww' else 'Sequencer'}, {200 * rate} writes/s"
        bars = ax.bar(xs, vals, w * 0.9, color=color, alpha=a, label=label)
        ax.bar_label(bars, labels=[f"{v:.1f}" if v else "0" for v in vals], fontsize=7, padding=1.5)
    ax.set_xticks(range(len(hots)), [names[h] for h in hots])
    ax.set_xlabel("all writes go to this many pixels")
    ax.set_ylabel("writes lost (%)")
    ax.set_ylim(0, 17)
    ax.set_title("Writes lost to conflicts, LWW vs sequencer")
    ax.legend(ncol=2, fontsize=7, loc="upper right")
    fig.tight_layout()
    fig.savefig(out / "fig2_conflict.png", dpi=300)


def fig3(results, out):
    rows = read(results / "exp3" / "summary.csv")
    batches = sorted({int(r["batch_ms"]) for r in rows})
    rates = sorted({int(r["rate"]) for r in rows})
    fig, ax = plt.subplots(figsize=SIZE)
    xs = range(len(batches))
    for rate, a in zip(rates, shades(len(rates))):
        ys = [next(float(r["p50_ms"]) for r in rows if int(r["batch_ms"]) == b and int(r["rate"]) == rate)
              for b in batches]
        ax.plot(xs, ys, "o-", color=BLUE, alpha=a, lw=2, ms=4, label=f"{200 * rate:,} writes/s")
        if ys[0] > 100:
            ax.annotate(ms(ys[0]), (0, ys[0]), xytext=(-7, -3), textcoords="offset points", fontsize=8, ha="right")
    ax.set_yscale("log")
    ax.yaxis.set_major_formatter(FuncFormatter(ms))
    ax.set_xlim(-0.7, len(batches) - 0.7)
    ax.set_xticks(list(xs), ["off" if b == 0 else f"{b} ms" for b in batches])
    ax.set_xlabel("broadcast batch interval")
    ax.set_ylabel("median latency")
    ax.set_title("Median latency by batch interval")
    ax.legend(loc="upper right")
    fig.tight_layout()
    fig.savefig(out / "fig3_batching.png", dpi=300)


def fig4(results, out):
    # line every run up on its first disconnect and average deliveries/s per 100 ms sample
    runs = []
    for f in sorted((results / "exp4").glob("*_kill_r*.csv")):
        rows = read(f)
        kill = next(i for i, r in enumerate(rows) if int(r["disconnects"]) > 0)
        runs.append((rows, kill))
    offsets = range(-10, 16)
    ts = [o / 10 for o in offsets]
    ys = [statistics.mean(float(rows[k + o]["received"]) for rows, k in runs) / 1000 for o in offsets]
    fig, ax = plt.subplots(figsize=SIZE)
    ax.axvspan(0, 0.2, color=GREY, alpha=0.2, lw=0)
    ax.axvline(0, color="#555", ls="--", lw=1)
    ax.axhline(80, color="#555", ls=":", lw=1)
    ax.text(1.5, 84, "offered: 80k/s", ha="right", fontsize=7.5, color="#555")
    ax.text(-0.03, 101, "server killed", ha="right", va="top", fontsize=7.5, color="#555")
    ax.plot(ts, ys, "o-", color=BLUE, lw=2, ms=3)
    low = min(range(len(ys)), key=ys.__getitem__)
    ax.annotate(f"{ys[low]:.0f}k/s", (ts[low], ys[low]), xytext=(7, -3), textcoords="offset points", fontsize=8)
    ax.set_ylim(0, 105)
    ax.set_xlabel(f"seconds from kill (average of {len(runs)} runs, shaded: clients reconnecting)")
    ax.set_ylabel("deliveries/s (thousands)")
    ax.set_title("Throughput around a server crash")
    fig.tight_layout()
    fig.savefig(out / "fig4_failover.png", dpi=300)


def main():
    results = Path(sys.argv[1] if len(sys.argv) > 1 else "results")
    out = results / "plots" / "report"
    out.mkdir(parents=True, exist_ok=True)
    for fig in (fig1, fig2, fig3, fig4):
        fig(results, out)
    print(f"wrote {out}")


if __name__ == "__main__":
    main()
