package mqtt

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/hex"
	"errors"
	"io"
	"log/slog"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"strconv"
	"sync"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/gonzalop/mq"
)

// The tests run against a local broker (HAGO_MQTT_BROKER, default
// 127.0.0.1:1883) and stay under a random topic prefix.

func brokerAddr(t *testing.T) (string, int) {
	t.Helper()
	addr := os.Getenv("HAGO_MQTT_BROKER")
	if addr == "" {
		addr = "127.0.0.1:1883"
	}
	c, err := net.DialTimeout("tcp", addr, time.Second)
	if err != nil {
		t.Skipf("no MQTT broker at %s: %v", addr, err)
	}
	_ = c.Close()
	p, err := mq.Dial("tcp://"+addr, mq.WithAutoReconnect(false), mq.WithClientID(randomClientID()))
	if err != nil {
		t.Skipf("no anonymous MQTT broker at %s: %v", addr, err)
	}
	_ = p.Disconnect(context.Background())
	host, port, _ := net.SplitHostPort(addr)
	portNum, _ := strconv.Atoi(port)
	return host, portNum
}

func prefix() string {
	b := make([]byte, 8)
	_, _ = rand.Read(b)
	return "hagotest/" + hex.EncodeToString(b) + "/"
}

func quiet() *slog.Logger { return slog.New(slog.DiscardHandler) }

// start starts a client for conf with short cooldowns and waits for it.
func start(t *testing.T, conf Config, o ClientOptions) *Client {
	t.Helper()
	if o.Log == nil {
		o.Log = quiet()
	}
	c := New(conf, o)
	c.discoveryCooldown = 50 * time.Millisecond
	c.reconnectInterval = 100 * time.Millisecond
	c.sub.setTimeout(20 * time.Millisecond)
	c.unsub.setTimeout(20 * time.Millisecond)
	c.Start()
	t.Cleanup(func() { c.Stop(context.Background(), true) })
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if !c.WaitAvailable(ctx) {
		t.Fatal("client did not connect")
	}
	return c
}

// peer is a plain mq client that publishes and watches for the tests.
func peer(t *testing.T, host string, port int) *mq.Client {
	t.Helper()
	p, err := mq.Dial("tcp://"+net.JoinHostPort(host, strconv.Itoa(port)), mq.WithClientID(randomClientID()))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = p.Disconnect(context.Background()) })
	return p
}

func publish(t *testing.T, p *mq.Client, topic, payload string, retain bool) {
	t.Helper()
	tok := p.Publish(context.Background(), topic, []byte(payload), mq.WithQoS(1), mq.WithRetain(retain))
	if err := tok.Wait(context.Background()); err != nil {
		t.Fatal(err)
	}
	if retain {
		t.Cleanup(func() {
			_ = p.Publish(context.Background(), topic, nil, mq.WithQoS(1), mq.WithRetain(true)).Wait(context.Background())
		})
	}
}

// inbox collects messages.
type inbox chan Message

func newInbox() inbox { return make(inbox, 100) }

func (b inbox) cb(m Message) { b <- m }

func (b inbox) expect(t *testing.T, payload string, retain bool) Message {
	t.Helper()
	select {
	case m := <-b:
		if string(m.Payload) != payload || m.Retain != retain {
			t.Fatalf("got %q retain=%v, want %q retain=%v", m.Payload, m.Retain, payload, retain)
		}
		return m
	case <-time.After(3 * time.Second):
		t.Fatalf("no message %q", payload)
	}
	return Message{}
}

func (b inbox) none(t *testing.T) {
	t.Helper()
	select {
	case m := <-b:
		t.Fatalf("unexpected message %q on %s", m.Payload, m.Topic)
	case <-time.After(300 * time.Millisecond):
	}
}

// subscribed waits until topic is subscribed at the broker.
func subscribed(t *testing.T, c *Client, topic string, qos byte) {
	t.Helper()
	done := make(chan struct{})
	var once sync.Once
	cancel := c.OnSubscribeDone(topic, qos, func() { once.Do(func() { close(done) }) })
	defer cancel()
	select {
	case <-done:
	case <-time.After(3 * time.Second):
		t.Fatalf("%s not subscribed", topic)
	}
}

func TestSubscribeOverlappingFilters(t *testing.T) {
	host, port := brokerAddr(t)
	for _, proto := range []string{Protocol311, Protocol5} {
		t.Run(proto, func(t *testing.T) {
			pre := prefix()
			c := start(t, Config{Broker: host, Port: port, Protocol: proto}, ClientOptions{})
			exact, plus, hash := newInbox(), newInbox(), newInbox()
			c.Subscribe(pre+"a/b", 0, exact.cb)
			c.Subscribe(pre+"+/b", 1, plus.cb)
			c.Subscribe(pre+"#", 0, hash.cb)
			subscribed(t, c, pre+"a/b", 0)
			subscribed(t, c, pre+"#", 0)
			if err := c.Publish(context.Background(), pre+"a/b", []byte("on"), 1, false, nil); err != nil {
				t.Fatal(err)
			}
			m := exact.expect(t, "on", false)
			if m.SubscribedTopic != pre+"a/b" || m.Topic != pre+"a/b" {
				t.Errorf("message %+v", m)
			}
			if m := plus.expect(t, "on", false); m.SubscribedTopic != pre+"+/b" {
				t.Errorf("SubscribedTopic %q", m.SubscribedTopic)
			}
			hash.expect(t, "on", false)
			if proto == Protocol5 {
				// Subscription identifiers keep overlapping filters from
				// seeing a copy meant for another one.
				exact.none(t)
				plus.none(t)
				hash.none(t)
			}
		})
	}
}

func TestRetainedOncePerSubscriber(t *testing.T) {
	host, port := brokerAddr(t)
	pre := prefix()
	p := peer(t, host, port)
	publish(t, p, pre+"state", "21.5", true)
	c := start(t, Config{Broker: host, Port: port}, ClientOptions{})
	first, second := newInbox(), newInbox()
	c.Subscribe(pre+"state", 0, first.cb)
	first.expect(t, "21.5", true)
	// The broker replays the retained message for the new subscriber's
	// SUBSCRIBE; the first one has already seen it.
	c.Subscribe(pre+"state", 0, second.cb)
	second.expect(t, "21.5", true)
	first.none(t)
	// A live message reaches both.
	publish(t, p, pre+"state", "22", false)
	first.expect(t, "22", false)
	second.expect(t, "22", false)
}

func TestUnsubscribe(t *testing.T) {
	host, port := brokerAddr(t)
	pre := prefix()
	p := peer(t, host, port)
	c := start(t, Config{Broker: host, Port: port}, ClientOptions{})
	a, b := newInbox(), newInbox()
	ua := c.Subscribe(pre+"x", 0, a.cb)
	ub := c.Subscribe(pre+"x", 0, b.cb)
	subscribed(t, c, pre+"x", 0)
	ua()
	ua() // twice is harmless
	publish(t, p, pre+"x", "1", false)
	b.expect(t, "1", false)
	a.none(t)
	ub()
	deadline := time.Now().Add(2 * time.Second)
	for {
		c.mu.Lock()
		left := len(c.filters) + len(c.unsubs)
		c.mu.Unlock()
		if left == 0 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("%d filters or unsubscribes left", left)
		}
		time.Sleep(10 * time.Millisecond)
	}
	publish(t, p, pre+"x", "2", false)
	b.none(t)
}

func TestSubscribeBatches(t *testing.T) {
	host, port := brokerAddr(t)
	pre := prefix()
	c := start(t, Config{Broker: host, Port: port}, ClientOptions{})
	batchCh := make(chan []TopicQoS, 4)
	c.mu.Lock()
	c.onDone[-1] = func(done []TopicQoS) {
		batchCh <- done
	}
	c.mu.Unlock()
	c.Subscribe(pre+"t", 0, func(Message) {})
	c.Subscribe(pre+"t", 2, func(Message) {})
	c.Subscribe(pre+"u", 1, func(Message) {})
	subscribed(t, c, pre+"u", 1)
	var batch []TopicQoS
	select {
	case batch = <-batchCh:
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for subscribe batch")
	}
	want := []TopicQoS{{pre + "t", 2}, {pre + "u", 1}}
	if len(batch) != 2 || batch[0] != want[0] || batch[1] != want[1] || len(batchCh) != 0 {
		t.Errorf("batch %v (extra=%d), want one %v", batch, len(batchCh), want)
	}
}

func TestReconnectResubscribes(t *testing.T) {
	host, port := brokerAddr(t)
	pre := prefix()
	p := peer(t, host, port)
	publish(t, p, pre+"r", "kept", true)
	c := start(t, Config{Broker: host, Port: port}, ClientOptions{})
	states := make(chan bool, 10)
	c.OnConnectionState(func(on bool) { states <- on })
	in := newInbox()
	c.Subscribe(pre+"r", 0, in.cb)
	in.expect(t, "kept", true)

	c.mu.Lock()
	conn := c.conn
	c.mu.Unlock()
	_ = conn.Close()
	for _, want := range []bool{false, true} {
		select {
		case got := <-states:
			if got != want {
				t.Fatalf("connection state %v, want %v", got, want)
			}
		case <-time.After(5 * time.Second):
			t.Fatalf("no connection state %v", want)
		}
	}
	// A new connection replays the retained message to every subscriber.
	in.expect(t, "kept", true)
	publish(t, p, pre+"r", "live", false)
	in.expect(t, "live", false)
}

func TestBirthAndWill(t *testing.T) {
	host, port := brokerAddr(t)
	pre := prefix()
	p := peer(t, host, port)
	got := make(chan string, 10)
	tok := p.Subscribe(context.Background(), pre+"status", 1, func(_ context.Context, _ *mq.Client, m mq.Message) { got <- string(m.Payload) })
	if err := tok.Wait(context.Background()); err != nil {
		t.Fatal(err)
	}
	expect := func(want string) {
		t.Helper()
		select {
		case s := <-got:
			if s != want {
				t.Fatalf("status %q, want %q", s, want)
			}
		case <-time.After(5 * time.Second):
			t.Fatalf("no status %q", want)
		}
	}
	started := make(chan struct{})
	conf := Config{
		Broker: host, Port: port, Protocol: Protocol5,
		Birth: &PublishMessage{Topic: pre + "status", Payload: []byte("online"), QoS: 1},
		Will:  &PublishMessage{Topic: pre + "status", Payload: []byte("offline"), QoS: 1},
	}
	c := start(t, conf, ClientOptions{Started: started})
	select {
	case s := <-got:
		t.Fatalf("birth %q before HA started", s)
	case <-time.After(200 * time.Millisecond):
	}
	close(started)
	expect("online")
	c.Stop(context.Background(), false)
	expect("offline")

	// A graceful stop sends no will.
	c = start(t, conf, ClientOptions{})
	expect("online")
	c.Stop(context.Background(), true)
	select {
	case s := <-got:
		t.Fatalf("status %q after a graceful stop", s)
	case <-time.After(300 * time.Millisecond):
	}
}

func TestPublishErrors(t *testing.T) {
	c := New(Config{Broker: "127.0.0.1", Port: 1}, ClientOptions{Log: quiet()})
	c.reconnectInterval = time.Hour
	c.Start()
	defer c.Stop(context.Background(), true)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if c.WaitAvailable(ctx) {
		t.Fatal("connected to a closed port")
	}
	if err := c.Publish(ctx, "a", nil, 0, false, nil); !errors.Is(err, ErrNotConnected) {
		t.Errorf("publish: %v", err)
	}
	expiry := uint32(10)
	if err := c.Publish(ctx, "a", nil, 0, false, &expiry); !errors.Is(err, ErrExpiryNotSupported) {
		t.Errorf("publish with expiry on 3.1.1: %v", err)
	}
}

func TestIsAuthError(t *testing.T) {
	for _, tc := range []struct {
		err  error
		want bool
	}{
		{nil, false},
		{errors.New("dial tcp: refused"), false},
		{mq.ErrBadUsernameOrPassword, true},
		{mq.ErrNotAuthorized, true},
		{&mq.Error{ReasonCode: 0x86}, true},
		{&mq.Error{ReasonCode: 0x8C}, true},
		{&mq.Error{ReasonCode: 0x88}, false}, // server unavailable
	} {
		if got := isAuthError(tc.err); got != tc.want {
			t.Errorf("isAuthError(%v) = %v", tc.err, got)
		}
	}
}

func TestRandomClientID(t *testing.T) {
	a, b := randomClientID(), randomClientID()
	if len(a) != 22 || a == b {
		t.Errorf("client ids %q %q", a, b)
	}
}

// proxyTo pipes conn to the broker.
func proxyTo(conn net.Conn, addr string) {
	defer conn.Close()
	up, err := net.Dial("tcp", addr)
	if err != nil {
		return
	}
	defer up.Close()
	go func() { _, _ = io.Copy(up, conn); _ = up.Close() }()
	_, _ = io.Copy(conn, up)
}

func TestWebsockets(t *testing.T) {
	host, port := brokerAddr(t)
	broker := net.JoinHostPort(host, strconv.Itoa(port))
	headers := make(chan string, 1)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/mqtt" {
			http.NotFound(w, r)
			return
		}
		headers <- r.Header.Get("X-Test")
		ws, err := websocket.Accept(w, r, &websocket.AcceptOptions{Subprotocols: []string{"mqtt"}})
		if err != nil {
			return
		}
		proxyTo(websocket.NetConn(context.Background(), ws, websocket.MessageBinary), broker)
	}))
	defer srv.Close()
	wsHost, wsPort, _ := net.SplitHostPort(srv.Listener.Addr().String())
	n, _ := strconv.Atoi(wsPort)
	pre := prefix()
	c := start(t, Config{
		Broker: wsHost, Port: n, Transport: TransportWebsockets,
		WSPath: "/mqtt", WSHeaders: map[string]string{"X-Test": "yes"},
	}, ClientOptions{})
	if h := <-headers; h != "yes" {
		t.Errorf("header %q", h)
	}
	in := newInbox()
	c.Subscribe(pre+"ws", 0, in.cb)
	subscribed(t, c, pre+"ws", 0)
	if err := c.Publish(context.Background(), pre+"ws", []byte("over ws"), 1, false, nil); err != nil {
		t.Fatal(err)
	}
	in.expect(t, "over ws", false)
}

func TestTLS(t *testing.T) {
	host, port := brokerAddr(t)
	broker := net.JoinHostPort(host, strconv.Itoa(port))
	cert, pool := selfSigned(t)
	ln, err := tls.Listen("tcp", "127.0.0.1:0", &tls.Config{Certificates: []tls.Certificate{cert}})
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	go func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			go proxyTo(conn, broker)
		}
	}()
	n := ln.Addr().(*net.TCPAddr).Port
	pre := prefix()
	c := start(t, Config{Broker: "localhost", Port: n, TLS: &tls.Config{RootCAs: pool}}, ClientOptions{})
	in := newInbox()
	c.Subscribe(pre+"tls", 0, in.cb)
	subscribed(t, c, pre+"tls", 0)
	if err := c.Publish(context.Background(), pre+"tls", []byte("secret"), 0, false, nil); err != nil {
		t.Fatal(err)
	}
	in.expect(t, "secret", false)
}

func selfSigned(t *testing.T) (tls.Certificate, *x509.CertPool) {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	tmpl := &x509.Certificate{
		SerialNumber: big.NewInt(1),
		Subject:      pkix.Name{CommonName: "localhost"},
		DNSNames:     []string{"localhost"},
		NotBefore:    time.Now().Add(-time.Hour),
		NotAfter:     time.Now().Add(time.Hour),
		IsCA:         true,
		KeyUsage:     x509.KeyUsageDigitalSignature | x509.KeyUsageCertSign,
		ExtKeyUsage:  []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},

		BasicConstraintsValid: true,
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	leaf, _ := x509.ParseCertificate(der)
	pool := x509.NewCertPool()
	pool.AddCert(leaf)
	return tls.Certificate{Certificate: [][]byte{der}, PrivateKey: key, Leaf: leaf}, pool
}
