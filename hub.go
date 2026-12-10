// manage all connections on this server + broadcast
// c.Send is only written to and closed inside Run(), so a send can never hit a closed channel
package main

import (
	"bytes"
	"time"
)

const maxBatchEvents = 500 // flush early so one frame stays small

type Hub struct {
	clients    map[*Client]struct{}
	Broadcast  chan []byte // messages to send to every client on this server
	Register   chan *Client
	Unregister chan *Client
	direct     chan directMessage // messages for a single client, see SendTo

	batchInterval time.Duration // 0: send each broadcast at once; >0: one {"type":"batch"} frame per interval
	pending       [][]byte
}

type directMessage struct {
	client *Client
	msg    []byte
}

func NewHub(batchInterval time.Duration) *Hub {
	return &Hub{
		batchInterval: batchInterval,
		clients:       make(map[*Client]struct{}),
		Broadcast:     make(chan []byte, 256),
		Register:      make(chan *Client),
		Unregister:    make(chan *Client),
		direct:        make(chan directMessage, 64),
	}
}

func (h *Hub) Run() {
	var flush <-chan time.Time // nil (never fires) when batching is off
	if h.batchInterval > 0 {
		t := time.NewTicker(h.batchInterval)
		defer t.Stop()
		flush = t.C
	}
	for {
		select {
		case c := <-h.Register:
			h.clients[c] = struct{}{}
			connections.Inc()

		case c := <-h.Unregister:
			// a slow client may already be removed
			if _, ok := h.clients[c]; ok {
				h.remove(c)
			}

		case msg := <-h.Broadcast:
			if h.batchInterval == 0 {
				observeBroadcastDelay(msg)
				h.deliverAll(msg)
				continue
			}
			h.pending = append(h.pending, msg)
			if len(h.pending) >= maxBatchEvents {
				h.flushBatch()
			}

		case <-flush:
			h.flushBatch()

		case d := <-h.direct:
			// the client may have left while the message was queued
			if _, ok := h.clients[d.client]; ok {
				h.deliver(d.client, d.msg)
			}
		}
	}
}

func (h *Hub) deliverAll(msg []byte) {
	messagesSent.Add(float64(len(h.clients)))
	for c := range h.clients {
		h.deliver(c, msg)
	}
}

// flushBatch wraps the pending messages as {"type":"batch","events":[...]} in arrival order
func (h *Hub) flushBatch() {
	if len(h.pending) == 0 {
		return
	}
	for _, m := range h.pending {
		observeBroadcastDelay(m)
	}
	batchEvents.Observe(float64(len(h.pending)))
	var b bytes.Buffer
	b.WriteString(`{"type":"batch","events":[`)
	b.Write(bytes.Join(h.pending, []byte(",")))
	b.WriteString("]}")
	h.pending = h.pending[:0]
	h.deliverAll(b.Bytes())
}

// SendTo queues a message for one client (e.g. an error reply).
// Never write to c.Send directly from outside the hub: it may already be closed.
func (h *Hub) SendTo(c *Client, msg []byte) {
	h.direct <- directMessage{client: c, msg: msg}
}

// if the client's buffer is full it is too slow, drop it instead of blocking everyone
func (h *Hub) deliver(c *Client, msg []byte) {
	select {
	case c.Send <- msg:
	default:
		slowClientsDropped.Inc()
		h.remove(c)
	}
}

// deletes the client and closes Send, making the writePump exit
func (h *Hub) remove(c *Client) {
	connections.Dec()
	delete(h.clients, c)
	close(c.Send)
}

func observeBroadcastDelay(msg []byte) {
	if t, ok := acceptedAt(msg); ok {
		observeSince(broadcastDelay, t)
	}
}
