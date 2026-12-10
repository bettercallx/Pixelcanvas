// Live stats for the dashboard: GET /api/stats
//
// The server asks Prometheus and returns one JSON summary.
// Results are cached for statsTTL, so any number of open dashboards cost Prometheus about
// one round of queries per second.
//
// This file only uses the standard library, so it can be tested without Redis or Gin.
package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"net/http"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
)

const (
	statsTTL     = time.Second
	statsTimeout = 3 * time.Second
	// Prometheus scrapes every 2s (monitoring/prometheus.yml); a rate window needs at least two samples
	rateWindow = "10s"
)

// Quantile summary in milliseconds; nil means "no data yet" (e.g. no traffic in the window).
type Quantiles struct {
	P50 *float64 `json:"p50"`
	P95 *float64 `json:"p95"`
	P99 *float64 `json:"p99"`
}

type ServerStats struct {
	ID             string   `json:"id"`
	Connections    *float64 `json:"connections"`
	WritesPerSec   *float64 `json:"writes_per_sec"`
	MessagesPerSec *float64 `json:"messages_per_sec"`
}

type Stats struct {
	Time    int64         `json:"time"` // unix ms when Prometheus was queried
	Servers []ServerStats `json:"servers"`
	Totals  struct {
		Connections    *float64           `json:"connections"`
		ServersUp      *float64           `json:"servers_up"`
		WritesPerSec   map[string]float64 `json:"writes_per_sec"` // by result: applied, stale, rejected, error
		MessagesPerSec *float64           `json:"messages_per_sec"`
		AvgBatchEvents *float64           `json:"avg_batch_events"`
		SlowDropped1m  *float64           `json:"slow_dropped_1m"`
	} `json:"totals"`
	LatencyMS map[string]Quantiles `json:"latency_ms"` // broadcast, redis_apply, redis_publish
}

// StatsService runs PromQL against Prometheus' HTTP API.
type StatsService struct {
	baseURL string
	client  *http.Client

	mu      sync.Mutex
	cached  *Stats
	err     error
	fetched time.Time
}

// NewStatsService returns nil when promURL is empty (stats disabled).
func NewStatsService(promURL string) *StatsService {
	promURL = strings.TrimRight(strings.TrimSpace(promURL), "/")
	if promURL == "" {
		return nil
	}
	return &StatsService{baseURL: promURL, client: &http.Client{Timeout: statsTimeout}}
}

// Get returns the cached summary if it's fresh, otherwise queries Prometheus.
// The lock is held while refreshing, so concurrent callers share one refresh. A failure is cached
// for statsTTL too, so a down Prometheus doesn't make every poll wait out its own timeout.
// On failure the previous result is not served.
func (s *StatsService) Get() (*Stats, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if time.Since(s.fetched) < statsTTL {
		return s.cached, s.err
	}
	// not tied to the caller's request: if it disconnects, the others still need the result
	s.cached, s.err = s.collect(context.Background())
	s.fetched = time.Now()
	return s.cached, s.err
}

type sample struct {
	labels map[string]string
	value  float64
}

// query runs one instant query. NaN results (e.g. a quantile with no observations) are dropped.
func (s *StatsService) query(ctx context.Context, promQL string) ([]sample, error) {
	u := s.baseURL + "/api/v1/query?query=" + url.QueryEscape(promQL)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
	if err != nil {
		return nil, err
	}
	resp, err := s.client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()

	var body struct {
		Status    string `json:"status"`
		ErrorType string `json:"errorType"`
		Error     string `json:"error"`
		Data      struct {
			ResultType string `json:"resultType"`
			Result     []struct {
				Metric map[string]string  `json:"metric"`
				Value  [2]json.RawMessage `json:"value"` // [unix seconds, "value as string"]
			} `json:"result"`
		} `json:"data"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&body); err != nil {
		return nil, fmt.Errorf("prometheus: HTTP %d, unreadable body: %w", resp.StatusCode, err)
	}
	if body.Status != "success" {
		return nil, fmt.Errorf("prometheus: %s: %s", body.ErrorType, body.Error)
	}
	if body.Data.ResultType != "vector" {
		return nil, fmt.Errorf("prometheus: unexpected result type %q", body.Data.ResultType)
	}

	out := make([]sample, 0, len(body.Data.Result))
	for _, r := range body.Data.Result {
		var str string
		if json.Unmarshal(r.Value[1], &str) != nil {
			continue
		}
		v, err := strconv.ParseFloat(str, 64)
		if err != nil || math.IsNaN(v) || math.IsInf(v, 0) {
			continue
		}
		out = append(out, sample{labels: r.Metric, value: v})
	}
	return out, nil
}

// scalar is the value of a query that returns one series, nil if it returned none.
func scalar(samples []sample) *float64 {
	if len(samples) == 0 {
		return nil
	}
	v := samples[0].value
	return &v
}

func quantilePromQL(q float64, metric, by string) string {
	// by is "" for one global histogram, or a label such as "op" to keep it
	group := "le"
	if by != "" {
		group = "le, " + by
	}
	return fmt.Sprintf("histogram_quantile(%g, sum by (%s) (rate(%s_bucket[%s]))) * 1000", q, group, metric, rateWindow)
}

func (s *StatsService) collect(ctx context.Context) (*Stats, error) {
	type job struct {
		name string
		expr string
	}
	jobs := []job{
		{"conns_total", "sum(pixelcanvas_connections)"},
		{"servers_up", "count(pixelcanvas_connections)"},
		{"conns_by_server", "sum by (server_id) (pixelcanvas_connections)"},
		{"writes_by_result", fmt.Sprintf("sum by (result) (rate(pixelcanvas_writes_total[%s]))", rateWindow)},
		{"writes_by_server", fmt.Sprintf("sum by (server_id) (rate(pixelcanvas_writes_total{result=\"applied\"}[%s]))", rateWindow)},
		{"msgs_total", fmt.Sprintf("sum(rate(pixelcanvas_messages_sent_total[%s]))", rateWindow)},
		{"msgs_by_server", fmt.Sprintf("sum by (server_id) (rate(pixelcanvas_messages_sent_total[%s]))", rateWindow)},
		{"avg_batch", fmt.Sprintf("sum(rate(pixelcanvas_batch_events_sum[%s])) / sum(rate(pixelcanvas_batch_events_count[%s]))", rateWindow, rateWindow)},
		{"slow_dropped", "sum(increase(pixelcanvas_slow_clients_dropped_total[1m]))"},
	}
	for _, q := range []struct {
		key string
		p   float64
	}{{"p50", 0.5}, {"p95", 0.95}, {"p99", 0.99}} {
		jobs = append(jobs,
			job{"bc_" + q.key, quantilePromQL(q.p, "pixelcanvas_broadcast_delay_seconds", "")},
			job{"redis_" + q.key, quantilePromQL(q.p, "pixelcanvas_redis_seconds", "op")},
		)
	}

	// all queries in parallel under one deadline
	ctx, cancel := context.WithTimeout(ctx, statsTimeout)
	defer cancel()
	results := make(map[string][]sample, len(jobs))
	var (
		wg       sync.WaitGroup
		resMu    sync.Mutex
		firstErr error
	)
	for _, j := range jobs {
		wg.Add(1)
		go func(j job) {
			defer wg.Done()
			res, err := s.query(ctx, j.expr)
			resMu.Lock()
			defer resMu.Unlock()
			if err != nil {
				if firstErr == nil {
					firstErr = fmt.Errorf("%s: %w", j.name, err)
				}
				return
			}
			results[j.name] = res
		}(j)
	}
	wg.Wait()
	if firstErr != nil {
		return nil, firstErr
	}

	st := &Stats{Time: time.Now().UnixMilli(), Servers: []ServerStats{}}
	st.Totals.Connections = scalar(results["conns_total"])
	st.Totals.ServersUp = scalar(results["servers_up"])
	st.Totals.MessagesPerSec = scalar(results["msgs_total"])
	st.Totals.AvgBatchEvents = scalar(results["avg_batch"])
	st.Totals.SlowDropped1m = scalar(results["slow_dropped"])

	// always report the four known results so the UI doesn't have to guess which are missing
	st.Totals.WritesPerSec = map[string]float64{"applied": 0, "stale": 0, "rejected": 0, "error": 0}
	for _, r := range results["writes_by_result"] {
		st.Totals.WritesPerSec[r.labels["result"]] = r.value
	}

	byServer := map[string]*ServerStats{}
	get := func(id string) *ServerStats {
		if byServer[id] == nil {
			byServer[id] = &ServerStats{ID: id}
		}
		return byServer[id]
	}
	for _, r := range results["conns_by_server"] {
		v := r.value
		get(r.labels["server_id"]).Connections = &v
	}
	for _, r := range results["writes_by_server"] {
		v := r.value
		get(r.labels["server_id"]).WritesPerSec = &v
	}
	for _, r := range results["msgs_by_server"] {
		v := r.value
		get(r.labels["server_id"]).MessagesPerSec = &v
	}
	for _, sv := range byServer {
		st.Servers = append(st.Servers, *sv)
	}
	sort.Slice(st.Servers, func(i, j int) bool { return st.Servers[i].ID < st.Servers[j].ID })

	st.LatencyMS = map[string]Quantiles{
		"broadcast":     {P50: scalar(results["bc_p50"]), P95: scalar(results["bc_p95"]), P99: scalar(results["bc_p99"])},
		"redis_apply":   quantilesForOp(results, "apply"),
		"redis_publish": quantilesForOp(results, "publish"),
	}
	return st, nil
}

func quantilesForOp(results map[string][]sample, op string) Quantiles {
	pick := func(key string) *float64 {
		for _, r := range results[key] {
			if r.labels["op"] == op {
				v := r.value
				return &v
			}
		}
		return nil
	}
	return Quantiles{P50: pick("redis_p50"), P95: pick("redis_p95"), P99: pick("redis_p99")}
}

// ErrStatsDisabled is returned by the handler's 503 when PROMETHEUS_URL is not set.
var ErrStatsDisabled = errors.New("stats are disabled: set PROMETHEUS_URL (docker compose --profile monitoring)")
