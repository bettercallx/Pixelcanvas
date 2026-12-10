package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
)

// fakeProm answers instant queries from a table keyed by a substring of the PromQL.
// Queries that match nothing return an empty vector, like Prometheus does for a metric it has no series for.
func fakeProm(t *testing.T, calls *atomic.Int32, answers map[string]string) *httptest.Server {
	t.Helper()
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/v1/query" {
			t.Errorf("unexpected path %s", r.URL.Path)
		}
		calls.Add(1)
		q := r.URL.Query().Get("query")
		result := "[]"
		for key, res := range answers {
			if strings.Contains(q, key) {
				result = res
				break
			}
		}
		w.Header().Set("Content-Type", "application/json")
		w.Write([]byte(`{"status":"success","data":{"resultType":"vector","result":` + result + `}}`))
	}))
}

func TestStatsCollect(t *testing.T) {
	var calls atomic.Int32
	prom := fakeProm(t, &calls, map[string]string{
		"sum(pixelcanvas_connections)":                   `[{"metric":{},"value":[1,"12"]}]`,
		"count(pixelcanvas_connections)":                 `[{"metric":{},"value":[1,"2"]}]`,
		"sum by (server_id) (pixelcanvas_connections)":   `[{"metric":{"server_id":"b"},"value":[1,"5"]},{"metric":{"server_id":"a"},"value":[1,"7"]}]`,
		"sum by (result) (rate(pixelcanvas_writes_total": `[{"metric":{"result":"applied"},"value":[1,"40.5"]},{"metric":{"result":"stale"},"value":[1,"2"]}]`,
		"histogram_quantile(0.95, sum by (le) ":          `[{"metric":{},"value":[1,"8"]}]`,
		"histogram_quantile(0.5, sum by (le) ":           `[{"metric":{},"value":[1,"NaN"]}]`, // no observations
		"histogram_quantile(0.95, sum by (le, op)":       `[{"metric":{"op":"apply"},"value":[1,"3"]},{"metric":{"op":"publish"},"value":[1,"1.5"]}]`,
	})
	defer prom.Close()

	s := NewStatsService(prom.URL + "/")
	st, err := s.Get()
	if err != nil {
		t.Fatal(err)
	}

	if st.Totals.Connections == nil || *st.Totals.Connections != 12 {
		t.Errorf("connections = %v, want 12", st.Totals.Connections)
	}
	if st.Totals.WritesPerSec["applied"] != 40.5 || st.Totals.WritesPerSec["stale"] != 2 {
		t.Errorf("writes = %v", st.Totals.WritesPerSec)
	}
	if v, ok := st.Totals.WritesPerSec["error"]; !ok || v != 0 {
		t.Errorf("missing results should be reported as 0, got %v", st.Totals.WritesPerSec)
	}
	if st.Totals.AvgBatchEvents != nil {
		t.Errorf("avg batch with no series should be nil")
	}
	if len(st.Servers) != 2 || st.Servers[0].ID != "a" || *st.Servers[0].Connections != 7 || *st.Servers[1].Connections != 5 {
		t.Errorf("servers = %+v", st.Servers)
	}
	if bc := st.LatencyMS["broadcast"]; bc.P50 != nil || bc.P95 == nil || *bc.P95 != 8 {
		t.Errorf("broadcast quantiles: NaN must become nil and p95 must be 8, got %+v", bc)
	}
	if a := st.LatencyMS["redis_apply"]; a.P95 == nil || *a.P95 != 3 {
		t.Errorf("redis apply p95 = %+v", a)
	}
	if p := st.LatencyMS["redis_publish"]; p.P95 == nil || *p.P95 != 1.5 {
		t.Errorf("redis publish p95 = %+v", p)
	}

	// it must serialize: nil -> null, never NaN
	b, err := json.Marshal(st)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(b), `"p50":null`) {
		t.Errorf("want null for missing quantile in %s", b)
	}
}

func TestStatsCache(t *testing.T) {
	var calls atomic.Int32
	prom := fakeProm(t, &calls, nil)
	defer prom.Close()
	s := NewStatsService(prom.URL)

	if _, err := s.Get(); err != nil {
		t.Fatal(err)
	}
	n := calls.Load()
	if n == 0 {
		t.Fatal("no queries sent")
	}
	for i := 0; i < 5; i++ {
		if _, err := s.Get(); err != nil {
			t.Fatal(err)
		}
	}
	if calls.Load() != n {
		t.Errorf("repeat calls within the TTL sent %d extra queries, want 0", calls.Load()-n)
	}
}

func TestStatsPrometheusDown(t *testing.T) {
	prom := httptest.NewServer(http.NotFoundHandler())
	prom.Close() // nothing listens any more
	s := NewStatsService(prom.URL)
	if _, err := s.Get(); err == nil {
		t.Fatal("want an error when Prometheus is unreachable")
	}
	// the failure is cached, so a second poll must not retry (and wait out another timeout)
	if _, err := s.Get(); err == nil {
		t.Fatal("want the cached error")
	}
}

func TestStatsPrometheusQueryError(t *testing.T) {
	prom := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusBadRequest)
		w.Write([]byte(`{"status":"error","errorType":"bad_data","error":"parse error"}`))
	}))
	defer prom.Close()
	if _, err := NewStatsService(prom.URL).Get(); err == nil || !strings.Contains(err.Error(), "parse error") {
		t.Fatalf("want the Prometheus error message, got %v", err)
	}
}

func TestStatsDisabled(t *testing.T) {
	if NewStatsService("  ") != nil {
		t.Fatal("empty URL must disable stats (nil service)")
	}
}
