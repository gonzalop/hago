package api

import (
	"context"
	"errors"
	"sync"
	"time"
)

const (
	defaultMinBackoff = 1 * time.Second
	defaultMaxBackoff = 60 * time.Second
)

// ReconnectOptions configures a ReconnectClient.
type ReconnectOptions struct {
	Config         Config
	MinBackoff     time.Duration
	MaxBackoff     time.Duration
	OnConnect      func(ctx context.Context, conn *Conn)
	OnConnectError func(err error)
	OnDisconnect   func(err error)
}

// ReconnectClient maintains a persistent ESPHome API connection with exponential
// backoff and immediate wakeup support (e.g. from zeroconf announcements).
type ReconnectClient struct {
	opts ReconnectOptions

	mu   sync.Mutex
	conn *Conn

	wakeCh chan struct{}
	cancel context.CancelFunc
	done   chan struct{}
}

// StartReconnectClient starts the reconnect loop in the background and returns immediately.
func StartReconnectClient(ctx context.Context, opts ReconnectOptions) *ReconnectClient {
	if opts.MinBackoff <= 0 {
		opts.MinBackoff = defaultMinBackoff
	}
	if opts.MaxBackoff <= 0 {
		opts.MaxBackoff = defaultMaxBackoff
	}
	if opts.MaxBackoff < opts.MinBackoff {
		opts.MaxBackoff = opts.MinBackoff
	}
	opts.Config = opts.Config.normalize()

	runCtx, cancel := context.WithCancel(ctx)
	rc := &ReconnectClient{
		opts:   opts,
		wakeCh: make(chan struct{}, 1),
		cancel: cancel,
		done:   make(chan struct{}),
	}
	go rc.loop(runCtx)
	return rc
}

// TriggerReconnect wakes up the backoff timer immediately so a reconnect attempt
// starts right away (e.g. when zeroconf observes the device reboot or wake from deep sleep).
func (r *ReconnectClient) TriggerReconnect() {
	select {
	case r.wakeCh <- struct{}{}:
	default:
	}
}

// Conn returns the currently active connection, or nil if disconnected.
func (r *ReconnectClient) Conn() *Conn {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.conn
}

// Close stops the reconnect loop and closes any active connection.
func (r *ReconnectClient) Close() error {
	r.cancel()
	r.mu.Lock()
	c := r.conn
	r.mu.Unlock()
	if c != nil {
		_ = c.Close()
	}
	<-r.done
	return nil
}

func (r *ReconnectClient) loop(ctx context.Context) {
	defer close(r.done)

	backoff := r.opts.MinBackoff
	for {
		if ctx.Err() != nil {
			return
		}

		// Drain any pending wakeup before dialing.
		select {
		case <-r.wakeCh:
		default:
		}

		conn, err := Dial(ctx, r.opts.Config)
		if err != nil {
			if ctx.Err() != nil {
				return
			}
			if r.opts.OnConnectError != nil {
				r.opts.OnConnectError(err)
				if ctx.Err() != nil {
					return
				}
			}
			// Fatal auth / identity / encryption mismatch errors still back off rather than spin.
			if errors.Is(err, ErrInvalidPSK) || errors.Is(err, ErrInvalidAuth) ||
				errors.Is(err, ErrRequiresEncryption) || errors.Is(err, ErrPlaintextDevice) ||
				errors.Is(err, ErrBadName) || errors.Is(err, ErrBadMAC) {
				backoff = r.opts.MaxBackoff
			}
			r.opts.Config.Logger.Debug("esphome dial failed", "address", r.opts.Config.Address, "err", err, "backoff", backoff)
			if !r.sleepOrWake(ctx, backoff) {
				return
			}
			backoff = min(backoff*2, r.opts.MaxBackoff)
			continue
		}

		backoff = r.opts.MinBackoff
		r.mu.Lock()
		r.conn = conn
		r.mu.Unlock()

		sessionCtx, sessionCancel := context.WithCancel(ctx)
		if r.opts.OnConnect != nil {
			r.opts.OnConnect(sessionCtx, conn)
		}

		select {
		case <-conn.Done():
		case <-ctx.Done():
			_ = conn.Close()
		}
		sessionCancel()

		r.mu.Lock()
		r.conn = nil
		r.mu.Unlock()

		if r.opts.OnDisconnect != nil {
			r.opts.OnDisconnect(conn.Err())
		}

		if ctx.Err() != nil {
			return
		}
		if !r.sleepOrWake(ctx, backoff) {
			return
		}
	}
}

func (r *ReconnectClient) sleepOrWake(ctx context.Context, d time.Duration) bool {
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-r.wakeCh:
		return true
	case <-timer.C:
		return true
	}
}
