package main

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestClampHistoryLimit(t *testing.T) {
	cases := map[string]int{
		"":        defaultHistoryLimit,
		"abc":     defaultHistoryLimit,
		"0":       defaultHistoryLimit,
		"-5":      defaultHistoryLimit,
		"50":      50,
		"10000":   10000,
		"1000000": maxHistoryLimit,
	}
	for in, want := range cases {
		if got := clampHistoryLimit(in); got != want {
			t.Errorf("clampHistoryLimit(%q) = %d, want %d", in, got, want)
		}
	}
}

func TestBuildHistoryIsOldestFirst(t *testing.T) {
	// RevRange order: newest first
	newest := []LoggedEvent{
		{ID: "3-0", Type: "pixel", X: 0, Y: 0, Color: "#ff0000", PrevColor: "#00ff00", UserID: "secret"},
		{ID: "2-0", Type: "chunk_added", CX: 1, CY: 0},
		{ID: "1-0", Type: "rollback", TargetID: "0-0"},
	}
	h := buildHistory(newest, 10)
	if len(h.Events) != 3 || h.Events[0].ID != "1-0" || h.Events[2].ID != "3-0" {
		t.Fatalf("want oldest first, got %+v", h.Events)
	}
	if h.More {
		t.Errorf("3 events with limit 10: More must be false")
	}
	if h.Events[2].PrevColor != "#00ff00" || h.Events[1].CX != 1 {
		t.Errorf("fields lost: %+v", h.Events)
	}

	b, _ := json.Marshal(h)
	if strings.Contains(string(b), "secret") || strings.Contains(string(b), "user") {
		t.Errorf("user ids must not be sent to browsers: %s", b)
	}
	// x and y of 0 are real coordinates and must stay in the JSON
	if !strings.Contains(string(b), `"x":0,"y":0`) {
		t.Errorf("zero coordinates dropped: %s", b)
	}
}

func TestBuildHistoryMore(t *testing.T) {
	two := []LoggedEvent{{ID: "2-0"}, {ID: "1-0"}}
	if !buildHistory(two, 2).More {
		t.Errorf("as many events as the limit: older ones may exist, want More=true")
	}
	if buildHistory(two, 3).More {
		t.Errorf("fewer events than the limit: want More=false")
	}
	if got := buildHistory(nil, 5); got.Events == nil || len(got.Events) != 0 {
		t.Errorf("empty log must give an empty array, not null: %+v", got)
	}
}
