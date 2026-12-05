package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"strconv"
	"time"
)

// version is overridden at build time: -ldflags "-X main.version=v1".
var version = "dev"

const (
	listenAddr = ":8080"

	defaultStartupDelay = 10 * time.Second
	maxStartupDelay     = 60 * time.Second

	maxSlowMS = 30000
)

type identity struct {
	Hostname string `json:"hostname"`
	PodIP    string `json:"pod_ip"`
	Version  string `json:"version"`
}

func main() {
	logger := slog.New(slog.NewJSONHandler(os.Stdout, nil))
	if err := run(logger); err != nil {
		logger.Error("fatal", "err", err)
		os.Exit(1)
	}
}

func run(logger *slog.Logger) error {
	delay, err := parseStartupDelay(os.Getenv("STARTUP_DELAY"))
	if err != nil {
		return fmt.Errorf("STARTUP_DELAY: %w", err)
	}
	hostname, err := os.Hostname()
	if err != nil {
		return fmt.Errorf("hostname: %w", err)
	}
	// Identity never changes after startup, so marshal it once and reuse the bytes.
	body, err := json.Marshal(identity{Hostname: hostname, PodIP: os.Getenv("POD_IP"), Version: version})
	if err != nil {
		return fmt.Errorf("marshal identity: %w", err)
	}

	// Sleep BEFORE listening on purpose. With no readiness probe the Pod is
	// Ready while nothing listens, so clients get conn_refused (PRD C1).
	logger.Info("starting", "version", version, "hostname", hostname, "startup_delay", delay.String())
	time.Sleep(delay)

	srv := &http.Server{
		Addr:              listenAddr,
		Handler:           logRequests(logger, newMux(logger, body)),
		ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout:       10 * time.Second,
		WriteTimeout:      35 * time.Second, // must exceed maxSlowMS
		IdleTimeout:       60 * time.Second,
		ErrorLog:          slog.NewLogLogger(logger.Handler(), slog.LevelError),
	}

	// Intentionally NO SIGTERM handling in v1/v2: the default action kills the
	// process at once, dropping in-flight requests (PRD C1). Phase 6 adds
	// signal.NotifyContext + srv.Shutdown.
	logger.Info("listening", "addr", listenAddr)
	return fmt.Errorf("serve: %w", srv.ListenAndServe())
}

func newMux(logger *slog.Logger, whoami []byte) *http.ServeMux {
	mux := http.NewServeMux()

	mux.HandleFunc("GET /whoami", func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(w, whoami)
	})

	mux.HandleFunc("GET /crash", func(_ http.ResponseWriter, r *http.Request) {
		// Logged here because the request middleware never gets to log this request.
		logger.Warn("crash requested", "remote_addr", r.RemoteAddr)
		os.Exit(1)
	})

	mux.HandleFunc("GET /slow", func(w http.ResponseWriter, r *http.Request) {
		ms, err := parseMS(r.URL.Query().Get("ms"))
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		// Stop waiting if the client goes away, so abandoned requests don't keep
		// a goroutine sleeping for up to 30s.
		t := time.NewTimer(time.Duration(ms) * time.Millisecond)
		defer t.Stop()
		select {
		case <-t.C:
			writeJSON(w, whoami)
		case <-r.Context().Done():
		}
	})

	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		_, _ = w.Write([]byte("ok"))
	})

	return mux
}

func writeJSON(w http.ResponseWriter, body []byte) {
	w.Header().Set("Content-Type", "application/json")
	// A write error means the client disconnected; nothing useful to do.
	_, _ = w.Write(body)
}

// parseMS validates the /slow ms parameter: an integer in [0, maxSlowMS].
// strconv.Atoi rejects values that overflow int (ErrRange).
func parseMS(s string) (int, error) {
	if s == "" {
		return 0, errors.New("ms is required")
	}
	n, err := strconv.Atoi(s)
	if err != nil {
		return 0, fmt.Errorf("ms must be an integer: %w", err)
	}
	if n < 0 || n > maxSlowMS {
		return 0, fmt.Errorf("ms must be in [0, %d]", maxSlowMS)
	}
	return n, nil
}

// parseStartupDelay returns the default when s is empty. Otherwise s must be a
// Go duration in [0, maxStartupDelay]. Invalid input is an error (fail closed).
func parseStartupDelay(s string) (time.Duration, error) {
	if s == "" {
		return defaultStartupDelay, nil
	}
	d, err := time.ParseDuration(s)
	if err != nil {
		return 0, fmt.Errorf("invalid duration: %w", err)
	}
	if d < 0 || d > maxStartupDelay {
		return 0, fmt.Errorf("must be in [0, %s], got %s", maxStartupDelay, d)
	}
	return d, nil
}

// statusRecorder captures the status code for the access log.
type statusRecorder struct {
	http.ResponseWriter
	status int
}

func (r *statusRecorder) WriteHeader(code int) {
	r.status = code
	r.ResponseWriter.WriteHeader(code)
}

func logRequests(logger *slog.Logger, next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		start := time.Now()
		rec := &statusRecorder{ResponseWriter: w, status: http.StatusOK}
		next.ServeHTTP(rec, r)
		logger.Info("request",
			"method", r.Method,
			"path", r.URL.Path,
			"status", rec.status,
			"duration_ms", float64(time.Since(start).Microseconds())/1000,
			"remote_addr", r.RemoteAddr,
		)
	})
}
