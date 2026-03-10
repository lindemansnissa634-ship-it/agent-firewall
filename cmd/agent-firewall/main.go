package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httputil"
	"net/url"
	"os"
	"os/signal"
	"strconv"
	"sync"
	"syscall"
	"time"

	"github.com/gorilla/mux"
	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/promhttp"
	"github.com/rs/zerolog"
	"github.com/rs/zerolog/log"
)

// ─── Config ──────────────────────────────────────────────────────────────────

type Config struct {
	ListenAddr     string
	MetricsAddr    string
	Upstream       string
	BudgetUSD      float64
	MaxRounds      int
	MaxDepth       int
	AlertWebhook   string
	TokenRateSigma float64 // z-score threshold for token velocity circuit breaker
}

func configFromEnv() Config {
	getEnv := func(key, fallback string) string {
		if v := os.Getenv(key); v != "" {
			return v
		}
		return fallback
	}
	getFloat := func(key string, fallback float64) float64 {
		if v := os.Getenv(key); v != "" {
			if f, err := strconv.ParseFloat(v, 64); err == nil {
				return f
			}
		}
		return fallback
	}
	getInt := func(key string, fallback int) int {
		if v := os.Getenv(key); v != "" {
			if i, err := strconv.Atoi(v); err == nil {
				return i
			}
		}
		return fallback
	}

	return Config{
		ListenAddr:     getEnv("AFW_LISTEN", ":8080"),
		MetricsAddr:    getEnv("AFW_METRICS_ADDR", ":9090"),
		Upstream:       getEnv("AFW_UPSTREAM", "https://api.openai.com"),
		BudgetUSD:      getFloat("AFW_BUDGET_USD", 2.00),
		MaxRounds:      getInt("AFW_MAX_ROUNDS", 10),
		MaxDepth:       getInt("AFW_MAX_DEPTH", 4),
		AlertWebhook:   getEnv("AFW_ALERT_WEBHOOK", ""),
		TokenRateSigma: getFloat("AFW_TOKEN_RATE_SIGMA", 3.0),
	}
}

// ─── Session State ────────────────────────────────────────────────────────────

// SessionState tracks per-session governance counters.
type SessionState struct {
	mu           sync.Mutex
	ID           string
	Rounds       int
	Depth        int
	TotalTokens  int
	SpendUSD     float64
	TokenHistory []int // rolling window for velocity detection
	Tripped      bool  // circuit breaker state
	CreatedAt    time.Time
	LastActivity time.Time
}

// SessionStore is a simple in-memory store (replace with Redis for multi-instance).
type SessionStore struct {
	mu       sync.RWMutex
	sessions map[string]*SessionState
}

func NewSessionStore() *SessionStore {
	return &SessionStore{sessions: make(map[string]*SessionState)}
}

func (s *SessionStore) GetOrCreate(id string) *SessionState {
	s.mu.Lock()
	defer s.mu.Unlock()
	if ss, ok := s.sessions[id]; ok {
		return ss
	}
	ss := &SessionState{ID: id, CreatedAt: time.Now(), LastActivity: time.Now()}
	s.sessions[id] = ss
	return ss
}

// ─── Policy Engine ────────────────────────────────────────────────────────────

type PolicyResult struct {
	Allowed bool
	Reason  string
	Code    int // HTTP status to return on deny
}

type PolicyEngine struct {
	cfg Config
}

// Evaluate checks all governance rules in order.
// Called BEFORE the request is forwarded upstream.
func (p *PolicyEngine) Evaluate(ss *SessionState, tokensThisRound int) PolicyResult {
	ss.mu.Lock()
	defer ss.mu.Unlock()

	// 1. Circuit breaker already tripped
	if ss.Tripped {
		return PolicyResult{false, "circuit breaker tripped: session is isolated", http.StatusTooManyRequests}
	}

	// 2. Budget guard
	estimatedNewSpend := estimateCost(tokensThisRound)
	if ss.SpendUSD+estimatedNewSpend > p.cfg.BudgetUSD {
		ss.Tripped = true
		return PolicyResult{false,
			fmt.Sprintf("budget_guard: session spend $%.4f would exceed limit $%.2f", ss.SpendUSD, p.cfg.BudgetUSD),
			http.StatusPaymentRequired}
	}

	// 3. Max rounds
	if ss.Rounds >= p.cfg.MaxRounds {
		ss.Tripped = true
		return PolicyResult{false,
			fmt.Sprintf("policy: max_rounds %d reached", p.cfg.MaxRounds),
			http.StatusTooManyRequests}
	}

	// 4. Max depth
	if ss.Depth >= p.cfg.MaxDepth {
		ss.Tripped = true
		return PolicyResult{false,
			fmt.Sprintf("policy: max_depth %d reached (agent nesting too deep)", p.cfg.MaxDepth),
			http.StatusTooManyRequests}
	}

	// 5. Token velocity circuit breaker (z-score over rolling window)
	if len(ss.TokenHistory) >= 5 {
		if zScore(ss.TokenHistory, tokensThisRound) > p.cfg.TokenRateSigma {
			ss.Tripped = true
			return PolicyResult{false,
				fmt.Sprintf("circuit_breaker: token velocity z-score exceeded %.1fσ (possible loop)", p.cfg.TokenRateSigma),
				http.StatusTooManyRequests}
		}
	}

	// All clear — update counters
	ss.Rounds++
	ss.TotalTokens += tokensThisRound
	ss.SpendUSD += estimateCost(tokensThisRound)
	ss.TokenHistory = append(ss.TokenHistory, tokensThisRound)
	if len(ss.TokenHistory) > 20 {
		ss.TokenHistory = ss.TokenHistory[1:]
	}
	ss.LastActivity = time.Now()

	return PolicyResult{true, "ok", http.StatusOK}
}

// ─── Metrics ──────────────────────────────────────────────────────────────────

var (
	requestsTotal = prometheus.NewCounterVec(prometheus.CounterOpts{
		Name: "afw_requests_total",
		Help: "Total requests proxied by Agent Firewall.",
	}, []string{"session_id", "status"})

	circuitBreakerTrips = prometheus.NewCounterVec(prometheus.CounterOpts{
		Name: "afw_circuit_breaker_trips_total",
		Help: "Number of times circuit breaker fired.",
	}, []string{"reason"})

	sessionSpendGauge = prometheus.NewGaugeVec(prometheus.GaugeOpts{
		Name: "afw_session_spend_usd",
		Help: "Current spend per session in USD.",
	}, []string{"session_id"})
)

func initMetrics() {
	prometheus.MustRegister(requestsTotal, circuitBreakerTrips, sessionSpendGauge)
}

// ─── Proxy Handler ────────────────────────────────────────────────────────────

type FirewallHandler struct {
	proxy    *httputil.ReverseProxy
	store    *SessionStore
	policy   *PolicyEngine
	cfg      Config
	alerter  *Alerter
}

func NewFirewallHandler(cfg Config) (*FirewallHandler, error) {
	upstream, err := url.Parse(cfg.Upstream)
	if err != nil {
		return nil, fmt.Errorf("invalid upstream URL: %w", err)
	}

	proxy := httputil.NewSingleHostReverseProxy(upstream)
	proxy.Director = func(req *http.Request) {
		req.URL.Scheme = upstream.Scheme
		req.URL.Host = upstream.Host
		req.Host = upstream.Host
		// Preserve original Authorization header
		if req.Header.Get("Authorization") == "" {
			req.Header.Set("Authorization", "Bearer "+os.Getenv("OPENAI_API_KEY"))
		}
	}
	proxy.ErrorHandler = func(w http.ResponseWriter, r *http.Request, err error) {
		log.Error().Err(err).Msg("upstream error")
		writeError(w, http.StatusBadGateway, "upstream_error", err.Error())
	}

	return &FirewallHandler{
		proxy:   proxy,
		store:   NewSessionStore(),
		policy:  &PolicyEngine{cfg: cfg},
		cfg:     cfg,
		alerter: NewAlerter(cfg.AlertWebhook),
	}, nil
}

func (h *FirewallHandler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	// Extract session ID from header (default: IP-based fallback)
	sessionID := r.Header.Get("X-Session-Id")
	if sessionID == "" {
		sessionID = r.RemoteAddr
	}

	// Extract depth hint (agent frameworks can set this)
	depth := 0
	if d := r.Header.Get("X-Agent-Depth"); d != "" {
		depth, _ = strconv.Atoi(d)
	}

	ss := h.store.GetOrCreate(sessionID)
	ss.mu.Lock()
	ss.Depth = depth
	ss.mu.Unlock()

	// For non-completion endpoints, pass through directly
	if r.URL.Path != "/v1/chat/completions" && r.URL.Path != "/chat/completions" {
		h.proxy.ServeHTTP(w, r)
		return
	}

	// Evaluate policy (pre-flight; token count unknown so use 0 as pessimistic check)
	result := h.policy.Evaluate(ss, 0)
	if !result.Allowed {
		log.Warn().
			Str("session", sessionID).
			Str("reason", result.Reason).
			Msg("request blocked by firewall")

		circuitBreakerTrips.WithLabelValues(result.Reason).Inc()
		requestsTotal.WithLabelValues(sessionID, "blocked").Inc()

		h.alerter.Send(sessionID, result.Reason)
		writeError(w, result.Code, "agent_firewall", result.Reason)
		return
	}

	sessionSpendGauge.WithLabelValues(sessionID).Set(ss.SpendUSD)
	requestsTotal.WithLabelValues(sessionID, "allowed").Inc()

	log.Info().
		Str("session", sessionID).
		Int("rounds", ss.Rounds).
		Float64("spend_usd", ss.SpendUSD).
		Int("depth", depth).
		Msg("→ upstream")

	h.proxy.ServeHTTP(w, r)
}

// ─── Alerter ──────────────────────────────────────────────────────────────────

type Alerter struct {
	webhookURL string
	client     *http.Client
}

func NewAlerter(url string) *Alerter {
	return &Alerter{webhookURL: url, client: &http.Client{Timeout: 5 * time.Second}}
}

func (a *Alerter) Send(sessionID, reason string) {
	if a.webhookURL == "" {
		return
	}
	payload := map[string]string{
		"text": fmt.Sprintf("🔥 *Agent Firewall tripped*\nSession: `%s`\nReason: %s\nTime: %s",
			sessionID, reason, time.Now().Format(time.RFC3339)),
	}
	body, _ := json.Marshal(payload)
	go func() {
		resp, err := a.client.Post(a.webhookURL, "application/json",
			newBytesReader(body))
		if err != nil {
			log.Error().Err(err).Msg("alert webhook failed")
			return
		}
		resp.Body.Close()
	}()
}

// ─── Helpers ──────────────────────────────────────────────────────────────────

// estimateCost is a rough gpt-4o approximation ($5/1M tokens input+output blended).
func estimateCost(tokens int) float64 {
	return float64(tokens) * 5.0 / 1_000_000
}

// zScore computes the z-score of value relative to the history slice.
func zScore(history []int, value int) float64 {
	if len(history) == 0 {
		return 0
	}
	var sum float64
	for _, v := range history {
		sum += float64(v)
	}
	mean := sum / float64(len(history))
	var variance float64
	for _, v := range history {
		d := float64(v) - mean
		variance += d * d
	}
	variance /= float64(len(history))
	if variance == 0 {
		return 0
	}
	stddev := variance
	// fast integer sqrt approximation
	for i := 0; i < 20; i++ {
		stddev = (stddev + variance/stddev) / 2
	}
	return (float64(value) - mean) / stddev
}

func writeError(w http.ResponseWriter, code int, errType, msg string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	json.NewEncoder(w).Encode(map[string]interface{}{
		"error": map[string]string{
			"type":    errType,
			"message": msg,
			"code":    http.StatusText(code),
		},
	})
}

// newBytesReader wraps []byte in an io.Reader (avoid importing bytes).
func newBytesReader(b []byte) *bytesReader {
	return &bytesReader{data: b}
}

type bytesReader struct {
	data []byte
	pos  int
}

func (br *bytesReader) Read(p []byte) (int, error) {
	if br.pos >= len(br.data) {
		return 0, fmt.Errorf("EOF")
	}
	n := copy(p, br.data[br.pos:])
	br.pos += n
	return n, nil
}

// ─── Main ─────────────────────────────────────────────────────────────────────

func main() {
	log.Logger = log.Output(zerolog.ConsoleWriter{Out: os.Stderr, TimeFormat: time.RFC3339})

	cfg := configFromEnv()

	log.Info().
		Str("listen", cfg.ListenAddr).
		Str("upstream", cfg.Upstream).
		Float64("budget_usd", cfg.BudgetUSD).
		Int("max_rounds", cfg.MaxRounds).
		Int("max_depth", cfg.MaxDepth).
		Msg("Agent Firewall starting")

	initMetrics()

	handler, err := NewFirewallHandler(cfg)
	if err != nil {
		log.Fatal().Err(err).Msg("failed to create handler")
	}

	// Main proxy router
	r := mux.NewRouter()
	r.PathPrefix("/v1/").Handler(handler)
	r.HandleFunc("/healthz", func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
		fmt.Fprintln(w, `{"status":"ok"}`)
	})

	proxyServer := &http.Server{
		Addr:         cfg.ListenAddr,
		Handler:      r,
		ReadTimeout:  120 * time.Second,
		WriteTimeout: 120 * time.Second,
		IdleTimeout:  30 * time.Second,
	}

	// Metrics server (separate port)
	metricsServer := &http.Server{
		Addr:    cfg.MetricsAddr,
		Handler: promhttp.Handler(),
	}

	// Graceful shutdown
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	go func() {
		log.Info().Str("addr", cfg.ListenAddr).Msg("proxy listening")
		if err := proxyServer.ListenAndServe(); err != nil && err != http.ErrServerClosed {
			log.Fatal().Err(err).Msg("proxy server error")
		}
	}()

	go func() {
		log.Info().Str("addr", cfg.MetricsAddr).Msg("metrics listening")
		if err := metricsServer.ListenAndServe(); err != nil && err != http.ErrServerClosed {
			log.Error().Err(err).Msg("metrics server error")
		}
	}()

	<-ctx.Done()
	log.Info().Msg("shutting down...")

	shutCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	proxyServer.Shutdown(shutCtx)   //nolint:errcheck
	metricsServer.Shutdown(shutCtx) //nolint:errcheck

	log.Info().Msg("goodbye")
}
