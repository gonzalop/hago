package core

import (
	"bytes"
	"context"
	"log/slog"
	"strings"
	"sync"
	"testing"
	"time"
)

type syncBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (s *syncBuffer) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.Write(p)
}

func (s *syncBuffer) String() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.String()
}

// A shutdown job that never returns is abandoned after the stage timeout,
// cut so the final write keeps finalWriteReserve of the stop deadline; a
// job that returns is waited for without a warning.
func TestStopShutdownJobTimeout(t *testing.T) {
	defer func(j, r time.Duration) { stopJobsTimeout, finalWriteReserve = j, r }(stopJobsTimeout, finalWriteReserve)
	stopJobsTimeout, finalWriteReserve = 200*time.Millisecond, 300*time.Millisecond
	const timedOut = "Timed out waiting for shutdown jobs to complete"

	for _, tc := range []struct {
		name     string
		deadline time.Duration
		block    bool
		maxJobs  time.Duration // upper bound of the time the jobs may take
	}{
		{"stage timeout", 2 * time.Second, true, 400 * time.Millisecond},
		{"deadline reserve", 400 * time.Millisecond, true, 250 * time.Millisecond},
		{"job returns", 2 * time.Second, false, 100 * time.Millisecond},
	} {
		t.Run(tc.name, func(t *testing.T) {
			logs := &syncBuffer{}
			h := New(Options{Log: slog.New(slog.NewTextHandler(logs, nil))})
			release := make(chan struct{})
			defer close(release)
			h.AddShutdownJob(func(context.Context) {
				if tc.block {
					<-release
				}
			})
			var left time.Duration
			var wrote bool
			h.OnFinalWrite(func(ctx context.Context) {
				d, _ := ctx.Deadline()
				left, wrote = time.Until(d), ctx.Err() == nil
			})
			ctx, cancel := context.WithTimeout(context.Background(), tc.deadline)
			defer cancel()
			start := time.Now()
			h.Stop(ctx)
			if took := time.Since(start); took > tc.maxJobs {
				t.Errorf("Stop took %v, want at most %v", took, tc.maxJobs)
			}
			if !wrote || left < finalWriteReserve-100*time.Millisecond {
				t.Errorf("final write ran %v with %v left, want about %v", wrote, left, finalWriteReserve)
			}
			if got := strings.Contains(logs.String(), timedOut); got != tc.block {
				t.Errorf("timeout warning logged %v, want %v: %s", got, tc.block, logs.String())
			}
			if h.State() != StateStopped {
				t.Errorf("state %s, want STOPPED", h.State())
			}
		})
	}
}
