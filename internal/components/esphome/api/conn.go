// Package api implements the ESPHome native API client and framing transports.
package api

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"sync"
	"sync/atomic"
	"time"

	"github.com/gonzalop/hago/internal/components/esphome/api/pb"
	"google.golang.org/protobuf/proto"
)

const (
	defaultClientInfo        = "hago"
	defaultDialTimeout       = 10 * time.Second
	defaultKeepAliveInterval = 20 * time.Second
	defaultKeepAliveTimeout  = 60 * time.Second
	apiVersionMajor          = 1
	apiVersionMinor          = 19
)

// Version represents the negotiated ESPHome native API protocol version.
type Version struct {
	Major uint32
	Minor uint32
}

// Config configures a connection to an ESPHome device.
type Config struct {
	// Address is the host:port of the ESPHome device (default port 6053 if omitted).
	Address string
	// Resolve, if non-nil, is called on each Dial attempt to obtain candidate
	// host:port addresses (e.g. fresh mDNS A/AAAA records). When it returns
	// multiple addresses they are dialed concurrently and the first to connect wins.
	// If it returns empty, Dial falls back to Address.
	Resolve func(ctx context.Context) []string
	// NoisePSK is the optional base64-encoded 32-byte Noise pre-shared key.
	// When non-empty, Noise encryption is used; otherwise plaintext is used.
	NoisePSK string
	// Password is the optional legacy API password for plaintext connections.
	Password string
	// SkipAuth skips sending AuthenticationRequest during handshake (e.g., when
	// probing DeviceInfo before prompting for a password in config flow).
	SkipAuth bool
	// ExpectedName, if non-empty, verifies the device name in ServerHello/HelloResponse.
	ExpectedName string
	// ExpectedMAC, if non-empty, verifies the MAC address in Noise ServerHello.
	ExpectedMAC string
	// ClientInfo identifies this client in HelloRequest (defaults to "hago").
	ClientInfo string
	// DialTimeout bounds TCP dial + initial handshake (defaults to 10s).
	DialTimeout time.Duration
	// KeepAliveInterval is how often PingRequest is sent (defaults to 20s; <=0 disables).
	KeepAliveInterval time.Duration
	// KeepAliveTimeout is how long to wait for PingResponse before closing (defaults to 60s).
	KeepAliveTimeout time.Duration
	// Logger is optional; defaults to slog.Default().
	Logger *slog.Logger
}

func (c *Config) normalize() Config {
	out := *c
	if out.ClientInfo == "" {
		out.ClientInfo = defaultClientInfo
	}
	if out.DialTimeout <= 0 {
		out.DialTimeout = defaultDialTimeout
	}
	if out.KeepAliveInterval == 0 {
		out.KeepAliveInterval = defaultKeepAliveInterval
	}
	if out.KeepAliveTimeout <= 0 {
		out.KeepAliveTimeout = defaultKeepAliveTimeout
	}
	if out.Logger == nil {
		out.Logger = slog.Default()
	}
	return out
}

type waiter struct {
	match func(proto.Message) bool
	ch    chan proto.Message
}

// Conn is an active, authenticated session to an ESPHome device.
type Conn struct {
	cfg    Config
	raw    net.Conn
	framer framer

	writeMu sync.Mutex

	apiVersion Version
	serverInfo string
	deviceName string
	deviceMAC  string

	subMu       sync.RWMutex
	nextSubID   uint64
	subscribers map[uint64]func(proto.Message)

	waitMu  sync.Mutex
	waiters []*waiter

	pongMu sync.Mutex
	pongCh chan struct{}

	closeOnce sync.Once
	done      chan struct{}
	errMu     sync.Mutex
	closeErr  error
	closed    atomic.Bool
}

// Dial connects to an ESPHome device and completes the transport + Hello handshake.
func Dial(ctx context.Context, cfg Config) (*Conn, error) {
	cfg = cfg.normalize()

	dialCtx, cancel := context.WithTimeout(ctx, cfg.DialTimeout)
	defer cancel()

	var addrs []string
	if cfg.Resolve != nil {
		addrs = cfg.Resolve(dialCtx)
	}
	if len(addrs) == 0 {
		addrs = []string{cfg.Address}
	}
	for i, a := range addrs {
		if _, _, err := net.SplitHostPort(a); err != nil {
			addrs[i] = net.JoinHostPort(a, "6053")
		}
	}

	raw, err := dialTCP(dialCtx, addrs)
	if err != nil {
		return nil, err
	}

	if deadline, ok := dialCtx.Deadline(); ok {
		_ = raw.SetDeadline(deadline)
	}

	var fr framer
	var noiseName, noiseMAC string
	if cfg.NoisePSK != "" {
		psk, err := DecodeNoisePSK(cfg.NoisePSK)
		if err != nil {
			_ = raw.Close()
			return nil, err
		}
		nf, err := dialNoiseClient(raw, psk, cfg.ExpectedName, cfg.ExpectedMAC)
		if err != nil {
			_ = raw.Close()
			return nil, err
		}
		fr = nf
		noiseName = nf.serverName
		noiseMAC = nf.serverMAC
	} else {
		fr = newPlaintextFramer(raw)
	}

	c := &Conn{
		cfg:         cfg,
		raw:         raw,
		framer:      fr,
		deviceName:  noiseName,
		deviceMAC:   noiseMAC,
		subscribers: make(map[uint64]func(proto.Message)),
		done:        make(chan struct{}),
	}

	if err := c.handshake(dialCtx); err != nil {
		_ = raw.Close()
		return nil, err
	}
	_ = raw.SetDeadline(time.Time{})

	go c.readLoop()
	if cfg.KeepAliveInterval > 0 {
		go c.keepAliveLoop()
	}
	return c, nil
}

func (c *Conn) handshake(ctx context.Context) error {
	hello := &pb.HelloRequest{
		ClientInfo:      c.cfg.ClientInfo,
		ApiVersionMajor: apiVersionMajor,
		ApiVersionMinor: apiVersionMinor,
	}
	if err := c.Send(hello); err != nil {
		return err
	}

	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		msgType, payload, err := c.framer.ReadPacket()
		if err != nil {
			return err
		}
		msg, err := DecodeMessage(msgType, payload)
		if err != nil {
			return err
		}
		if msg == nil {
			continue
		}
		switch m := msg.(type) {
		case *pb.HelloResponse:
			if m.ApiVersionMajor > 2 {
				return fmt.Errorf("%w: %d.%d", ErrIncompatibleVersion, m.ApiVersionMajor, m.ApiVersionMinor)
			}
			if c.cfg.ExpectedName != "" && m.Name != "" && m.Name != c.cfg.ExpectedName {
				return &BadIdentityError{Err: ErrBadName, Expected: c.cfg.ExpectedName, Got: m.Name}
			}
			c.apiVersion = Version{Major: m.ApiVersionMajor, Minor: m.ApiVersionMinor}
			c.serverInfo = m.ServerInfo
			if m.Name != "" {
				c.deviceName = m.Name
			}
			if !c.cfg.SkipAuth && (c.cfg.NoisePSK == "" || c.cfg.Password != "") {
				//lint:ignore SA1019 legacy plaintext password auth
				if err := c.Send(&pb.AuthenticationRequest{Password: c.cfg.Password}); err != nil {
					return err
				}
				if c.cfg.Password != "" {
					return c.waitAuthResponse(ctx)
				}
			}
			return nil
		case *pb.PingRequest:
			if err := c.Send(&pb.PingResponse{}); err != nil {
				return err
			}
		case *pb.DisconnectRequest:
			_ = c.Send(&pb.DisconnectResponse{})
			return ErrClosed
		}
	}
}

// Version returns the negotiated API version.
func (c *Conn) Version() Version { return c.apiVersion }

func (c *Conn) waitAuthResponse(ctx context.Context) error {
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		msgType, payload, err := c.framer.ReadPacket()
		if err != nil {
			return err
		}
		msg, err := DecodeMessage(msgType, payload)
		if err != nil {
			return err
		}
		switch m := msg.(type) {
		//lint:ignore SA1019 legacy plaintext password auth
		case *pb.AuthenticationResponse:
			if m.InvalidPassword {
				return ErrInvalidAuth
			}
			return nil
		case *pb.PingRequest:
			if err := c.Send(&pb.PingResponse{}); err != nil {
				return err
			}
		case *pb.DisconnectRequest:
			_ = c.Send(&pb.DisconnectResponse{})
			return ErrClosed
		}
	}
}

// ServerInfo returns the server software string from HelloResponse.
func (c *Conn) ServerInfo() string { return c.serverInfo }

// DeviceName returns the device name reported during handshake.
func (c *Conn) DeviceName() string { return c.deviceName }

// DeviceMAC returns the device MAC reported in Noise ServerHello (if present).
func (c *Conn) DeviceMAC() string { return c.deviceMAC }

// Done returns a channel closed when the connection terminates.
func (c *Conn) Done() <-chan struct{} { return c.done }

// Err returns the error that closed the connection, or nil if closed cleanly.
func (c *Conn) Err() error {
	c.errMu.Lock()
	defer c.errMu.Unlock()
	return c.closeErr
}

// Send encodes and writes a protobuf message to the device.
func (c *Conn) Send(msg proto.Message) error {
	if c.closed.Load() {
		return ErrClosed
	}
	id, payload, err := EncodeMessage(msg)
	if err != nil {
		return err
	}
	c.writeMu.Lock()
	defer c.writeMu.Unlock()
	if c.closed.Load() {
		return ErrClosed
	}
	if err := c.framer.WritePacket(id, payload); err != nil {
		c.shutdown(err)
		return err
	}
	return nil
}

// Subscribe registers a callback for all decoded messages received after the handshake.
// The returned function unsubscribes.
func (c *Conn) Subscribe(fn func(proto.Message)) func() {
	c.subMu.Lock()
	c.nextSubID++
	id := c.nextSubID
	c.subscribers[id] = fn
	c.subMu.Unlock()

	return func() {
		c.subMu.Lock()
		delete(c.subscribers, id)
		c.subMu.Unlock()
	}
}

// Call sends req and waits for the first incoming message matching matchFn.
func (c *Conn) Call(ctx context.Context, req proto.Message, matchFn func(proto.Message) bool) (proto.Message, error) {
	w := &waiter{
		match: matchFn,
		ch:    make(chan proto.Message, 1),
	}
	c.waitMu.Lock()
	if c.closed.Load() {
		c.waitMu.Unlock()
		return nil, ErrClosed
	}
	c.waiters = append(c.waiters, w)
	c.waitMu.Unlock()

	defer c.removeWaiter(w)

	if err := c.Send(req); err != nil {
		return nil, err
	}

	select {
	case msg := <-w.ch:
		return msg, nil
	case <-c.done:
		if err := c.Err(); err != nil {
			return nil, err
		}
		return nil, ErrClosed
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

// DeviceInfo requests DeviceInfoResponse from the device.
func (c *Conn) DeviceInfo(ctx context.Context) (*pb.DeviceInfoResponse, error) {
	resp, err := c.Call(ctx, &pb.DeviceInfoRequest{}, func(m proto.Message) bool {
		_, ok := m.(*pb.DeviceInfoResponse)
		return ok
	})
	if err != nil {
		return nil, err
	}
	return resp.(*pb.DeviceInfoResponse), nil
}

// ListEntities requests all entity descriptors until ListEntitiesDoneResponse.
func (c *Conn) ListEntities(ctx context.Context) ([]proto.Message, error) {
	doneCh := make(chan struct{})
	var mu sync.Mutex
	var entities []proto.Message
	var once sync.Once

	unsub := c.Subscribe(func(m proto.Message) {
		switch m.(type) {
		case *pb.ListEntitiesDoneResponse:
			once.Do(func() { close(doneCh) })
		case *pb.ListEntitiesBinarySensorResponse,
			*pb.ListEntitiesCoverResponse,
			*pb.ListEntitiesFanResponse,
			*pb.ListEntitiesLightResponse,
			*pb.ListEntitiesSensorResponse,
			*pb.ListEntitiesSwitchResponse,
			*pb.ListEntitiesTextSensorResponse,
			*pb.ListEntitiesClimateResponse,
			*pb.ListEntitiesNumberResponse,
			*pb.ListEntitiesSelectResponse,
			*pb.ListEntitiesButtonResponse,
			*pb.ListEntitiesLockResponse,
			*pb.ListEntitiesValveResponse,
			*pb.ListEntitiesSirenResponse,
			*pb.ListEntitiesTextResponse,
			*pb.ListEntitiesDateResponse,
			*pb.ListEntitiesTimeResponse,
			*pb.ListEntitiesDateTimeResponse,
			*pb.ListEntitiesEventResponse,
			*pb.ListEntitiesUpdateResponse,
			*pb.ListEntitiesCameraResponse,
			*pb.ListEntitiesMediaPlayerResponse,
			*pb.ListEntitiesAlarmControlPanelResponse,
			*pb.ListEntitiesWaterHeaterResponse,
			*pb.ListEntitiesInfraredResponse,
			*pb.ListEntitiesServicesResponse:
			mu.Lock()
			entities = append(entities, m)
			mu.Unlock()
		}
	})
	defer unsub()

	if err := c.Send(&pb.ListEntitiesRequest{}); err != nil {
		return nil, err
	}

	select {
	case <-doneCh:
		unsub()
		mu.Lock()
		res := append([]proto.Message(nil), entities...)
		mu.Unlock()
		return res, nil
	case <-c.done:
		if err := c.Err(); err != nil {
			return nil, err
		}
		return nil, ErrClosed
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

// Ping sends a PingRequest and waits for PingResponse.
func (c *Conn) Ping(ctx context.Context) error {
	_, err := c.Call(ctx, &pb.PingRequest{}, func(m proto.Message) bool {
		_, ok := m.(*pb.PingResponse)
		return ok
	})
	return err
}

// Close gracefully disconnects and closes the underlying socket.
func (c *Conn) Close() error {
	if !c.closed.Load() {
		// Best-effort DisconnectRequest before closing.
		id, payload, err := EncodeMessage(&pb.DisconnectRequest{})
		if err == nil {
			c.writeMu.Lock()
			if !c.closed.Load() {
				_ = c.raw.SetWriteDeadline(time.Now().Add(500 * time.Millisecond))
				_ = c.framer.WritePacket(id, payload)
			}
			c.writeMu.Unlock()
		}
	}
	c.shutdown(nil)
	return nil
}

func (c *Conn) shutdown(err error) {
	c.closeOnce.Do(func() {
		c.closed.Store(true)
		c.errMu.Lock()
		c.closeErr = err
		c.errMu.Unlock()
		_ = c.framer.Close()
		close(c.done)
	})
}

func (c *Conn) removeWaiter(target *waiter) {
	c.waitMu.Lock()
	defer c.waitMu.Unlock()
	for i, w := range c.waiters {
		if w == target {
			c.waiters = append(c.waiters[:i], c.waiters[i+1:]...)
			return
		}
	}
}

func (c *Conn) readLoop() {
	for {
		msgType, payload, err := c.framer.ReadPacket()
		if err != nil {
			c.shutdown(err)
			return
		}
		msg, err := DecodeMessage(msgType, payload)
		if err != nil {
			c.shutdown(err)
			return
		}
		if msg == nil {
			continue
		}

		switch m := msg.(type) {
		case *pb.PingRequest:
			_ = c.Send(&pb.PingResponse{})
			continue
		case *pb.PingResponse:
			c.pongMu.Lock()
			if c.pongCh != nil {
				close(c.pongCh)
				c.pongCh = nil
			}
			c.pongMu.Unlock()
		case *pb.DisconnectRequest:
			_ = c.Send(&pb.DisconnectResponse{})
			c.shutdown(nil)
			return
		//lint:ignore SA1019 legacy plaintext password auth
		case *pb.AuthenticationResponse:
			if m.InvalidPassword {
				c.shutdown(ErrInvalidAuth)
				return
			}
		}

		c.dispatch(msg)
	}
}

func (c *Conn) dispatch(msg proto.Message) {
	c.waitMu.Lock()
	for i, w := range c.waiters {
		if w.match(msg) {
			c.waiters = append(c.waiters[:i], c.waiters[i+1:]...)
			select {
			case w.ch <- msg:
			default:
			}
			break
		}
	}
	c.waitMu.Unlock()

	c.subMu.RLock()
	subs := make([]func(proto.Message), 0, len(c.subscribers))
	for _, fn := range c.subscribers {
		subs = append(subs, fn)
	}
	c.subMu.RUnlock()

	for _, fn := range subs {
		fn(msg)
	}
}

func (c *Conn) keepAliveLoop() {
	ticker := time.NewTicker(c.cfg.KeepAliveInterval)
	defer ticker.Stop()

	for {
		select {
		case <-c.done:
			return
		case <-ticker.C:
			ch := make(chan struct{})
			c.pongMu.Lock()
			c.pongCh = ch
			c.pongMu.Unlock()

			if err := c.Send(&pb.PingRequest{}); err != nil {
				return
			}

			timer := time.NewTimer(c.cfg.KeepAliveTimeout)
			select {
			case <-ch:
				timer.Stop()
			case <-timer.C:
				c.cfg.Logger.Debug("esphome keepalive timeout", "address", c.cfg.Address)
				c.shutdown(errors.New("esphome/api: keepalive timeout"))
				return
			case <-c.done:
				timer.Stop()
				return
			}
		}
	}
}

// dialTCP dials addrs and returns the first established TCP connection.
// When multiple candidates are provided (e.g. A + multiple AAAA records for
// Thread/dual-stack devices), they are dialed concurrently and losing attempts
// are cancelled and closed.
func dialTCP(ctx context.Context, addrs []string) (net.Conn, error) {
	var d net.Dialer
	if len(addrs) == 1 {
		return d.DialContext(ctx, "tcp", addrs[0])
	}
	dialCtx, cancel := context.WithCancel(ctx)
	defer cancel()

	type dialRes struct {
		conn net.Conn
		err  error
	}
	ch := make(chan dialRes, len(addrs))
	for _, addr := range addrs {
		go func(a string) {
			c, err := d.DialContext(dialCtx, "tcp", a)
			ch <- dialRes{conn: c, err: err}
		}(addr)
	}

	var firstErr error
	for i := range addrs {
		res := <-ch
		if res.err == nil {
			cancel()
			if rem := len(addrs) - 1 - i; rem > 0 {
				go func() {
					for range rem {
						if r := <-ch; r.conn != nil {
							_ = r.conn.Close()
						}
					}
				}()
			}
			return res.conn, nil
		}
		if firstErr == nil {
			firstErr = res.err
		}
	}
	return nil, firstErr
}
