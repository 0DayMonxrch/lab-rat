package main

import (
	"testing"
	"time"
)

func TestParseMS(t *testing.T) {
	tests := []struct {
		in      string
		want    int
		wantErr bool
	}{
		{"0", 0, false},
		{"250", 250, false},
		{"30000", 30000, false},
		{"", 0, true},                     // missing
		{"30001", 0, true},                // above cap
		{"-1", 0, true},                   // negative
		{"1.5", 0, true},                  // non-integer
		{"abc", 0, true},                  // non-numeric
		{" 5", 0, true},                   // whitespace
		{"99999999999999999999", 0, true}, // int overflow
	}
	for _, tt := range tests {
		got, err := parseMS(tt.in)
		if (err != nil) != tt.wantErr {
			t.Errorf("parseMS(%q) err = %v, wantErr %v", tt.in, err, tt.wantErr)
			continue
		}
		if got != tt.want {
			t.Errorf("parseMS(%q) = %d, want %d", tt.in, got, tt.want)
		}
	}
}

func TestParseStartupDelay(t *testing.T) {
	tests := []struct {
		in      string
		want    time.Duration
		wantErr bool
	}{
		{"", 10 * time.Second, false}, // unset → default
		{"0s", 0, false},
		{"500ms", 500 * time.Millisecond, false},
		{"60s", 60 * time.Second, false},
		{"61s", 0, true},                  // above cap
		{"-1s", 0, true},                  // negative
		{"10", 0, true},                   // missing unit
		{"ten", 0, true},                  // garbage
		{"9999999999999999999h", 0, true}, // overflow
	}
	for _, tt := range tests {
		got, err := parseStartupDelay(tt.in)
		if (err != nil) != tt.wantErr {
			t.Errorf("parseStartupDelay(%q) err = %v, wantErr %v", tt.in, err, tt.wantErr)
			continue
		}
		if got != tt.want {
			t.Errorf("parseStartupDelay(%q) = %v, want %v", tt.in, got, tt.want)
		}
	}
}
