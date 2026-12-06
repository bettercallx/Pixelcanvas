package main

import (
	"context"
	"encoding/json"
	"fmt"
	"math/rand"
	"sync"
	"sync/atomic"
	"time"

	"github.com/gorilla/websocket"
)

// pixel is one received pixel event; field names match the server's JSON
type pixel struct {
	Type     string `json:"type"`
	X        int    `json:"x"`
	Y        int    `json:"y"`
	Color    string `json:"color"`
	Seq      int64  `json:"seq"`
	Lamport  uint64 `json:"lamport"`
	ServerID string `json:"server_id"`
}

// supersedes must match Supersedes in conflict.go
func supersedes(a, b pixel) bool {
	if a.Seq != 0 || b.Seq != 0 {
		return a.Seq > b.Seq
	}
	if a.Lamport != b.Lamport {
		return a.Lamport > b.Lamport
	}
	return a.ServerID > b.ServerID
}

type point struct{ X, Y int }

type simClient struct {
	id     int
	lt     *loadTest
	server int // index into lt.cfg.servers

	connMu sync.Mutex
	conn   *websocket.Conn

	viewMu sync.Mutex
	view   map[point]pixel // events received since connecting (or since the last resync)
	base   *regionSnap     // set by resync; used for pixels with no event in view

	received, drops atomic.Int64
	lastReadErr     atomic.Value
}

func (c *simClient) dial(ctx context.Context) error {
	conn, _, err := websocket.DefaultDialer.DialContext(ctx, c.lt.cfg.servers[c.server], nil)
	if err != nil {
		return err
	}
	c.connMu.Lock()
	c.conn = conn
	c.connMu.Unlock()
	c.lt.connected.Add(1)
	return nil
}

func (c *simClient) close() {
	c.connMu.Lock()
	if c.conn != nil {
		c.conn.Close()
	}
	c.connMu.Unlock()
}

// readLoop runs until ctx is cancelled, reconnecting if enabled
func (c *simClient) readLoop(ctx context.Context) {
	for {
		c.connMu.Lock()
		conn := c.conn
		c.connMu.Unlock()

		for {
			_, raw, err := conn.ReadMessage()
			if err != nil {
				c.lastReadErr.Store(err.Error())
				break
			}
			c.handle(ctx, raw)
		}

		c.lt.connected.Add(-1)
		if ctx.Err() != nil {
			return
		}
		c.lt.stats.disconnects.Add(1)
		c.drops.Add(1)
		if !c.lt.cfg.reconnect || !c.reconnect(ctx) {
			return
		}
	}
}

// reconnect tries the other servers in turn, then reloads the test region
func (c *simClient) reconnect(ctx context.Context) bool {
	lost := time.Now()
	backoff := 50 * time.Millisecond
	for ctx.Err() == nil {
		c.server = (c.server + 1) % len(c.lt.cfg.servers)
		if err := c.dial(ctx); err == nil {
			if err := c.resync(ctx); err != nil {
				c.lt.logf("client %d resync: %v", c.id, err)
			}
			c.lt.stats.reconnects.Add(1)
			c.lt.stats.reconnectLat.Record(time.Since(lost))
			return true
		}
		select {
		case <-ctx.Done():
		case <-time.After(backoff):
		}
		backoff = min(backoff*2, 2*time.Second)
	}
	return false
}

// resync replaces the view with the region read over HTTP (after a reconnect or a rollback)
func (c *simClient) resync(ctx context.Context) error {
	snap, err := fetchRegion(ctx, c.lt.httpBase(c.server), c.lt.cfg.region)
	if err != nil {
		return err
	}
	c.viewMu.Lock()
	defer c.viewMu.Unlock()
	c.base = snap
	c.view = map[point]pixel{}
	return nil
}

// colorAt returns the client's current color for p, or "" if it never heard about p
func (c *simClient) colorAt(p point) string {
	c.viewMu.Lock()
	defer c.viewMu.Unlock()
	if ev, ok := c.view[p]; ok {
		return ev.Color
	}
	if c.base != nil {
		return c.base.color(p)
	}
	return ""
}

func (c *simClient) handle(ctx context.Context, raw []byte) {
	var msg struct {
		pixel
		Events []json.RawMessage `json:"events"`
	}
	if err := json.Unmarshal(raw, &msg); err != nil {
		return
	}
	switch msg.Type {
	case "pixel":
		c.applyPixel(msg.pixel)
	case "batch":
		c.lt.stats.batches.Add(1)
		for _, e := range msg.Events {
			c.handle(ctx, e)
		}
	case "rollback":
		c.lt.stats.rollbacksSeen.Add(1)
		if err := c.resync(ctx); err != nil {
			c.lt.logf("client %d resync after rollback: %v", c.id, err)
		}
	case "error":
		c.lt.stats.serverErrors.Add(1)
	}
}

func (c *simClient) applyPixel(ev pixel) {
	now := time.Now()
	c.lt.stats.received.Add(1)
	c.received.Add(1)
	if s, ok := c.lt.sent.Load(sentKey{ev.X, ev.Y, ev.Color}); ok {
		s := s.(sentInfo)
		c.lt.stats.deliveryLat.Record(now.Sub(s.at))
		if s.owner == c.id {
			c.lt.stats.echoed.Add(1)
			c.lt.stats.echoLat.Record(now.Sub(s.at))
		}
	}

	p := point{ev.X, ev.Y}
	c.viewMu.Lock()
	// sequencer: events with seq <= the snapshot's are already in base
	if c.base == nil || ev.Seq == 0 || ev.Seq > c.base.seq {
		if cur, ok := c.view[p]; !ok || supersedes(ev, cur) {
			c.view[p] = ev
		}
	}
	c.viewMu.Unlock()
}

// writeLoop sends pixels at cfg.rate per second until ctx is cancelled
func (c *simClient) writeLoop(ctx context.Context, rng *rand.Rand) {
	interval := time.Duration(float64(time.Second) / c.lt.cfg.rate)
	// random start so clients don't all send on the same tick
	select {
	case <-ctx.Done():
		return
	case <-time.After(time.Duration(rng.Int63n(int64(interval)))):
	}
	tick := time.NewTicker(interval)
	defer tick.Stop()

	for {
		p := c.lt.target(rng)
		color := c.lt.nextColor()
		// record before sending so the echo can't arrive first
		c.lt.sent.Store(sentKey{p.X, p.Y, color}, sentInfo{at: time.Now(), owner: c.id})
		msg := fmt.Sprintf(`{"type":"pixel","x":%d,"y":%d,"color":"%s"}`, p.X, p.Y, color)

		c.connMu.Lock()
		c.conn.SetWriteDeadline(time.Now().Add(5 * time.Second))
		err := c.conn.WriteMessage(websocket.TextMessage, []byte(msg))
		c.connMu.Unlock()
		if err != nil {
			c.lt.stats.sendErrors.Add(1)
		} else {
			c.lt.stats.sent.Add(1)
		}

		select {
		case <-ctx.Done():
			return
		case <-tick.C:
		}
	}
}

func (c *simClient) debugState(p point) string {
	c.viewMu.Lock()
	defer c.viewMu.Unlock()
	ev, ok := c.view[p]
	baseSeq := int64(-1)
	if c.base != nil {
		baseSeq = c.base.seq
	}
	return fmt.Sprintf("in_view=%v seq=%d lamport=%d base_seq=%d received=%d drops=%d last_err=%v",
		ok, ev.Seq, ev.Lamport, baseSeq, c.received.Load(), c.drops.Load(), c.lastReadErr.Load())
}
