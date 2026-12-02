package api

import (
	"errors"
	"net"
	"sync"
	"testing"

	"github.com/gonzalop/hago/internal/components/esphome/api/pb"
	"google.golang.org/protobuf/proto"
)

type fakeDevice struct {
	ln         net.Listener
	noisePSK   string
	password   string
	name       string
	mac        string
	info       *pb.DeviceInfoResponse
	entities   []proto.Message
	states     []proto.Message
	ignorePing bool

	mu      sync.Mutex
	conns   []net.Conn
	writers []framer
	closed  bool
}

func startFakeDevice(t *testing.T, fn func(*fakeDevice)) *fakeDevice {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	d := &fakeDevice{
		ln:   ln,
		name: "fake-esp",
		mac:  "AA:BB:CC:DD:EE:FF",
		info: &pb.DeviceInfoResponse{
			Name:                   "fake-esp",
			MacAddress:             "AA:BB:CC:DD:EE:FF",
			EsphomeVersion:         "2026.1.0",
			Model:                  "esp32dev",
			ApiEncryptionSupported: true,
		},
	}
	if fn != nil {
		fn(d)
	}
	t.Cleanup(func() { d.Close() })
	go d.serve()
	return d
}

func (d *fakeDevice) Addr() string {
	return d.ln.Addr().String()
}

func (d *fakeDevice) Close() {
	d.mu.Lock()
	if d.closed {
		d.mu.Unlock()
		return
	}
	d.closed = true
	conns := d.conns
	d.conns = nil
	d.writers = nil
	d.mu.Unlock()
	_ = d.ln.Close()
	for _, c := range conns {
		_ = c.Close()
	}
}

func (d *fakeDevice) DropConnections() {
	d.mu.Lock()
	conns := d.conns
	d.conns = nil
	d.writers = nil
	d.mu.Unlock()
	for _, c := range conns {
		_ = c.Close()
	}
}

func (d *fakeDevice) serve() {
	for {
		c, err := d.ln.Accept()
		if err != nil {
			return
		}
		d.mu.Lock()
		if d.closed {
			d.mu.Unlock()
			_ = c.Close()
			return
		}
		d.conns = append(d.conns, c)
		d.mu.Unlock()
		go d.handleConn(c)
	}
}

func (d *fakeDevice) handleConn(c net.Conn) {
	defer func() { _ = c.Close() }()

	var fr framer
	if d.noisePSK != "" {
		psk, err := DecodeNoisePSK(d.noisePSK)
		if err != nil {
			return
		}
		nf, err := acceptNoiseServer(c, psk, d.name, d.mac)
		if err != nil {
			if errors.Is(err, ErrPlaintextDevice) {
				_, _ = c.Write(noiseHelloBytes)
			}
			return
		}
		fr = nf
	} else {
		fr = newPlaintextFramer(c)
	}

	var writeMu sync.Mutex
	send := func(msg proto.Message) error {
		id, payload, err := EncodeMessage(msg)
		if err != nil {
			return err
		}
		writeMu.Lock()
		defer writeMu.Unlock()
		return fr.WritePacket(id, payload)
	}

	d.mu.Lock()
	d.writers = append(d.writers, fr)
	d.mu.Unlock()

	for {
		msgType, payload, err := fr.ReadPacket()
		if err != nil {
			if errors.Is(err, ErrRequiresEncryption) {
				_, _ = c.Write([]byte{plaintextPreamble, 0x00, 0x00})
			}
			return
		}
		msg, err := DecodeMessage(msgType, payload)
		if err != nil || msg == nil {
			continue
		}
		switch m := msg.(type) {
		case *pb.HelloRequest:
			_ = send(&pb.HelloResponse{
				ApiVersionMajor: 1,
				ApiVersionMinor: 19,
				ServerInfo:      "fake-esphome 2026.1.0",
				Name:            d.name,
			})
		//lint:ignore SA1019 legacy plaintext password auth
		case *pb.AuthenticationRequest:
			invalid := d.password != "" && m.Password != d.password
			//lint:ignore SA1019 legacy plaintext password auth
			_ = send(&pb.AuthenticationResponse{InvalidPassword: invalid})
			if invalid {
				return
			}
		case *pb.PingRequest:
			if !d.ignorePing {
				_ = send(&pb.PingResponse{})
			}
		case *pb.DisconnectRequest:
			_ = send(&pb.DisconnectResponse{})
			return
		case *pb.DeviceInfoRequest:
			_ = send(d.info)
		case *pb.ListEntitiesRequest:
			for _, ent := range d.entities {
				_ = send(ent)
			}
			_ = send(&pb.ListEntitiesDoneResponse{})
		case *pb.SubscribeStatesRequest:
			for _, st := range d.states {
				_ = send(st)
			}
		}
	}
}

var _ = errors.Is
