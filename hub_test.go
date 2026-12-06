package main

import (
	"encoding/json"
	"testing"
	"time"
)

func recv(t *testing.T, c *Client) []byte {
	t.Helper()
	select {
	case msg := <-c.Send:
		return msg
	case <-time.After(time.Second):
		t.Fatal("no message")
		return nil
	}
}

func TestHubImmediate(t *testing.T) {
	h := NewHub(0)
	go h.Run()
	c := NewClient("c", nil, h)
	h.Register <- c

	h.Broadcast <- []byte(`{"type":"pixel","x":1}`)
	h.Broadcast <- []byte(`{"type":"pixel","x":2}`)
	if got := string(recv(t, c)); got != `{"type":"pixel","x":1}` {
		t.Errorf("first = %s", got)
	}
	if got := string(recv(t, c)); got != `{"type":"pixel","x":2}` {
		t.Errorf("second = %s", got)
	}
}

func TestHubBatches(t *testing.T) {
	h := NewHub(50 * time.Millisecond)
	go h.Run()
	c := NewClient("c", nil, h)
	h.Register <- c

	for x := range 3 {
		msg, _ := json.Marshal(pixelMessage{Type: "pixel", PixelEvent: PixelEvent{X: x, Color: "#000000"}})
		h.Broadcast <- msg
	}

	var batch struct {
		Type   string         `json:"type"`
		Events []pixelMessage `json:"events"`
	}
	if err := json.Unmarshal(recv(t, c), &batch); err != nil {
		t.Fatal(err)
	}
	if batch.Type != "batch" || len(batch.Events) != 3 {
		t.Fatalf("got type %q with %d events, want batch with 3", batch.Type, len(batch.Events))
	}
	for i, ev := range batch.Events {
		if ev.X != i {
			t.Errorf("event %d has x=%d; order not kept", i, ev.X)
		}
	}
	select {
	case extra := <-c.Send:
		t.Errorf("unexpected second frame %s", extra)
	case <-time.After(120 * time.Millisecond): // empty intervals send nothing
	}
}

func TestHubBatchFlushesWhenFull(t *testing.T) {
	h := NewHub(time.Hour)
	go h.Run()
	c := NewClient("c", nil, h)
	h.Register <- c

	for range maxBatchEvents {
		h.Broadcast <- []byte(`{"type":"pixel"}`)
	}
	var batch struct {
		Events []json.RawMessage `json:"events"`
	}
	if err := json.Unmarshal(recv(t, c), &batch); err != nil || len(batch.Events) != maxBatchEvents {
		t.Fatalf("got %d events, err %v; want a full batch of %d", len(batch.Events), err, maxBatchEvents)
	}
}
