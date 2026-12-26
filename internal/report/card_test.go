// SPDX-License-Identifier: PolyForm-Noncommercial-1.0.0

package report

import (
	"strings"
	"testing"
	"time"
)

func TestAvailabilityUsesMeasuredTime(t *testing.T) {
	start := time.Unix(100, 0)
	unknown := Sample{}
	up := Sample{Paths: []PathSample{{Active: true, SRTT: 30 * time.Millisecond}}}
	down := Sample{Silent: true}
	for _, tc := range []struct {
		name    string
		samples []Sample
		want    string
	}{
		{"unknown", []Sample{unknown}, "not yet measured"},
		{"warmup", []Sample{unknown, up}, "all of 1s measured"},
		{"mixed", []Sample{unknown, down, up}, "50.0% of 2s measured (nothing got through 1 time(s), 1s in all)"},
		{"known", []Sample{up, down, up}, "66.7% of 3s (nothing got through 1 time(s), 1s in all)"},
		{"silent", []Sample{down}, "0.0% of 1s (nothing got through 1 time(s), 1s in all)"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := New(start)
			now := start
			for _, s := range tc.samples {
				s.At = now
				c.Observe(s)
				now = now.Add(time.Second)
			}
			got := c.Render(now)
			if !strings.Contains(got, "  available  "+tc.want+"\n") {
				t.Fatalf("want availability %q, got %s", tc.want, got)
			}
		})
	}
}

func TestAvailabilityAtShutdown(t *testing.T) {
	start := time.Unix(100, 0)
	c := New(start)
	c.Observe(Sample{At: start})
	c.Observe(Sample{At: start.Add(time.Second), Paths: []PathSample{{Active: true, SRTT: 30 * time.Millisecond}}})
	got := c.Render(start.Add(1250 * time.Millisecond))
	if !strings.Contains(got, "  available  all of 250ms measured\n") {
		t.Fatalf("want the measured part of the last second, got %s", got)
	}
}

func TestAvailabilityCoverage(t *testing.T) {
	start := time.Unix(100, 0)
	up := Sample{At: start, Paths: []PathSample{{Active: true, SRTT: 30 * time.Millisecond}}}
	late := up
	late.At = start.Add(200 * time.Millisecond)
	down := Sample{At: start, Silent: true}
	for _, tc := range []struct {
		name    string
		samples []Sample
		elapsed time.Duration
		want    string
		score   string
	}{
		{
			name:    "late first sample",
			samples: []Sample{late},
			elapsed: 3 * time.Second,
			want:    "all of 2.8s measured",
			score:   "98 / 100",
		},
		{
			name:    "unknown at shutdown",
			samples: []Sample{up, {At: start.Add(time.Second)}},
			elapsed: 1250 * time.Millisecond,
			want:    "all of 1s measured",
			score:   "98 / 100",
		},
		{
			name:    "fully up for part of a second",
			samples: []Sample{up},
			elapsed: 625 * time.Millisecond,
			want:    "all of 625ms",
			score:   "98 / 100",
		},
		{
			name:    "fully down for part of a second",
			samples: []Sample{down},
			elapsed: 250 * time.Millisecond,
			want:    "0.0% of 250ms (nothing got through 1 time(s), 250ms in all)",
			score:   "0 / 100",
		},
		{
			name:    "late first sample and all measured time down",
			samples: []Sample{{At: late.At, Silent: true}},
			elapsed: 450 * time.Millisecond,
			want:    "0.0% of 250ms measured (nothing got through 1 time(s), 250ms in all)",
			score:   "0 / 100",
		},
		{
			name:    "less than a millisecond measured",
			samples: []Sample{late},
			elapsed: 200*time.Millisecond + 250*time.Microsecond,
			want:    "all of 250µs measured",
			score:   "98 / 100",
		},
		{
			name:    "fractional seconds on both sides of an outage",
			samples: []Sample{up, {At: start.Add(1250 * time.Millisecond), Silent: true}},
			elapsed: 2500 * time.Millisecond,
			want:    "50.0% of 2.5s (nothing got through 1 time(s), 1.25s in all)",
			score:   "49 / 100",
		},
		{
			name:    "coverage differs below display precision",
			samples: []Sample{{At: start.Add(time.Microsecond), Paths: up.Paths}},
			elapsed: 3 * time.Second,
			want:    "all of 3s measured",
			score:   "98 / 100",
		},
		{
			name:    "no time after first sample",
			samples: []Sample{late},
			elapsed: 200 * time.Millisecond,
			want:    "not yet measured",
			score:   "none: no round trip was measured",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := New(start)
			for _, s := range tc.samples {
				c.Observe(s)
			}
			got := c.Render(start.Add(tc.elapsed))
			if tc.elapsed > 0 && strings.Contains(got, "scorecard · ran 0s ") {
				t.Fatalf("non-empty window rounded to zero: %s", got)
			}
			if !strings.Contains(got, "  available  "+tc.want+"\n") {
				t.Fatalf("want availability %q, got %s", tc.want, got)
			}
			if !strings.Contains(got, "  SCORE      "+tc.score+"\n") {
				t.Fatalf("want score %q, got %s", tc.score, got)
			}
		})
	}
}
