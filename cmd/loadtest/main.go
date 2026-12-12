// loadtest simulates many clients drawing on PixelCanvas at once and reports latency,
// throughput, and whether every client ends up with the same canvas as Redis.
//
//	go run ./cmd/loadtest -servers ws://localhost:8080/ws,ws://localhost:8081/ws -clients 200 -rate 2 -hot 1
package main

import (
	"bytes"
	"context"
	"encoding/csv"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"log"
	"math/rand"
	"net/http"
	"net/http/cookiejar"
	"net/url"
	"os"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/redis/go-redis/v9"
)

var chunkSize int // read from the server's GET /api/config in main

type region struct{ X0, Y0, W, H int }

func (r region) contains(p point) bool {
	return p.X >= r.X0 && p.X < r.X0+r.W && p.Y >= r.Y0 && p.Y < r.Y0+r.H
}

type config struct {
	servers   []string
	clients   int
	rate      float64 // pixels per second per client
	duration  time.Duration
	settle    time.Duration // max wait for in-flight messages after sending stops
	hot       int           // >0: all writes go to this many pixels; 0: anywhere in region
	region    region
	seed      int64
	reconnect bool
	jsonOut   string
	csvOut    string
	verbose   bool
	sample    time.Duration // time series interval

	rollbackAt time.Duration // >0: roll back to the start of the test this long into drawing
	redisAddr  string        // read to find the rollback target
	adminPass  string        // rollback is admin-only
}

type sentKey struct {
	X, Y  int
	Color string
}

type sentInfo struct {
	at    time.Time
	owner int
}

type stats struct {
	sent, sendErrors, echoed, received, serverErrors, disconnects, reconnects atomic.Int64
	batches, rollbacksSeen                                                    atomic.Int64
	echoLat, deliveryLat, reconnectLat                                        Histogram
}

type loadTest struct {
	cfg       config
	stats     stats
	connected atomic.Int64
	sent      sync.Map // sentKey -> sentInfo
	colorSeq  atomic.Uint32
	hotPixels []point
}

func main() {
	cfg := parseFlags()
	lt := &loadTest{cfg: cfg}
	n, err := fetchChunkSize(lt.httpBase(0))
	if err != nil {
		log.Fatalf("read chunk size: %v", err)
	}
	chunkSize = n
	if lt.cfg.region.W == 0 { // no -region: the whole first chunk
		lt.cfg.region = region{0, 0, chunkSize, chunkSize}
	}
	lt.pickHotPixels()
	res, err := lt.run()
	if err != nil {
		log.Fatal(err)
	}
	res.print(os.Stdout)
	if cfg.jsonOut != "" {
		data, _ := json.MarshalIndent(res, "", "  ")
		if err := os.WriteFile(cfg.jsonOut, data, 0o644); err != nil {
			log.Fatal(err)
		}
	}
	if cfg.csvOut != "" {
		if err := res.writeCSV(cfg.csvOut); err != nil {
			log.Fatal(err)
		}
	}
	if !res.Convergence.AllConverged {
		os.Exit(2)
	}
}

func parseFlags() config {
	var c config
	var servers, reg string
	flag.StringVar(&servers, "servers", "ws://localhost:8080/ws", "comma-separated WebSocket URLs; clients are spread across them")
	flag.IntVar(&c.clients, "clients", 100, "number of simulated clients")
	flag.Float64Var(&c.rate, "rate", 1, "pixels per second per client")
	flag.DurationVar(&c.duration, "duration", 30*time.Second, "how long clients draw")
	flag.DurationVar(&c.settle, "settle", 30*time.Second, "max wait for in-flight messages before checking convergence")
	flag.IntVar(&c.hot, "hot", 0, "if >0, all writes go to this many pixels (1 = worst-case contention)")
	flag.StringVar(&reg, "region", "", "x0,y0,w,h area to draw in; must be inside open chunks (default: chunk 0,0)")
	flag.Int64Var(&c.seed, "seed", 1, "random seed")
	flag.BoolVar(&c.reconnect, "reconnect", true, "reconnect dropped clients to the next server")
	flag.StringVar(&c.jsonOut, "json", "", "write the summary as JSON to this file")
	flag.StringVar(&c.csvOut, "csv", "", "write the time series to this file")
	flag.DurationVar(&c.sample, "sample", time.Second, "time series interval")
	flag.BoolVar(&c.verbose, "v", false, "log per-client errors")
	flag.DurationVar(&c.rollbackAt, "rollback-at", 0, "if >0, roll back everything drawn so far at this point in the test (needs -redis)")
	flag.StringVar(&c.redisAddr, "redis", "", "Redis address, used to find the rollback target")
	flag.StringVar(&c.adminPass, "admin-password", os.Getenv("ADMIN_PASSWORD"), "admin password for -rollback-at (default $ADMIN_PASSWORD)")
	flag.Parse()

	c.servers = strings.Split(servers, ",")
	if reg != "" { // empty: main fills in chunk 0,0 once it knows the chunk size
		var r region
		if _, err := fmt.Sscanf(reg, "%d,%d,%d,%d", &r.X0, &r.Y0, &r.W, &r.H); err != nil || r.W <= 0 || r.H <= 0 {
			log.Fatalf("bad -region %q", reg)
		}
		c.region = r
	}
	if c.clients <= 0 || c.rate <= 0 {
		log.Fatal("-clients and -rate must be > 0")
	}
	if c.sample <= 0 {
		log.Fatal("-sample must be > 0")
	}
	if c.rollbackAt > 0 && (c.redisAddr == "" || c.adminPass == "") {
		log.Fatal("-rollback-at needs -redis and -admin-password")
	}
	return c
}

func (lt *loadTest) logf(format string, args ...any) {
	if lt.cfg.verbose {
		log.Printf(format, args...)
	}
}

func (lt *loadTest) pickHotPixels() {
	if lt.cfg.hot <= 0 {
		return
	}
	rng := rand.New(rand.NewSource(lt.cfg.seed))
	r := lt.cfg.region
	for range lt.cfg.hot {
		lt.hotPixels = append(lt.hotPixels, point{r.X0 + rng.Intn(r.W), r.Y0 + rng.Intn(r.H)})
	}
}

func (lt *loadTest) target(rng *rand.Rand) point {
	if len(lt.hotPixels) > 0 {
		return lt.hotPixels[rng.Intn(len(lt.hotPixels))]
	}
	r := lt.cfg.region
	return point{r.X0 + rng.Intn(r.W), r.Y0 + rng.Intn(r.H)}
}

// every write gets a different color (until 2^24 writes), so an echo identifies its send
func (lt *loadTest) nextColor() string {
	return fmt.Sprintf("#%06x", lt.colorSeq.Add(1)&0xffffff)
}

func fetchChunkSize(base string) (int, error) {
	resp, err := http.Get(base + "/api/config")
	if err != nil {
		return 0, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return 0, fmt.Errorf("GET /api/config: HTTP %d", resp.StatusCode)
	}
	var cfg struct {
		ChunkSize int `json:"chunk_size"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&cfg); err != nil {
		return 0, err
	}
	if cfg.ChunkSize <= 0 {
		return 0, fmt.Errorf("GET /api/config: bad chunk_size %d", cfg.ChunkSize)
	}
	return cfg.ChunkSize, nil
}

// ws://host:port/ws -> http://host:port
func (lt *loadTest) httpBase(server int) string {
	u, err := url.Parse(lt.cfg.servers[server])
	if err != nil {
		return ""
	}
	scheme := "http"
	if u.Scheme == "wss" {
		scheme = "https"
	}
	return scheme + "://" + u.Host
}

func (lt *loadTest) run() (*result, error) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	clients := make([]*simClient, lt.cfg.clients)
	for i := range clients {
		clients[i] = &simClient{id: i, lt: lt, server: i % len(lt.cfg.servers), view: map[point]pixel{}}
	}

	// connect everyone before anyone draws, so no client misses early events
	log.Printf("connecting %d clients to %d server(s)", len(clients), len(lt.cfg.servers))
	connectStart := time.Now()
	if err := connectAll(ctx, clients, 50); err != nil {
		return nil, err
	}
	connectTime := time.Since(connectStart)
	for _, c := range clients {
		go c.readLoop(ctx)
	}

	series := lt.startSeries(ctx)

	log.Printf("drawing for %s (%.1f px/s per client, hot=%d)", lt.cfg.duration, lt.cfg.rate, lt.cfg.hot)
	drawCtx, stopDrawing := context.WithTimeout(ctx, lt.cfg.duration)
	defer stopDrawing()
	var rb *rollbackResult
	var rbDone chan struct{}
	if lt.cfg.rollbackAt > 0 {
		target, err := latestEventID(ctx, lt.cfg.redisAddr)
		if err != nil {
			return nil, err
		}
		rb, rbDone = &rollbackResult{Target: target}, make(chan struct{})
		go func() {
			defer close(rbDone)
			time.Sleep(lt.cfg.rollbackAt)
			lt.rollback(ctx, rb)
		}()
	}
	var wg sync.WaitGroup
	start := time.Now()
	for _, c := range clients {
		wg.Add(1)
		go func() {
			defer wg.Done()
			c.writeLoop(drawCtx, rand.New(rand.NewSource(lt.cfg.seed+int64(c.id)+1)))
		}()
	}
	wg.Wait()
	drawTime := time.Since(start)
	if rbDone != nil {
		<-rbDone
	}

	log.Printf("waiting for in-flight messages (up to %s)", lt.cfg.settle)
	settled := lt.waitQuiet(lt.cfg.settle, time.Second)

	conv, err := lt.checkConvergence(ctx, clients)
	cancel()
	for _, c := range clients {
		c.close()
	}
	if err != nil {
		return nil, err
	}
	res := lt.result(connectTime, drawTime, series.stop(), conv)
	res.Settled = settled
	res.Rollback = rb
	return res, nil
}

// waitQuiet returns true once no message arrives for quiet, false if max passes first
func (lt *loadTest) waitQuiet(max, quiet time.Duration) bool {
	deadline := time.Now().Add(max)
	last, lastChange := lt.stats.received.Load(), time.Now()
	for time.Now().Before(deadline) {
		time.Sleep(100 * time.Millisecond)
		if n := lt.stats.received.Load(); n != last {
			last, lastChange = n, time.Now()
		} else if time.Since(lastChange) >= quiet {
			return true
		}
	}
	return false
}

func connectAll(ctx context.Context, clients []*simClient, parallel int) error {
	sem := make(chan struct{}, parallel)
	errs := make(chan error, len(clients))
	var wg sync.WaitGroup
	for _, c := range clients {
		wg.Add(1)
		sem <- struct{}{}
		go func() {
			defer wg.Done()
			defer func() { <-sem }()
			if err := c.dial(ctx); err != nil {
				errs <- fmt.Errorf("client %d connect %s: %w", c.id, c.lt.cfg.servers[c.server], err)
			}
		}()
	}
	wg.Wait()
	close(errs)
	return <-errs // nil if no errors
}

// ---- convergence

type regionSnap struct {
	r      region
	seq    int64
	chunks map[point][]byte // chunk coord -> RGB bytes
}

func (s *regionSnap) color(p point) string {
	cc := point{floorDiv(p.X, chunkSize), floorDiv(p.Y, chunkSize)}
	data := s.chunks[cc]
	off := ((p.Y-cc.Y*chunkSize)*chunkSize + (p.X - cc.X*chunkSize)) * 3
	if off+3 > len(data) {
		return ""
	}
	return fmt.Sprintf("#%02x%02x%02x", data[off], data[off+1], data[off+2])
}

func floorDiv(a, b int) int {
	q := a / b
	if a%b != 0 && a < 0 {
		q--
	}
	return q
}

// fetchRegion reads every chunk overlapping r; seq is the smallest X-Canvas-Seq seen, so
// events after it are never mistaken as already included
func fetchRegion(ctx context.Context, base string, r region) (*regionSnap, error) {
	snap := &regionSnap{r: r, chunks: map[point][]byte{}, seq: -1}
	for cy := floorDiv(r.Y0, chunkSize); cy <= floorDiv(r.Y0+r.H-1, chunkSize); cy++ {
		for cx := floorDiv(r.X0, chunkSize); cx <= floorDiv(r.X0+r.W-1, chunkSize); cx++ {
			req, _ := http.NewRequestWithContext(ctx, "GET", fmt.Sprintf("%s/api/chunk/%d/%d", base, cx, cy), nil)
			resp, err := http.DefaultClient.Do(req)
			if err != nil {
				return nil, err
			}
			data, err := io.ReadAll(resp.Body)
			resp.Body.Close()
			if err != nil {
				return nil, err
			}
			if resp.StatusCode != http.StatusOK {
				return nil, fmt.Errorf("GET chunk %d,%d: %s", cx, cy, resp.Status)
			}
			snap.chunks[point{cx, cy}] = data
			if s, err := strconv.ParseInt(resp.Header.Get("X-Canvas-Seq"), 10, 64); err == nil && (snap.seq < 0 || s < snap.seq) {
				snap.seq = s
			}
		}
	}
	snap.seq = max(snap.seq, 0)
	return snap, nil
}

type convergence struct {
	AllConverged     bool `json:"all_converged"`
	ClientsChecked   int  `json:"clients_checked"`
	ClientsConverged int  `json:"clients_converged"`
	PixelsWritten    int  `json:"pixels_written"`
	WrongPixels      int  `json:"wrong_pixels"`   // client shows a different color than Redis
	MissingPixels    int  `json:"missing_pixels"` // client never heard about a written pixel
}

func (lt *loadTest) checkConvergence(ctx context.Context, clients []*simClient) (convergence, error) {
	snap, err := fetchRegion(ctx, lt.httpBase(0), lt.cfg.region)
	if err != nil {
		return convergence{}, fmt.Errorf("read canvas for convergence check: %w", err)
	}

	// pixels at least one client got an event for
	written := map[point]bool{}
	for _, c := range clients {
		c.viewMu.Lock()
		for p := range c.view {
			written[p] = true
		}
		c.viewMu.Unlock()
	}

	conv := convergence{ClientsChecked: len(clients), PixelsWritten: len(written)}
	for _, c := range clients {
		ok := true
		for p := range written {
			switch got := c.colorAt(p); {
			case got == "":
				conv.MissingPixels++
				ok = false
			case got != snap.color(p):
				conv.WrongPixels++
				ok = false
				lt.logf("client %d (%s) pixel %v: has %s, Redis has %s", c.id, c.debugState(p), p, got, snap.color(p))
			}
		}
		if ok {
			conv.ClientsConverged++
		}
	}
	conv.AllConverged = conv.ClientsConverged == conv.ClientsChecked
	return conv, nil
}

// ---- time series

// sample covers one -sample interval; rates are per second
type sample struct {
	T           float64 `json:"t"` // seconds since drawing started, at the end of the interval
	Sent        float64 `json:"sent"`
	Echoed      float64 `json:"echoed"`
	Received    float64 `json:"received"`
	Disconnects int64   `json:"disconnects"` // in this interval
	Connected   int64   `json:"connected"`
}

type seriesRecorder struct {
	mu      sync.Mutex
	samples []sample
	done    chan struct{}
}

func (lt *loadTest) startSeries(ctx context.Context) *seriesRecorder {
	s := &seriesRecorder{done: make(chan struct{})}
	every := lt.cfg.sample
	go func() {
		defer close(s.done)
		tick := time.NewTicker(every)
		defer tick.Stop()
		start := time.Now()
		var prevSent, prevEcho, prevRecv, prevDisc int64
		perSec := func(d int64) float64 { return float64(d) / every.Seconds() }
		for {
			select {
			case <-ctx.Done():
				return
			case <-tick.C:
			}
			sent, echo, recv, disc := lt.stats.sent.Load(), lt.stats.echoed.Load(), lt.stats.received.Load(), lt.stats.disconnects.Load()
			s.mu.Lock()
			s.samples = append(s.samples, sample{
				T:           time.Since(start).Seconds(),
				Sent:        perSec(sent - prevSent),
				Echoed:      perSec(echo - prevEcho),
				Received:    perSec(recv - prevRecv),
				Disconnects: disc - prevDisc,
				Connected:   lt.connected.Load(),
			})
			s.mu.Unlock()
			prevSent, prevEcho, prevRecv, prevDisc = sent, echo, recv, disc
		}
	}()
	return s
}

func (s *seriesRecorder) stop() []sample {
	<-s.done
	return s.samples
}

// ---- results

type result struct {
	Config struct {
		Servers  []string `json:"servers"`
		Clients  int      `json:"clients"`
		Rate     float64  `json:"rate_per_client"`
		Duration string   `json:"duration"`
		Hot      int      `json:"hot_pixels"`
		Region   region   `json:"region"`
	} `json:"config"`
	ConnectSeconds float64         `json:"connect_seconds"`
	Sent           int64           `json:"sent"`
	SendErrors     int64           `json:"send_errors"`
	Echoed         int64           `json:"echoed"`
	NotEchoed      int64           `json:"not_echoed"` // lost, rejected as stale (lww), or errored
	Received       int64           `json:"received"`
	ServerErrors   int64           `json:"server_errors"`
	Disconnects    int64           `json:"disconnects"`
	Reconnects     int64           `json:"reconnects"`
	WritesPerSec   float64         `json:"writes_per_sec"`
	DeliveredPerS  float64         `json:"deliveries_per_sec"`
	EchoLatency    LatencySummary  `json:"echo_latency"`     // sender sends -> sender gets it back
	DeliveryLat    LatencySummary  `json:"delivery_latency"` // sender sends -> any client gets it
	ReconnectLat   LatencySummary  `json:"reconnect_latency"`
	Batches        int64           `json:"batches"`        // batch frames received (server BROADCAST_BATCH_MS > 0)
	RollbacksSeen  int64           `json:"rollbacks_seen"` // rollback messages received, summed over clients
	Rollback       *rollbackResult `json:"rollback,omitempty"`
	Settled        bool            `json:"settled"` // false: still receiving when -settle ran out
	Convergence    convergence     `json:"convergence"`
	Series         []sample        `json:"series"`
}

func (lt *loadTest) result(connect, draw time.Duration, series []sample, conv convergence) *result {
	s := &lt.stats
	r := &result{
		ConnectSeconds: connect.Seconds(),
		Sent:           s.sent.Load(),
		SendErrors:     s.sendErrors.Load(),
		Echoed:         s.echoed.Load(),
		Received:       s.received.Load(),
		ServerErrors:   s.serverErrors.Load(),
		Disconnects:    s.disconnects.Load(),
		Reconnects:     s.reconnects.Load(),
		Batches:        s.batches.Load(),
		RollbacksSeen:  s.rollbacksSeen.Load(),
		WritesPerSec:   float64(s.sent.Load()) / draw.Seconds(),
		DeliveredPerS:  float64(s.received.Load()) / draw.Seconds(),
		EchoLatency:    s.echoLat.Summary(),
		DeliveryLat:    s.deliveryLat.Summary(),
		ReconnectLat:   s.reconnectLat.Summary(),
		Convergence:    conv,
		Series:         series,
	}
	r.NotEchoed = r.Sent - r.Echoed
	r.Config.Servers = lt.cfg.servers
	r.Config.Clients = lt.cfg.clients
	r.Config.Rate = lt.cfg.rate
	r.Config.Duration = lt.cfg.duration.String()
	r.Config.Hot = lt.cfg.hot
	r.Config.Region = lt.cfg.region
	return r
}

func (r *result) print(w io.Writer) {
	lat := func(name string, l LatencySummary) {
		fmt.Fprintf(w, "  %-10s n=%-8d mean=%.2fms p50=%.2fms p95=%.2fms p99=%.2fms max=%.2fms\n",
			name, l.Count, l.MeanMs, l.P50Ms, l.P95Ms, l.P99Ms, l.MaxMs)
	}
	fmt.Fprintf(w, "\nclients=%d servers=%d rate=%.1f/s duration=%s hot=%d\n",
		r.Config.Clients, len(r.Config.Servers), r.Config.Rate, r.Config.Duration, r.Config.Hot)
	fmt.Fprintf(w, "connect   %.2fs\n", r.ConnectSeconds)
	fmt.Fprintf(w, "writes    sent=%d echoed=%d not_echoed=%d send_errors=%d server_errors=%d\n",
		r.Sent, r.Echoed, r.NotEchoed, r.SendErrors, r.ServerErrors)
	fmt.Fprintf(w, "rate      %.0f writes/s, %.0f deliveries/s\n", r.WritesPerSec, r.DeliveredPerS)
	fmt.Fprintf(w, "conns     disconnects=%d reconnects=%d\n", r.Disconnects, r.Reconnects)
	if r.Batches > 0 {
		fmt.Fprintf(w, "batches   %d frames, %.1f events per frame\n", r.Batches, float64(r.Received)/float64(r.Batches))
	}
	if rb := r.Rollback; rb != nil {
		fmt.Fprintf(w, "rollback  target=%s status=%d took=%.0fms seen_by=%d clients %s\n",
			rb.Target, rb.Status, rb.DurationMs, r.RollbacksSeen, rb.Error)
	}
	fmt.Fprintln(w, "latency")
	lat("echo", r.EchoLatency)
	lat("delivery", r.DeliveryLat)
	if r.ReconnectLat.Count > 0 {
		lat("reconnect", r.ReconnectLat)
	}
	if !r.Settled {
		fmt.Fprintln(w, "WARNING   messages were still arriving when -settle ran out; convergence is not final")
	}
	c := r.Convergence
	fmt.Fprintf(w, "converged %d/%d clients (pixels written=%d, wrong=%d, missing=%d)\n",
		c.ClientsConverged, c.ClientsChecked, c.PixelsWritten, c.WrongPixels, c.MissingPixels)
}

func (r *result) writeCSV(path string) error {
	f, err := os.Create(path)
	if err != nil {
		return err
	}
	defer f.Close()
	w := csv.NewWriter(f)
	w.Write([]string{"t", "sent", "echoed", "received", "disconnects", "connected"})
	f64 := func(v float64) string { return strconv.FormatFloat(v, 'f', 2, 64) }
	for _, s := range r.Series {
		w.Write([]string{f64(s.T), f64(s.Sent), f64(s.Echoed), f64(s.Received),
			strconv.FormatInt(s.Disconnects, 10), strconv.FormatInt(s.Connected, 10)})
	}
	w.Flush()
	return w.Error()
}

// ---- rollback

type rollbackResult struct {
	Target     string  `json:"target"`
	Status     int     `json:"status"`
	DurationMs float64 `json:"duration_ms"`
	Error      string  `json:"error,omitempty"`
}

// latestEventID is the newest entry in the event log; rolling back to it undoes everything after
func latestEventID(ctx context.Context, addr string) (string, error) {
	rdb := redis.NewClient(&redis.Options{Addr: addr})
	defer rdb.Close()
	msgs, err := rdb.XRevRangeN(ctx, "canvas:events", "+", "-", 1).Result()
	if err != nil {
		return "", fmt.Errorf("read rollback target: %w", err)
	}
	if len(msgs) == 0 {
		return "", errors.New("event log is empty; draw something before using -rollback-at")
	}
	return msgs[0].ID, nil
}

// adminClient logs in and returns a client that sends the session cookie
func (lt *loadTest) adminClient(ctx context.Context) (*http.Client, error) {
	jar, _ := cookiejar.New(nil)
	client := &http.Client{Jar: jar, Timeout: 30 * time.Second}
	body, _ := json.Marshal(map[string]string{"username": "admin", "password": lt.cfg.adminPass})
	req, _ := http.NewRequestWithContext(ctx, "POST", lt.httpBase(0)+"/api/login", bytes.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	resp, err := client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("login: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		msg, _ := io.ReadAll(resp.Body)
		return nil, fmt.Errorf("login: %d %s", resp.StatusCode, strings.TrimSpace(string(msg)))
	}
	return client, nil
}

func (lt *loadTest) rollback(ctx context.Context, rb *rollbackResult) {
	client, err := lt.adminClient(ctx)
	if err != nil {
		rb.Error = err.Error()
		return
	}
	log.Printf("rolling back to %s", rb.Target)
	body, _ := json.Marshal(map[string]string{"target_id": rb.Target})
	req, _ := http.NewRequestWithContext(ctx, "POST", lt.httpBase(0)+"/api/rollback", bytes.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	start := time.Now()
	resp, err := client.Do(req)
	rb.DurationMs = ms(time.Since(start))
	if err != nil {
		rb.Error = err.Error()
		return
	}
	defer resp.Body.Close()
	rb.Status = resp.StatusCode
	if resp.StatusCode != http.StatusOK {
		msg, _ := io.ReadAll(resp.Body)
		rb.Error = strings.TrimSpace(string(msg))
	}
}
