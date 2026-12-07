package main

import (
	"errors"
	"io"
	"net"
	"net/url"
	"os"
	"syscall"
	"testing"
	"time"
)

func TestParseConfig(t *testing.T) {
	const u = "http://localhost:8080/whoami"

	c, err := parseConfig([]string{"-url", u})
	if err != nil {
		t.Fatalf("defaults: unexpected err: %v", err)
	}
	want := config{url: u, rps: 50, duration: 60 * time.Second, keepalive: true, timeout: 2 * time.Second}
	if c != want {
		t.Fatalf("defaults: got %+v, want %+v", c, want)
	}

	c, err = parseConfig([]string{"-url", u, "-keepalive=false"})
	if err != nil || c.keepalive {
		t.Fatalf("-keepalive=false: got %+v, err %v", c, err)
	}

	bad := [][]string{
		{},                                // -url missing
		{"-url", "localhost:8080/whoami"}, // no scheme
		{"-url", "ftp://host/x"},          // wrong scheme
		{"-url", "http:///whoami"},        // no host
		{"-url", u, "-rps", "0"},
		{"-url", u, "-rps", "1001"},
		{"-url", u, "-duration", "0s"},
		{"-url", u, "-duration", "-5s"},
		{"-url", u, "-duration", "2h"},
		{"-url", u, "-timeout", "0s"},
		{"-url", u, "-timeout", "61s"},
		{"-url", u, "extra"}, // stray positional arg
	}
	for _, args := range bad {
		if _, err := parseConfig(args); err == nil {
			t.Errorf("parseConfig(%q): want error, got nil", args)
		}
	}
}

// timeoutErr is a net.Error that reports a timeout, like the one http.Client
// returns when Client.Timeout expires.
type timeoutErr struct{}

func (timeoutErr) Error() string   { return "timeout" }
func (timeoutErr) Timeout() bool   { return true }
func (timeoutErr) Temporary() bool { return true }

// wrap mimics how http.Client surfaces transport errors: *url.Error → *net.OpError → syscall.
func wrap(op string, err error) error {
	return &url.Error{Op: "Get", URL: "http://x", Err: &net.OpError{Op: op, Net: "tcp", Err: os.NewSyscallError(op, err)}}
}

func TestClassifyErr(t *testing.T) {
	tests := []struct {
		name string
		err  error
		want string
	}{
		{"refused", wrap("connect", syscall.ECONNREFUSED), classConnRefused},
		{"reset", wrap("read", syscall.ECONNRESET), classConnReset},
		{"timeout", &url.Error{Op: "Get", URL: "http://x", Err: timeoutErr{}}, classTimeout},
		{"eof", &url.Error{Op: "Get", URL: "http://x", Err: io.EOF}, classEOF},
		{"other", errors.New("boom"), classOther},
	}
	for _, tt := range tests {
		if got := classifyErr(tt.err); got != tt.want {
			t.Errorf("%s: classifyErr = %q, want %q", tt.name, got, tt.want)
		}
	}
}

func TestPercentile(t *testing.T) {
	var d []time.Duration
	for i := 1; i <= 100; i++ {
		d = append(d, time.Duration(i))
	}
	tests := []struct {
		in   []time.Duration
		p    float64
		want time.Duration
	}{
		{nil, 50, 0},
		{[]time.Duration{7}, 50, 7},
		{[]time.Duration{7}, 99, 7},
		{d, 50, 50},
		{d, 99, 99},
		{d, 100, 100},
	}
	for _, tt := range tests {
		if got := percentile(tt.in, tt.p); got != tt.want {
			t.Errorf("percentile(len=%d, p%v) = %v, want %v", len(tt.in), tt.p, got, tt.want)
		}
	}
}

// TestWindowLine covers the per-second progress line (O1): this second's
// counts by error class (fixed order, zeros omitted) and by version (sorted,
// %q-escaped because the value comes from the server), then a reset.
func TestWindowLine(t *testing.T) {
	w := newWindow()
	w.add(result{version: "v2"})
	w.add(result{version: "v1"})
	w.add(result{version: "v1"})
	w.add(result{class: classEOF})
	w.add(result{class: classConnRefused})
	w.add(result{class: classConnRefused})
	w.add(result{version: "x\ny"})

	got := w.line()
	want := `win ok=4 errors=3 conn_refused=2 eof=1 | ver "v1"=2 "v2"=1 "x\ny"=1`
	if got != want {
		t.Fatalf("line:\n got %s\nwant %s", got, want)
	}

	if got := w.line(); got != "win ok=0 errors=0 | ver" {
		t.Fatalf("after reset: got %q", got)
	}
}
