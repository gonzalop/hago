package api

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"errors"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gonzalop/hago/internal/components/esphome/api/pb"
	"google.golang.org/protobuf/proto"
)

func randomTestPSK(t *testing.T) string {
	t.Helper()
	var b [32]byte
	if _, err := rand.Read(b[:]); err != nil {
		t.Fatalf("rand.Read: %v", err)
	}
	return base64.StdEncoding.EncodeToString(b[:])
}

func TestRegistryEncodeDecode(t *testing.T) {
	req := &pb.HelloRequest{
		ClientInfo:      "hago-test",
		ApiVersionMajor: 1,
		ApiVersionMinor: 19,
	}
	id, payload, err := EncodeMessage(req)
	if err != nil {
		t.Fatalf("EncodeMessage: %v", err)
	}
	if id != 1 {
		t.Fatalf("HelloRequest ID = %d, want 1", id)
	}
	decoded, err := DecodeMessage(id, payload)
	if err != nil {
		t.Fatalf("DecodeMessage: %v", err)
	}
	got, ok := decoded.(*pb.HelloRequest)
	if !ok {
		t.Fatalf("decoded type = %T, want *pb.HelloRequest", decoded)
	}
	if got.ClientInfo != req.ClientInfo || got.ApiVersionMinor != req.ApiVersionMinor {
		t.Fatalf("decoded = %+v, want %+v", got, req)
	}

	unknown, err := DecodeMessage(65000, []byte{1, 2, 3})
	if err != nil || unknown != nil {
		t.Fatalf("unknown ID = (%v, %v), want (nil, nil)", unknown, err)
	}
}

func TestPlaintextSessionAndAuth(t *testing.T) {
	dev := startFakeDevice(t, func(d *fakeDevice) {
		d.password = "secret123"
		d.entities = []proto.Message{
			&pb.ListEntitiesSensorResponse{
				ObjectId:          "temp",
				Key:               101,
				Name:              "Temperature",
				UnitOfMeasurement: "°C",
			},
		}
		d.states = []proto.Message{
			&pb.SensorStateResponse{Key: 101, State: 22.5},
		}
	})

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	conn, err := Dial(ctx, Config{
		Address:  dev.Addr(),
		Password: "secret123",
	})
	if err != nil {
		t.Fatalf("Dial: %v", err)
	}
	defer func() { _ = conn.Close() }()

	if conn.Version() != (Version{Major: 1, Minor: 19}) {
		t.Fatalf("Version = %+v, want 1.19", conn.Version())
	}
	if conn.DeviceName() != "fake-esp" {
		t.Fatalf("DeviceName = %q, want fake-esp", conn.DeviceName())
	}

	info, err := conn.DeviceInfo(ctx)
	if err != nil {
		t.Fatalf("DeviceInfo: %v", err)
	}
	if info.Model != "esp32dev" {
		t.Fatalf("Model = %q, want esp32dev", info.Model)
	}

	ents, err := conn.ListEntities(ctx)
	if err != nil {
		t.Fatalf("ListEntities: %v", err)
	}
	if len(ents) != 1 {
		t.Fatalf("len(entities) = %d, want 1", len(ents))
	}

	stateCh := make(chan *pb.SensorStateResponse, 1)
	unsub := conn.Subscribe(func(m proto.Message) {
		if st, ok := m.(*pb.SensorStateResponse); ok {
			stateCh <- st
		}
	})
	defer unsub()

	if err := conn.Send(&pb.SubscribeStatesRequest{}); err != nil {
		t.Fatalf("SubscribeStates: %v", err)
	}
	select {
	case st := <-stateCh:
		if st.Key != 101 || st.State != 22.5 {
			t.Fatalf("state = %+v, want key=101 state=22.5", st)
		}
	case <-ctx.Done():
		t.Fatal("timed out waiting for SensorStateResponse")
	}

	if err := conn.Ping(ctx); err != nil {
		t.Fatalf("Ping: %v", err)
	}

	// Wrong password should terminate the connection with ErrInvalidAuth.
	badConn, err := Dial(ctx, Config{
		Address:  dev.Addr(),
		Password: "wrong",
	})
	if err == nil {
		defer func() { _ = badConn.Close() }()
		select {
		case <-badConn.Done():
			if !errors.Is(badConn.Err(), ErrInvalidAuth) {
				t.Fatalf("badConn.Err() = %v, want ErrInvalidAuth", badConn.Err())
			}
		case <-ctx.Done():
			t.Fatal("timed out waiting for badConn auth failure")
		}
	} else if !errors.Is(err, ErrInvalidAuth) {
		t.Fatalf("bad password Dial err = %v, want ErrInvalidAuth", err)
	}
}

func TestNoiseSessionAndErrors(t *testing.T) {
	psk := randomTestPSK(t)
	dev := startFakeDevice(t, func(d *fakeDevice) {
		d.noisePSK = psk
		d.entities = []proto.Message{
			&pb.ListEntitiesSwitchResponse{
				ObjectId: "relay",
				Key:      202,
				Name:     "Relay",
			},
		}
	})

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	// Plaintext against Noise device -> ErrRequiresEncryption.
	if _, err := Dial(ctx, Config{Address: dev.Addr()}); !errors.Is(err, ErrRequiresEncryption) {
		t.Fatalf("plaintext Dial against Noise err = %v, want ErrRequiresEncryption", err)
	}

	// Wrong PSK -> ErrInvalidPSK.
	if _, err := Dial(ctx, Config{Address: dev.Addr(), NoisePSK: randomTestPSK(t)}); !errors.Is(err, ErrInvalidPSK) {
		t.Fatalf("wrong PSK Dial err = %v, want ErrInvalidPSK", err)
	}

	// Wrong ExpectedName -> ErrBadName.
	if _, err := Dial(ctx, Config{Address: dev.Addr(), NoisePSK: psk, ExpectedName: "other"}); !errors.Is(err, ErrBadName) {
		t.Fatalf("wrong ExpectedName Dial err = %v, want ErrBadName", err)
	}

	// Wrong ExpectedMAC -> ErrBadMAC.
	if _, err := Dial(ctx, Config{Address: dev.Addr(), NoisePSK: psk, ExpectedMAC: "00:11:22:33:44:55"}); !errors.Is(err, ErrBadMAC) {
		t.Fatalf("wrong ExpectedMAC Dial err = %v, want ErrBadMAC", err)
	}

	// Valid Noise connection.
	conn, err := Dial(ctx, Config{
		Address:      dev.Addr(),
		NoisePSK:     psk,
		ExpectedName: "fake-esp",
		ExpectedMAC:  "AA:BB:CC:DD:EE:FF",
	})
	if err != nil {
		t.Fatalf("Noise Dial: %v", err)
	}
	defer func() { _ = conn.Close() }()

	if conn.DeviceMAC() != "AA:BB:CC:DD:EE:FF" {
		t.Fatalf("DeviceMAC = %q, want AA:BB:CC:DD:EE:FF", conn.DeviceMAC())
	}

	info, err := conn.DeviceInfo(ctx)
	if err != nil {
		t.Fatalf("DeviceInfo: %v", err)
	}
	if info.EsphomeVersion != "2026.1.0" {
		t.Fatalf("EsphomeVersion = %q, want 2026.1.0", info.EsphomeVersion)
	}

	ents, err := conn.ListEntities(ctx)
	if err != nil || len(ents) != 1 {
		t.Fatalf("ListEntities = (%d, %v), want (1, nil)", len(ents), err)
	}

	if err := conn.Ping(ctx); err != nil {
		t.Fatalf("Ping: %v", err)
	}
}

func TestNoiseAgainstPlaintextDevice(t *testing.T) {
	dev := startFakeDevice(t, nil)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	_, err := Dial(ctx, Config{
		Address:  dev.Addr(),
		NoisePSK: randomTestPSK(t),
	})
	if !errors.Is(err, ErrPlaintextDevice) {
		t.Fatalf("Noise Dial against plaintext err = %v, want ErrPlaintextDevice", err)
	}
}

func TestReconnectClientAndWakeup(t *testing.T) {
	psk := randomTestPSK(t)
	dev := startFakeDevice(t, func(d *fakeDevice) {
		d.noisePSK = psk
	})

	var connects atomic.Int32
	connected := make(chan struct{}, 4)
	disconnected := make(chan struct{}, 4)

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	rc := StartReconnectClient(ctx, ReconnectOptions{
		Config: Config{
			Address:  dev.Addr(),
			NoisePSK: psk,
		},
		MinBackoff: 5 * time.Second,
		MaxBackoff: 5 * time.Second,
		OnConnect: func(context.Context, *Conn) {
			connects.Add(1)
			select {
			case connected <- struct{}{}:
			default:
			}
		},
		OnDisconnect: func(error) {
			select {
			case disconnected <- struct{}{}:
			default:
			}
		},
	})
	defer func() { _ = rc.Close() }()

	select {
	case <-connected:
	case <-ctx.Done():
		t.Fatal("timed out waiting for initial connect")
	}

	// Drop connection; backoff is 5s, so TriggerReconnect must wake it immediately.
	dev.DropConnections()
	select {
	case <-disconnected:
	case <-ctx.Done():
		t.Fatal("timed out waiting for disconnect")
	}
	rc.TriggerReconnect()

	select {
	case <-connected:
	case <-ctx.Done():
		t.Fatal("timed out waiting for triggered reconnect")
	}
	if connects.Load() < 2 {
		t.Fatalf("connects = %d, want >= 2", connects.Load())
	}
}

func TestKeepAliveTimeout(t *testing.T) {
	dev := startFakeDevice(t, func(d *fakeDevice) {
		d.ignorePing = true
	})

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	conn, err := Dial(ctx, Config{
		Address:           dev.Addr(),
		KeepAliveInterval: 20 * time.Millisecond,
		KeepAliveTimeout:  30 * time.Millisecond,
	})
	if err != nil {
		t.Fatalf("Dial: %v", err)
	}
	defer func() { _ = conn.Close() }()

	select {
	case <-conn.Done():
	case <-ctx.Done():
		t.Fatal("timed out waiting for keepalive timeout shutdown")
	}
	if conn.Err() == nil || conn.Err().Error() != "esphome/api: keepalive timeout" {
		t.Fatalf("conn.Err() = %v, want keepalive timeout", conn.Err())
	}
}

func TestReconnectClientDialError(t *testing.T) {
	dev := startFakeDevice(t, func(d *fakeDevice) {
		d.noisePSK = randomTestPSK(t)
	})

	errCh := make(chan error, 4)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	rc := StartReconnectClient(ctx, ReconnectOptions{
		Config: Config{
			Address:  dev.Addr(),
			NoisePSK: randomTestPSK(t), // mismatched PSK -> fatal ErrInvalidPSK
		},
		MinBackoff: 10 * time.Millisecond,
		MaxBackoff: 60 * time.Millisecond,
		OnConnectError: func(err error) {
			select {
			case errCh <- err:
			default:
			}
		},
	})
	defer func() { _ = rc.Close() }()

	t0 := time.Now()
	select {
	case err := <-errCh:
		if !errors.Is(err, ErrInvalidPSK) {
			t.Fatalf("first OnConnectError = %v, want ErrInvalidPSK", err)
		}
	case <-ctx.Done():
		t.Fatal("timed out waiting for first OnConnectError")
	}

	// Fatal error jumps immediately to MaxBackoff (60ms), so a second error
	// arrives after ~MaxBackoff rather than MinBackoff.
	select {
	case err := <-errCh:
		if !errors.Is(err, ErrInvalidPSK) {
			t.Fatalf("second OnConnectError = %v, want ErrInvalidPSK", err)
		}
		if elapsed := time.Since(t0); elapsed < 40*time.Millisecond {
			t.Fatalf("fatal error retry elapsed = %v, want >= 40ms (MaxBackoff)", elapsed)
		}
	case <-ctx.Done():
		t.Fatal("timed out waiting for second OnConnectError")
	}
}

func TestPythonAioesphomeapiInterop(t *testing.T) {
	py, err := filepath.Abs(filepath.Join("..", "..", "..", "..", "scratch", "venv", "bin", "python"))
	if err != nil {
		t.Fatalf("Abs: %v", err)
	}
	if _, err := os.Stat(py); err != nil {
		t.Skipf("scratch venv python not present: %v", err)
	}

	psk := randomTestPSK(t)
	dev := startFakeDevice(t, func(d *fakeDevice) {
		d.noisePSK = psk
		d.entities = []proto.Message{
			&pb.ListEntitiesBinarySensorResponse{
				ObjectId:    "door",
				Key:         77,
				Name:        "Front Door",
				DeviceClass: "door",
			},
		}
		d.states = []proto.Message{
			&pb.BinarySensorStateResponse{Key: 77, State: true},
		}
	})

	host, port, err := splitHostPort(dev.Addr())
	if err != nil {
		t.Fatalf("splitHostPort: %v", err)
	}

	script := `
import asyncio, sys
from aioesphomeapi import APIClient

async def main():
    client = APIClient(sys.argv[1], int(sys.argv[2]), None, noise_psk=sys.argv[3])
    await client.connect(login=True)
    info = await client.device_info()
    assert info.name == "fake-esp", info.name
    assert info.esphome_version == "2026.1.0", info.esphome_version
    entities, services = await client.list_entities_services()
    assert len(entities) == 1 and entities[0].name == "Front Door", entities
    got = asyncio.Event()
    def on_state(state):
        if state.key == 77 and state.state is True:
            got.set()
    client.subscribe_states(on_state)
    await asyncio.wait_for(got.wait(), timeout=3.0)
    await client.disconnect()

asyncio.run(main())
`
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	cmd := exec.CommandContext(ctx, py, "-c", script, host, port, psk)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("aioesphomeapi interop failed: %v\n%s", err, out)
	}
}

func splitHostPort(addr string) (string, string, error) {
	for i := len(addr) - 1; i >= 0; i-- {
		if addr[i] == ':' {
			return addr[:i], addr[i+1:], nil
		}
	}
	return "", "", errors.New("missing port")
}

func TestDialMultiAddressResolve(t *testing.T) {
	dev := startFakeDevice(t, nil)

	// Closed local port simulates an unreachable mesh-local/stale AAAA address
	// alongside the reachable device address.
	deadLn, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	deadAddr := deadLn.Addr().String()
	_ = deadLn.Close()

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	var attempts atomic.Int32
	conn, err := Dial(ctx, Config{
		Address: deadAddr,
		Resolve: func(context.Context) []string {
			attempts.Add(1)
			return []string{deadAddr, dev.Addr()}
		},
	})
	if err != nil {
		t.Fatalf("Dial with multi-address Resolve failed: %v", err)
	}
	defer func() { _ = conn.Close() }()
	if attempts.Load() != 1 {
		t.Fatalf("Resolve called %d times, want 1", attempts.Load())
	}

	// ReconnectClient re-resolves on each attempt so a device whose address
	// appears later (e.g. sleepy Thread node via mDNS) connects once resolved.
	var resolved atomic.Bool
	connected := make(chan struct{}, 1)
	rc := StartReconnectClient(ctx, ReconnectOptions{
		Config: Config{
			Address: deadAddr,
			Resolve: func(context.Context) []string {
				if resolved.Load() {
					return []string{dev.Addr()}
				}
				return []string{deadAddr}
			},
		},
		MinBackoff: 10 * time.Millisecond,
		MaxBackoff: 50 * time.Millisecond,
		OnConnect: func(context.Context, *Conn) {
			select {
			case connected <- struct{}{}:
			default:
			}
		},
	})
	defer func() { _ = rc.Close() }()

	resolved.Store(true)
	rc.TriggerReconnect()

	select {
	case <-connected:
	case <-ctx.Done():
		t.Fatal("timed out waiting for ReconnectClient to connect after Resolve update")
	}
}
