package main

import (
	"strconv"
	"testing"
	"time"

	"github.com/prometheus/client_golang/prometheus/testutil"
)

func TestAcceptedAt(t *testing.T) {
	ts := time.Now().UnixMilli()
	got, ok := acceptedAt([]byte(`{"type":"pixel","x":1,"timestamp":` + itoa(ts) + `}`))
	if !ok || got.UnixMilli() != ts {
		t.Fatalf("pixel: got %v %v", got, ok)
	}
	for _, msg := range []string{`{"type":"rollback","target_id":"1-0"}`, `{"type":"pixel"}`, `not json`} {
		if _, ok := acceptedAt([]byte(msg)); ok {
			t.Errorf("%s: want false", msg)
		}
	}
}

func TestHubMetrics(t *testing.T) {
	h := NewHub(0)
	go h.Run()
	before := testutil.ToFloat64(connections)
	sentBefore := testutil.ToFloat64(messagesSent)

	c := NewClient("c", nil, h)
	h.Register <- c
	h.Broadcast <- []byte(`{"type":"pixel","x":1,"timestamp":` + itoa(time.Now().UnixMilli()) + `}`)
	recv(t, c)
	if got := testutil.ToFloat64(connections) - before; got != 1 {
		t.Errorf("connections +%v, want +1", got)
	}
	if got := testutil.ToFloat64(messagesSent) - sentBefore; got != 1 {
		t.Errorf("messages sent +%v, want +1", got)
	}
	h.Unregister <- c
	deadline := time.Now().Add(time.Second)
	for testutil.ToFloat64(connections) != before && time.Now().Before(deadline) {
		time.Sleep(time.Millisecond)
	}
	if got := testutil.ToFloat64(connections) - before; got != 0 {
		t.Errorf("connections +%v after unregister, want 0", got)
	}
}

func itoa(n int64) string { return strconv.FormatInt(n, 10) }
