// Prometheus metrics, served on /metrics. Every series carries server_id (see registerMetrics).
package main

import (
	"encoding/json"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/promhttp"
)

// 0.5ms .. ~16s
var latencyBuckets = prometheus.ExponentialBuckets(0.0005, 2, 16)

var (
	connections = prometheus.NewGauge(prometheus.GaugeOpts{
		Name: "pixelcanvas_connections",
		Help: "Open WebSocket connections on this server.",
	})
	slowClientsDropped = prometheus.NewCounter(prometheus.CounterOpts{
		Name: "pixelcanvas_slow_clients_dropped_total",
		Help: "Clients disconnected because their send buffer was full.",
	})
	writes = prometheus.NewCounterVec(prometheus.CounterOpts{
		Name: "pixelcanvas_writes_total",
		Help: "Pixel writes received, by result: applied, stale (lww lost to a newer write), rejected, error.",
	}, []string{"result"})
	redisLatency = prometheus.NewHistogramVec(prometheus.HistogramOpts{
		Name:    "pixelcanvas_redis_seconds",
		Help:    "Redis call latency, by op: apply (conflict-resolved write), publish.",
		Buckets: latencyBuckets,
	}, []string{"op"})
	broadcastDelay = prometheus.NewHistogram(prometheus.HistogramOpts{
		Name:    "pixelcanvas_broadcast_delay_seconds",
		Help:    "Time from a write being accepted (on any server) to this server queuing it for its clients.",
		Buckets: latencyBuckets,
	})
	messagesSent = prometheus.NewCounter(prometheus.CounterOpts{
		Name: "pixelcanvas_messages_sent_total",
		Help: "Frames queued to clients (one batch frame counts once).",
	})
	batchEvents = prometheus.NewHistogram(prometheus.HistogramOpts{
		Name:    "pixelcanvas_batch_events",
		Help:    "Events per batch frame (only when BROADCAST_BATCH_MS > 0).",
		Buckets: prometheus.ExponentialBuckets(1, 2, 10),
	})
)

func registerMetrics(serverID string) {
	reg := prometheus.WrapRegistererWith(prometheus.Labels{"server_id": serverID}, prometheus.DefaultRegisterer)
	reg.MustRegister(connections, slowClientsDropped, writes, redisLatency, broadcastDelay, messagesSent, batchEvents)
}

func metricsHandler() gin.HandlerFunc { return gin.WrapH(promhttp.Handler()) }

func observeSince(h prometheus.Observer, start time.Time) { h.Observe(time.Since(start).Seconds()) }

// acceptedAt is when the origin server accepted a pixel event (its timestamp, in ms); false for other messages
func acceptedAt(msg []byte) (time.Time, bool) {
	var m struct {
		Type      string `json:"type"`
		Timestamp int64  `json:"timestamp"`
	}
	if json.Unmarshal(msg, &m) != nil || m.Type != "pixel" || m.Timestamp == 0 {
		return time.Time{}, false
	}
	return time.UnixMilli(m.Timestamp), true
}
