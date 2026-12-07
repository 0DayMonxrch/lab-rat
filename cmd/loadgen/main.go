// Command loadgen sends paced HTTP GETs at lab-rat and reports which replica
// answered and how requests failed.
package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"maps"
	"math"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/signal"
	"slices"
	"strings"
	"sync"
	"syscall"
	"time"
)

const (
	maxRPS      = 1000
	maxDuration = time.Hour
	maxTimeout  = 60 * time.Second // /slow can take up to 30s
	maxWorkers  = 1000
	maxBody     = 64 << 10 // bytes read per response
)

const (
	classConnRefused = "conn_refused"
	classConnReset   = "conn_reset"
	classTimeout     = "timeout"
	classEOF         = "eof"
	classHTTP5xx     = "http_5xx"
	classOther       = "other"
)

// errorClasses fixes the report order, so runs are easy to compare.
var errorClasses = []string{classConnRefused, classConnReset, classTimeout, classEOF, classHTTP5xx, classOther}

type config struct {
	url       string
	rps       int
	duration  time.Duration
	keepalive bool
	timeout   time.Duration
}

// identity mirrors lab-rat's /whoami response.
type identity struct {
	Hostname string `json:"hostname"`
	Version  string `json:"version"`
}

// result is one request's outcome. class == "" means success.
type result struct {
	latency  time.Duration
	class    string
	version  string
	hostname string
}

func main() {
	cfg, err := parseConfig(os.Args[1:])
	if errors.Is(err, flag.ErrHelp) {
		os.Exit(0)
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, "loadgen:", err)
		os.Exit(2)
	}
	// Ctrl-C (local) or SIGTERM (kubectl delete pod) ends the run early; the report still prints.
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	run(ctx, cfg, os.Stdout)
}

func parseConfig(args []string) (config, error) {
	fs := flag.NewFlagSet("loadgen", flag.ContinueOnError)
	var c config
	fs.StringVar(&c.url, "url", "", "target URL, e.g. http://lab-rat.lab-rat.svc.cluster.local/whoami (required)")
	fs.IntVar(&c.rps, "rps", 50, fmt.Sprintf("requests per second, 1..%d", maxRPS))
	fs.DurationVar(&c.duration, "duration", 60*time.Second, fmt.Sprintf("run length, (0, %s]", maxDuration))
	fs.BoolVar(&c.keepalive, "keepalive", true, "reuse connections; false opens a new connection per request")
	fs.DurationVar(&c.timeout, "timeout", 2*time.Second, fmt.Sprintf("per-request timeout, (0, %s]", maxTimeout))
	if err := fs.Parse(args); err != nil {
		return config{}, err
	}

	switch {
	case fs.NArg() > 0:
		return config{}, fmt.Errorf("unexpected arguments: %q", fs.Args())
	case c.url == "":
		return config{}, errors.New("-url is required")
	case c.rps < 1 || c.rps > maxRPS:
		return config{}, fmt.Errorf("-rps must be in [1, %d], got %d", maxRPS, c.rps)
	case c.duration <= 0 || c.duration > maxDuration:
		return config{}, fmt.Errorf("-duration must be in (0, %s], got %s", maxDuration, c.duration)
	case c.timeout <= 0 || c.timeout > maxTimeout:
		return config{}, fmt.Errorf("-timeout must be in (0, %s], got %s", maxTimeout, c.timeout)
	}
	u, err := url.Parse(c.url)
	if err != nil {
		return config{}, fmt.Errorf("-url: %w", err)
	}
	if (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return config{}, fmt.Errorf("-url must be an absolute http(s) URL, got %q", c.url)
	}
	return c, nil
}

// run owns the whole pipeline: pacer (this goroutine) → jobs → workers →
// results → aggregator. Each stage closes the channel it owns once it is done,
// so shutdown runs in order: pacer stops, workers finish in-flight requests,
// aggregator drains and hands back the stats.
func run(ctx context.Context, cfg config, out io.Writer) {
	ctx, cancel := context.WithTimeout(ctx, cfg.duration)
	defer cancel()

	// Enough workers to cover rps × timeout: the worst case where every request
	// hangs until it times out. Capped so a large rps × timeout can't spawn
	// unbounded goroutines.
	workers := min(int(math.Ceil(float64(cfg.rps)*cfg.timeout.Seconds())), maxWorkers)
	client := newClient(cfg, workers)

	jobs := make(chan struct{})
	results := make(chan result, workers)
	var wg sync.WaitGroup
	for range workers {
		wg.Go(func() {
			for range jobs {
				results <- doRequest(client, cfg.url)
			}
		})
	}

	start := time.Now()
	statsDone := make(chan *stats)
	go aggregate(results, out, start, statsDone)

	fmt.Fprintf(out, "loadgen: url=%s rps=%d duration=%s keepalive=%t timeout=%s workers=%d\n",
		cfg.url, cfg.rps, cfg.duration, cfg.keepalive, cfg.timeout, workers)

	sent, skipped := pace(ctx, cfg.rps, jobs)
	close(jobs)
	// In-flight requests are not cancelled. Each is bounded by client.Timeout,
	// so the drain takes at most cfg.timeout. Cancelling them would add fake errors.
	wg.Wait()
	close(results)
	st := <-statsDone
	st.print(out, time.Since(start), sent, skipped)
}

// pace sends one job per tick until ctx ends. If every worker is busy the tick
// is skipped and counted, not queued. Queueing would hide the stall and
// understate latency (coordinated omission).
func pace(ctx context.Context, rps int, jobs chan<- struct{}) (sent, skipped int) {
	t := time.NewTicker(time.Second / time.Duration(rps))
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return sent, skipped
		case <-t.C:
			select {
			case jobs <- struct{}{}:
				sent++
			default:
				skipped++
			}
		}
	}
}

func newClient(cfg config, workers int) *http.Client {
	t := http.DefaultTransport.(*http.Transport).Clone()
	t.DisableKeepAlives = !cfg.keepalive
	// The default MaxIdleConnsPerHost is 2. With more concurrent requests than
	// that, extra connections would be closed after use, so keepalive=true would
	// still churn connections and spread load. That would blur the C2 skew.
	t.MaxIdleConns = workers
	t.MaxIdleConnsPerHost = workers
	// Ignore HTTP_PROXY etc.: a proxy would sit between loadgen and the
	// Service and change the connection pattern being measured.
	t.Proxy = nil
	return &http.Client{Timeout: cfg.timeout, Transport: t}
}

func doRequest(client *http.Client, target string) result {
	start := time.Now()
	resp, err := client.Get(target)
	if err != nil {
		return result{class: classifyErr(err)}
	}
	defer resp.Body.Close()

	body := io.LimitReader(resp.Body, maxBody)
	var id identity
	decErr := json.NewDecoder(body).Decode(&id)
	// Drain the body so the connection can return to the idle pool.
	_, _ = io.Copy(io.Discard, body)
	latency := time.Since(start)

	switch {
	case resp.StatusCode >= 500:
		return result{class: classHTTP5xx}
	case decErr != nil:
		// A connection that dies mid-body surfaces here as a read error,
		// not from client.Get. A JSON syntax error falls through to "other".
		return result{class: classifyErr(decErr)}
	case resp.StatusCode != http.StatusOK:
		return result{class: classOther}
	}
	return result{latency: latency, version: id.Version, hostname: id.Hostname}
}

// classifyErr maps a transport error to a report class (PRD §5).
func classifyErr(err error) string {
	var ne net.Error
	switch {
	case errors.Is(err, syscall.ECONNREFUSED):
		return classConnRefused
	case errors.Is(err, syscall.ECONNRESET):
		return classConnReset
	case errors.As(err, &ne) && ne.Timeout():
		return classTimeout
	case errors.Is(err, io.EOF):
		return classEOF
	default:
		return classOther
	}
}

// stats is owned by the aggregate goroutine until it sends it on done,
// so it needs no lock.
type stats struct {
	ok, errs  int
	versions  map[string]int
	hosts     map[string]int
	classes   map[string]int
	latencies []time.Duration // successful requests only
}

func aggregate(results <-chan result, out io.Writer, start time.Time, done chan<- *stats) {
	st := &stats{versions: map[string]int{}, hosts: map[string]int{}, classes: map[string]int{}}
	win := newWindow()
	tick := time.NewTicker(time.Second)
	defer tick.Stop()
	for {
		select {
		case r, ok := <-results:
			if !ok {
				done <- st
				return
			}
			win.add(r)
			if r.class != "" {
				st.errs++
				st.classes[r.class]++
				continue
			}
			st.ok++
			st.versions[r.version]++
			st.hosts[r.hostname]++
			st.latencies = append(st.latencies, r.latency)
		case <-tick.C:
			fmt.Fprintf(out, "t=%3.0fs ok=%d errors=%d | %s\n", time.Since(start).Seconds(), st.ok, st.errs, win.line())
		}
	}
}

// window holds the counts since the last progress line (O1), so E3 can show
// when errors happened and how the version mix shifted. Owned by aggregate,
// like stats. Results are bucketed by completion time, not send time: a
// request that times out lands in the window where its timeout fired.
type window struct {
	ok, errs int
	classes  map[string]int
	versions map[string]int
}

func newWindow() *window {
	return &window{classes: map[string]int{}, versions: map[string]int{}}
}

func (w *window) add(r result) {
	if r.class != "" {
		w.errs++
		w.classes[r.class]++
		return
	}
	w.ok++
	w.versions[r.version]++
}

// line formats the window and resets it. Classes keep the report order and
// zeros are omitted. Versions are sorted and %q-escaped: they come from the server.
func (w *window) line() string {
	var b strings.Builder
	fmt.Fprintf(&b, "win ok=%d errors=%d", w.ok, w.errs)
	for _, c := range errorClasses {
		if n := w.classes[c]; n > 0 {
			fmt.Fprintf(&b, " %s=%d", c, n)
		}
	}
	b.WriteString(" | ver")
	for _, v := range slices.Sorted(maps.Keys(w.versions)) {
		fmt.Fprintf(&b, " %q=%d", v, w.versions[v])
	}
	*w = *newWindow()
	return b.String()
}

func (s *stats) print(out io.Writer, elapsed time.Duration, sent, skipped int) {
	fmt.Fprintf(out, "\n=== report ===\nelapsed=%s sent=%d ok=%d errors=%d skipped=%d\n",
		elapsed.Round(time.Millisecond), sent, s.ok, s.errs, skipped)
	printCounts(out, "by version", s.versions, s.ok)
	printCounts(out, "by hostname", s.hosts, s.ok)
	fmt.Fprintln(out, "errors by class:")
	for _, c := range errorClasses {
		fmt.Fprintf(out, "  %-13s %d\n", c, s.classes[c])
	}
	slices.Sort(s.latencies)
	fmt.Fprintf(out, "latency (ok only): p50=%s p99=%s\n", percentile(s.latencies, 50), percentile(s.latencies, 99))
}

// printCounts prints keys sorted. %q escapes control characters, since the
// values come from the server.
func printCounts(out io.Writer, title string, m map[string]int, total int) {
	fmt.Fprintf(out, "%s:\n", title)
	for _, k := range slices.Sorted(maps.Keys(m)) {
		fmt.Fprintf(out, "  %-40q %6d  %5.1f%%\n", k, m[k], 100*float64(m[k])/float64(total))
	}
}

// percentile uses the nearest-rank method on an ascending slice.
func percentile(sorted []time.Duration, p float64) time.Duration {
	n := len(sorted)
	if n == 0 {
		return 0
	}
	i := int(math.Ceil(p/100*float64(n))) - 1
	return sorted[max(0, min(i, n-1))]
}
