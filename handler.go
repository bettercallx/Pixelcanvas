// HTTP endpoints
// GET  /                    frontend: web/index.html, assets under /static
// GET  /api/config          canvas settings              -> {"chunk_size":16}
// GET  /api/chunks          list open chunks             -> [{"cx":0,"cy":0}, ...]
// GET  /api/chunk/:cx/:cy   raw RGB bytes of one chunk   -> application/octet-stream, chunkBytes long
//                           header X-Canvas-Seq: global seq at read time
// POST /api/chunks          open a chunk {"cx":1,"cy":0} -> 201 / 403 not allowed / 409 already open / 507 max chunks
// GET  /api/events          admin only: recent changes, oldest first, for the History slider -> {"events":[...],"limit":2000,"more":bool}; ?limit=N (max 10000)
// POST /api/rollback        admin only: {"target_id":"<event id>"} restores the canvas to just after that event
// POST /api/login, POST /api/logout, GET /api/me   admin session, see auth_handlers.go
// GET  /admin               the login page
// GET  /api/stats           live numbers from Prometheus -> see Stats in stats.go; 503 if PROMETHEUS_URL is unset or Prometheus is down
// GET  /ws                  websocket upgrade
//
// WebSocket messages (JSON, always with "type")
// browser -> server: {"type":"pixel","x":10,"y":-3,"color":"#ff8800"}
// server -> browser: {"type":"pixel","x":10,"y":-3,"color":"#ff8800","user_id":"...","timestamp":...,"seq":42}
//                    (lww mode sends "lamport" and "server_id" instead of "seq"; apply only if Supersedes)
//                    {"type":"chunk_added","cx":1,"cy":0}
//                    {"type":"batch","events":[...]} when BROADCAST_BATCH_MS > 0: the messages above, in order
//                    {"type":"error","message":"chunk is not open"}
//
// pixel flow: readPump -> handleMessage -> resolver.Apply -> broadcaster.Publish
//             -> Redis -> every server's subscriber -> hub.Broadcast -> writePump

package main

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"log"
	"net/http"
	"strconv"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/gorilla/websocket"
)

const (
	redisTimeout    = 2 * time.Second // per-call budget for Redis calls
	publishAttempts = 3
)

// embedding PixelEvent flattens its fields into the same JSON object
type pixelMessage struct {
	Type string `json:"type"`
	PixelEvent
}

type chunkAddedMessage struct {
	Type string `json:"type"`
	ChunkCoord
}

type errorMessage struct {
	Type    string `json:"type"`
	Message string `json:"message"`
}

type rollbackMessage struct {
	Type     string `json:"type"`
	TargetID string `json:"target_id"`
}

// Server wires the modules together; handlers are its methods
type Server struct {
	canvas   *Canvas
	resolver ConflictResolver
	policy   ChunkPolicy
	hub      *Hub
	bc       Broadcaster
	rollback *ReverseUndoRollback
	stats    *StatsService // nil when PROMETHEUS_URL is not set
	events   *EventLog     // read side of the event log, for GET /api/events
	auth     *Auth         // nil when ADMIN_PASSWORD_HASH is not set: admin routes then answer 403
}

func (s *Server) Routes(r *gin.Engine) {
	r.StaticFile("/", "./web/index.html")
	r.Static("/static", "./web")
	r.GET("/api/config", s.getConfig)
	r.GET("/api/chunks", s.listChunks)
	r.GET("/api/chunk/:cx/:cy", s.getChunk)
	r.POST("/api/chunks", s.addChunk)
	r.POST("/api/rollback", s.requireAdmin(), s.rollbackCanvas)
	r.GET("/api/stats", s.getStats)
	r.GET("/api/events", s.requireAdmin(), s.getEvents)
	r.POST("/api/login", s.login)
	r.POST("/api/logout", s.logout)
	r.GET("/api/me", s.me)
	r.StaticFile("/admin", "./web/admin.html")
	r.GET("/ws", s.serveWS)
	r.GET("/metrics", metricsHandler())
}

// clients read ChunkSize here instead of hardcoding it
func (s *Server) getConfig(c *gin.Context) {
	c.JSON(http.StatusOK, gin.H{"chunk_size": ChunkSize})
}

func (s *Server) getStats(c *gin.Context) {
	if s.stats == nil {
		c.JSON(http.StatusServiceUnavailable, gin.H{"error": ErrStatsDisabled.Error(), "disabled": true})
		return
	}
	st, err := s.stats.Get()
	if err != nil {
		log.Printf("stats: %v", err)
		c.JSON(http.StatusServiceUnavailable, gin.H{"error": "Prometheus is not answering"})
		return
	}
	c.Header("Cache-Control", "no-store")
	c.JSON(http.StatusOK, st)
}

func (s *Server) getEvents(c *gin.Context) {
	if s.events == nil {
		c.JSON(http.StatusServiceUnavailable, gin.H{"error": "event log is not available"})
		return
	}
	limit := clampHistoryLimit(c.Query("limit"))
	ctx, cancel := context.WithTimeout(c.Request.Context(), redisTimeout)
	defer cancel()

	newestFirst, err := s.events.RevRange(ctx, "+", "-", int64(limit))
	if err != nil {
		internalError(c, err)
		return
	}
	c.Header("Cache-Control", "no-store")
	c.JSON(http.StatusOK, buildHistory(newestFirst, limit))
}

func (s *Server) listChunks(c *gin.Context) {
	coords, err := s.canvas.ListChunks(c.Request.Context())
	if err != nil {
		internalError(c, err)
		return
	}
	c.JSON(http.StatusOK, coords)
}

func (s *Server) getChunk(c *gin.Context) {
	cx, errX := strconv.Atoi(c.Param("cx"))
	cy, errY := strconv.Atoi(c.Param("cy"))
	if errX != nil || errY != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "cx and cy must be integers"})
		return
	}
	data, seq, err := s.canvas.GetChunkWithSeq(c.Request.Context(), ChunkCoord{cx, cy})
	if errors.Is(err, ErrChunkNotOpen) {
		c.JSON(http.StatusNotFound, gin.H{"error": err.Error()})
		return
	}
	if err != nil {
		internalError(c, err)
		return
	}
	c.Header("X-Canvas-Seq", strconv.FormatInt(seq, 10))
	c.Data(http.StatusOK, "application/octet-stream", data)
}

func (s *Server) addChunk(c *gin.Context) {
	var cc ChunkCoord
	if err := c.ShouldBindJSON(&cc); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "body must be {\"cx\":int,\"cy\":int}"})
		return
	}
	ctx := c.Request.Context()

	ok, err := s.policy.CanAdd(ctx, cc)
	if err != nil {
		internalError(c, err)
		return
	}
	if !ok {
		c.JSON(http.StatusForbidden, gin.H{"error": "chunk must be next to an open chunk"})
		return
	}

	added, err := s.canvas.AddChunk(ctx, cc)
	if errors.Is(err, ErrMaxChunks) {
		c.JSON(http.StatusInsufficientStorage, gin.H{"error": err.Error()})
		return
	}
	if err != nil {
		internalError(c, err)
		return
	}
	if !added {
		c.JSON(http.StatusConflict, gin.H{"error": "chunk is already open"})
		return
	}

	msg, _ := json.Marshal(chunkAddedMessage{Type: "chunk_added", ChunkCoord: cc})
	if err := s.bc.Publish(ctx, cc, msg); err != nil {
		// the chunk is open in Redis; other clients will see it on their next reload
		log.Printf("publish chunk_added %v: %v", cc, err)
	}
	c.JSON(http.StatusCreated, cc)
}

func (s *Server) rollbackCanvas(c *gin.Context) {
	var req struct {
		TargetID string `json:"target_id"`
	}

	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "body must contain a target_id"})
		return
	}

	ctx, cancel := context.WithTimeout(c.Request.Context(), 2*time.Minute)
	defer cancel()

	if err := s.rollback.Rollback(ctx, req.TargetID); err != nil {
		if errors.Is(err, ErrInvalidRollbackTarget) {
			c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
			return
		}

		if errors.Is(err, ErrUnsupportedEvent) {
			c.JSON(http.StatusUnprocessableEntity, gin.H{"error": err.Error()})
			return
		}

		log.Printf("rollback to %s failed: %v", req.TargetID, err)
		c.JSON(http.StatusInternalServerError, gin.H{"error": "rollback failed"})
		return
	}

	// The rollback has committed. Notify every application server.
	msg, err := json.Marshal(rollbackMessage{
		Type:     "rollback",
		TargetID: req.TargetID,
	})
	if err != nil {
		log.Printf("marshal rollback notification: %v", err)
	} else {
		publishCtx, publishCancel := context.WithTimeout(context.Background(), redisTimeout)
		defer publishCancel()

		if err := s.bc.Publish(publishCtx, ChunkCoord{}, msg); err != nil {
			log.Printf("publish rollback notification: %v", err)
		}
	}

	c.JSON(http.StatusOK, gin.H{
		"status":    "rolled_back",
		"target_id": req.TargetID,
	})
}

var upgrader = websocket.Upgrader{
	CheckOrigin: func(r *http.Request) bool { return true },
}

func (s *Server) serveWS(c *gin.Context) {
	conn, err := upgrader.Upgrade(c.Writer, c.Request, nil)
	if err != nil {
		return // Upgrade already wrote the HTTP error response
	}
	client := NewClient(newClientID(), conn, s.hub)
	s.hub.Register <- client
	go client.writePump()
	go client.readPump(s.handleMessage)
}

// handleMessage runs on the client's readPump goroutine, once per incoming message
func (s *Server) handleMessage(c *Client, raw []byte) {
	var msg pixelMessage
	if err := json.Unmarshal(raw, &msg); err != nil {
		s.sendError(c, "invalid JSON")
		return
	}

	switch msg.Type {
	case "pixel":
		ev := msg.PixelEvent
		ev.UserID = c.ID
		ev.Timestamp = time.Now().UnixMilli()
		ev.Seq, ev.Lamport, ev.ServerID = 0, 0, "" // never trust stamps from the browser

		ctx, cancel := context.WithTimeout(context.Background(), redisTimeout)
		defer cancel()

		start := time.Now()
		ev, err := s.resolver.Apply(ctx, ev)
		observeSince(redisLatency.WithLabelValues("apply"), start)
		if err != nil {
			switch {
			case errors.Is(err, ErrStaleWrite):
				// the winning write is already being broadcast
				writes.WithLabelValues("stale").Inc()
			case errors.Is(err, ErrChunkNotOpen) ||
				errors.Is(err, ErrInvalidColor) ||
				errors.Is(err, ErrRollbackInProgress):
				writes.WithLabelValues("rejected").Inc()
				s.sendError(c, err.Error())
			default:
				writes.WithLabelValues("error").Inc()
				log.Printf("Apply from %s: %v", c.ID, err)
				s.sendError(c, "server error")
			}
			return
		}
		writes.WithLabelValues("applied").Inc()

		out, _ := json.Marshal(pixelMessage{Type: "pixel", PixelEvent: ev})
		cc, _ := locate(ev.X, ev.Y)
		if err := s.publishSaved(cc, out); err != nil {
			// pixel is saved; other clients will get it on their next reload
			log.Printf("publish pixel: %v", err)
		}

	default:
		s.sendError(c, "unknown message type "+strconv.Quote(msg.Type))
	}
}

// publishSaved broadcasts an already-saved write. It gets its own timeout, separate from the
// write's, and retries, since a failure here leaves clients without a pixel that is in Redis.
func (s *Server) publishSaved(cc ChunkCoord, msg []byte) error {
	var err error
	for attempt := 0; attempt < publishAttempts; attempt++ {
		ctx, cancel := context.WithTimeout(context.Background(), redisTimeout)
		start := time.Now()
		err = s.bc.Publish(ctx, cc, msg)
		observeSince(redisLatency.WithLabelValues("publish"), start)
		cancel()
		if err == nil {
			return nil
		}
		time.Sleep(time.Duration(attempt+1) * 50 * time.Millisecond)
	}
	return err
}

func (s *Server) sendError(c *Client, text string) {
	msg, _ := json.Marshal(errorMessage{Type: "error", Message: text})
	s.hub.SendTo(c, msg)
}

// log the real error, show the browser a generic one
func internalError(c *gin.Context, err error) {
	log.Printf("%s %s: %v", c.Request.Method, c.Request.URL.Path, err)
	c.JSON(http.StatusInternalServerError, gin.H{"error": "server error"})
}

// random 16-hex-char id per connection
func newClientID() string {
	b := make([]byte, 8)
	rand.Read(b)
	return hex.EncodeToString(b)
}
