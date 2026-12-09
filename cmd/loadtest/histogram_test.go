package main

import (
	"testing"
	"time"
)

func TestHistogramPercentiles(t *testing.T) {
	var h Histogram
	for i := 1; i <= 100; i++ {
		h.Record(time.Duration(i) * time.Millisecond)
	}
	if h.Count() != 100 || h.Max() != 100*time.Millisecond {
		t.Fatalf("count=%d max=%s", h.Count(), h.Max())
	}
	// buckets are ~15% wide, so allow that much error
	for _, tt := range []struct {
		p    float64
		want time.Duration
	}{{50, 50 * time.Millisecond}, {95, 95 * time.Millisecond}, {99, 99 * time.Millisecond}} {
		got := h.Percentile(tt.p)
		if got < tt.want || float64(got) > float64(tt.want)*1.16 {
			t.Errorf("p%.0f = %s, want about %s", tt.p, got, tt.want)
		}
	}
	if m := h.Mean(); m < 50*time.Millisecond || m > 51*time.Millisecond {
		t.Errorf("mean = %s, want 50.5ms", m)
	}
}

func TestHistogramEmpty(t *testing.T) {
	var h Histogram
	if h.Percentile(99) != 0 || h.Mean() != 0 {
		t.Error("empty histogram should report 0")
	}
}

func TestRegionSnapColor(t *testing.T) {
	chunkSize = 16 // main reads it from the server; any size works here
	data := make([]byte, chunkSize*chunkSize*3)
	// pixel (-1,-1) is the last pixel of chunk (-1,-1)
	copy(data[len(data)-3:], []byte{0x12, 0x34, 0x56})
	s := &regionSnap{chunks: map[point][]byte{{-1, -1}: data}}
	if got := s.color(point{-1, -1}); got != "#123456" {
		t.Errorf("color(-1,-1) = %s, want #123456", got)
	}
}
