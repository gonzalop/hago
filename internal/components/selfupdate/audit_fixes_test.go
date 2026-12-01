package selfupdate

import (
	"context"
	"strings"
	"sync"
	"testing"
)

func TestInstallSerializesConcurrentCalls(t *testing.T) {
	started := make(chan struct{})
	release := make(chan struct{})
	s := &SelfUpdate{
		allowApply: true,
		execPathFn: func() (string, error) {
			close(started)
			<-release
			return "", context.Canceled
		},
		inContainer:  func() bool { return false },
		underSystemd: func() bool { return true },
	}

	var wg sync.WaitGroup
	wg.Go(func() {
		_ = s.install(context.Background(), nil, false)
	})

	<-started
	err := s.install(context.Background(), nil, false)
	close(release)
	wg.Wait()

	if err == nil || !strings.Contains(err.Error(), "already in progress") {
		t.Fatalf("concurrent install err = %v, want already in progress", err)
	}
}
