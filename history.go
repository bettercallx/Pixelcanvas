// History for the rollback UI: GET /api/events
//
// The page needs the recent changes, oldest first, to let people scrub back through them and pick a
// rollback target. Each change carries the colour before and after, so the browser can step in both
// directions without asking the server again. The conversion and limit rules live here, apart from
// Gin and Redis, so they can be tested on their own.
package main

import "strconv"

const (
	defaultHistoryLimit = 2000
	maxHistoryLimit     = 10000
)

// HistoryEvent is the slim form of a logged event sent to browsers (no user ids).
// Type is "pixel", "chunk_added" or "rollback". X/Y are used by pixel events, CX/CY by chunk_added.
// ID is the stream ID and is what POST /api/rollback takes as target_id.
type HistoryEvent struct {
	ID        string `json:"id"`
	Type      string `json:"type"`
	X         int    `json:"x"`
	Y         int    `json:"y"`
	Color     string `json:"color,omitempty"`
	PrevColor string `json:"prev_color,omitempty"`
	CX        int    `json:"cx"`
	CY        int    `json:"cy"`
}

type HistoryResponse struct {
	Events []HistoryEvent `json:"events"` // oldest first
	Limit  int            `json:"limit"`
	More   bool           `json:"more"` // true when older events exist beyond the ones returned
}

// clampHistoryLimit parses ?limit=, falling back to the default and never exceeding the maximum.
func clampHistoryLimit(raw string) int {
	n, err := strconv.Atoi(raw)
	if err != nil || n <= 0 {
		return defaultHistoryLimit
	}
	if n > maxHistoryLimit {
		return maxHistoryLimit
	}
	return n
}

// buildHistory turns the newest-first events read from the log (EventLog.RevRange) into the
// oldest-first response. If the log returned as many events as were asked for, older ones may exist.
func buildHistory(newestFirst []LoggedEvent, limit int) HistoryResponse {
	out := make([]HistoryEvent, 0, len(newestFirst))
	for i := len(newestFirst) - 1; i >= 0; i-- {
		e := newestFirst[i]
		out = append(out, HistoryEvent{
			ID: e.ID, Type: e.Type,
			X: e.X, Y: e.Y, Color: e.Color, PrevColor: e.PrevColor,
			CX: e.CX, CY: e.CY,
		})
	}
	return HistoryResponse{Events: out, Limit: limit, More: len(newestFirst) >= limit}
}
