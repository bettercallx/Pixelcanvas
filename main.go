package main

import (
	"context"
	"log"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/redis/go-redis/v9"
)

func main() {
	cfg := LoadConfig()
	ctx := context.Background()
	registerMetrics(cfg.ServerID)

	// fail fast if Redis is unreachable
	rdb := redis.NewClient(&redis.Options{Addr: cfg.RedisAddr})
	if err := rdb.Ping(ctx).Err(); err != nil {
		log.Fatalf("connect redis %s: %v", cfg.RedisAddr, err)
	}

	canvas, err := NewCanvas(ctx, rdb, cfg.MaxChunks)
	if err != nil {
		log.Fatal(err)
	}

	eventLog := NewEventLog(rdb)
	rollback := &ReverseUndoRollback{
		canvas: canvas,
		log:    eventLog,
	}
	policy, err := NewChunkPolicy(cfg.ChunkPolicy, canvas)
	if err != nil {
		log.Fatal(err)
	}

	resolver, err := NewConflictResolver(cfg.ConflictMode, rdb, cfg.ServerID)
	if err != nil {
		log.Fatal(err)
	}

	hub := NewHub(time.Duration(cfg.BatchMS) * time.Millisecond)
	go hub.Run()

	bc, err := NewBroadcaster(cfg.BroadcastMode, rdb, hub, resolver.Observe)
	if err != nil {
		log.Fatal(err)
	}
	if err := bc.Start(ctx); err != nil {
		log.Fatal(err)
	}

	auth, err := NewAuthFromEnv(cfg.AdminPasswordHash, cfg.SessionSecret)
	if err != nil {
		log.Fatal(err)
	}
	if auth == nil {
		log.Printf("admin login is off (ADMIN_PASSWORD_HASH is not set): history and rollback are unavailable")
	}

	srv := &Server{canvas: canvas, resolver: resolver, policy: policy, hub: hub, bc: bc, rollback: rollback, stats: NewStatsService(cfg.PrometheusURL), events: eventLog, auth: auth}
	r := gin.Default()
	srv.Routes(r)

	log.Printf("server %s listening on :%s (redis=%s chunk_policy=%s broadcast=%s conflict=%s batch_ms=%d max_chunks=%d)",
		cfg.ServerID, cfg.Port, cfg.RedisAddr, cfg.ChunkPolicy, cfg.BroadcastMode, resolver.Name(), cfg.BatchMS, cfg.MaxChunks)
	if err := r.Run(":" + cfg.Port); err != nil {
		log.Fatal(err)
	}
}
