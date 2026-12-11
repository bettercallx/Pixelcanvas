// server config, loaded from environment variables
package main

import (
	"os"
	"strconv"
)

type Config struct {
	Port              string // server listen on 8080
	ServerID          string // identifies this instance in logs/metrics
	RedisAddr         string // host:port of Redis
	MaxChunks         int    // cap on opened chunks, keeps Redis memory bounded (~12KB per chunk)
	ChunkPolicy       string // new chunks added mode: adjacent or free
	BroadcastMode     string // cross-server broadcast mode: global (sharded in phase 2)
	ConflictMode      string // sequencer or lww
	BatchMS           int    // 0: broadcast each event at once; >0: batch broadcasts per client every BatchMS
	AdminPasswordHash string // bcrypt hash of the admin password; empty switches admin features off
	SessionSecret     string // signs admin session cookies, same value on every server (>= 32 chars)
	PrometheusURL     string // base URL of Prometheus for GET /api/stats, e.g. http://prometheus:9090; empty disables it
}

func LoadConfig() Config {
	host, _ := os.Hostname()
	return Config{
		Port:              getEnv("PORT", "8080"),
		ServerID:          getEnv("SERVER_ID", host),
		RedisAddr:         getEnv("REDIS_ADDR", "localhost:6379"),
		MaxChunks:         getEnvInt("MAX_CHUNKS", 400),
		ChunkPolicy:       getEnv("CHUNK_POLICY", "adjacent"),
		BroadcastMode:     getEnv("BROADCAST_MODE", "global"),
		ConflictMode:      getEnv("CONFLICT_MODE", "sequencer"),
		BatchMS:           getEnvInt("BROADCAST_BATCH_MS", 0),
		PrometheusURL:     getEnv("PROMETHEUS_URL", ""),
		AdminPasswordHash: getEnv("ADMIN_PASSWORD_HASH", ""),
		SessionSecret:     getEnv("SESSION_SECRET", ""),
	}
}

func getEnv(key, fallback string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return fallback
}

func getEnvInt(key string, fallback int) int {
	if v, err := strconv.Atoi(os.Getenv(key)); err == nil && v > 0 {
		return v
	}
	return fallback
}
