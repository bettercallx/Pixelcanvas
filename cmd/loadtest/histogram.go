package main

import (
	"math"
	"sync/atomic"
	"time"
)

// Histogram is a lock-free latency histogram with exponential buckets (10µs to ~2min, ~15% wide)
type Histogram struct {
	counts [histBuckets]atomic.Int64
	n      atomic.Int64
	sumNs  atomic.Int64
	maxNs  atomic.Int64
}

const (
	histMin     = 10 * time.Microsecond
	histGrowth  = 1.15
	histBuckets = 120
)

func bucketOf(d time.Duration) int {
	if d <= histMin {
		return 0
	}
	i := int(math.Log(float64(d)/float64(histMin))/math.Log(histGrowth)) + 1
	return min(i, histBuckets-1)
}

// upper bound of bucket i
func bucketBound(i int) time.Duration {
	return time.Duration(float64(histMin) * math.Pow(histGrowth, float64(i)))
}

func (h *Histogram) Record(d time.Duration) {
	h.counts[bucketOf(d)].Add(1)
	h.n.Add(1)
	h.sumNs.Add(int64(d))
	for {
		cur := h.maxNs.Load()
		if int64(d) <= cur || h.maxNs.CompareAndSwap(cur, int64(d)) {
			return
		}
	}
}

func (h *Histogram) Count() int64 { return h.n.Load() }

func (h *Histogram) Mean() time.Duration {
	n := h.n.Load()
	if n == 0 {
		return 0
	}
	return time.Duration(h.sumNs.Load() / n)
}

func (h *Histogram) Max() time.Duration { return time.Duration(h.maxNs.Load()) }

// Percentile returns the upper bound of the bucket holding the p-th percentile (p in 0..100)
func (h *Histogram) Percentile(p float64) time.Duration {
	n := h.n.Load()
	if n == 0 {
		return 0
	}
	target := int64(math.Ceil(float64(n) * p / 100))
	var seen int64
	for i := range h.counts {
		seen += h.counts[i].Load()
		if seen >= target {
			return min(bucketBound(i), h.Max())
		}
	}
	return h.Max()
}

type LatencySummary struct {
	Count  int64   `json:"count"`
	MeanMs float64 `json:"mean_ms"`
	P50Ms  float64 `json:"p50_ms"`
	P95Ms  float64 `json:"p95_ms"`
	P99Ms  float64 `json:"p99_ms"`
	MaxMs  float64 `json:"max_ms"`
}

func ms(d time.Duration) float64 { return float64(d) / float64(time.Millisecond) }

func (h *Histogram) Summary() LatencySummary {
	return LatencySummary{
		Count:  h.Count(),
		MeanMs: ms(h.Mean()),
		P50Ms:  ms(h.Percentile(50)),
		P95Ms:  ms(h.Percentile(95)),
		P99Ms:  ms(h.Percentile(99)),
		MaxMs:  ms(h.Max()),
	}
}
