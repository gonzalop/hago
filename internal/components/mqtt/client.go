// Package mqtt is the MQTT integration. This file is the client: HA's
// components/mqtt/client.py on github.com/gonzalop/mq.
//
// mq handles the protocol. This client adds what HA does on top of paho:
// subscriptions are tracked per topic filter and sent to the broker in
// debounced batches at the highest requested QoS, a retained message reaches
// each subscriber once per topic until the next connection, wildcard filters
// carry MQTT 5 subscription identifiers so overlapping filters do not deliver
// a message twice, the connection is retried every 10 seconds, and the birth
// message goes out once HA has started and discovery has settled.
//
// shortcut: mq runs each handler call in its own goroutine, so two messages
// on one topic can reach subscribers out of order. Fine for sensors that
// report every few seconds; the fix is an ordered delivery option in mq.
package mqtt

import (
	"context"
	"crypto/rand"
	"crypto/tls"
	"errors"
	"fmt"
	"log/slog"
	"math/big"
	"net"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/coder/websocket"
	"github.com/gonzalop/mq"
)

// HA's client.py and const.py timings.
const (
	discoveryCooldown        = 5 * time.Second
	initialSubscribeCooldown = 500 * time.Millisecond
	subscribeCooldown        = 100 * time.Millisecond
	unsubscribeCooldown      = 100 * time.Millisecond
	timeoutAck               = 10 * time.Second
	mqttTimeout              = 5 * time.Second
	reconnectInterval        = 10 * time.Second
	defaultKeepalive         = 60 * time.Second
	defaultPort              = 1883
	maxSubscriptionID        = 1<<28 - 1

	// topicAliasMaximum is how many topic aliases the broker may use on
	// messages it sends us (MQTT 5): the topic is sent once, then a number.
	topicAliasMaximum = 5000
)

// Protocol versions as HA's config entry stores them.
const (
	Protocol31  = "3.1"
	Protocol311 = "3.1.1"
	Protocol5   = "5"
)

// Transports as HA's config entry stores them.
const (
	TransportTCP        = "tcp"
	TransportWebsockets = "websockets"
)

var (
	// ErrNotConnected is returned by Publish while there is no connection
	// (paho's MQTT_ERR_NO_CONN).
	ErrNotConnected = errors.New("the client is not currently connected")
	// ErrExpiryNotSupported is returned by Publish for a message expiry
	// interval on a protocol before MQTT 5.
	ErrExpiryNotSupported = errors.New("message expiry interval needs MQTT 5")
)

// PublishMessage is a message to publish: a birth or will message.
type PublishMessage struct {
	Topic   string
	Payload []byte
	QoS     byte
	Retain  bool
}

// Config is the broker connection, from the config entry.
type Config struct {
	Broker    string
	Port      int    // 0 means 1883
	ClientID  string // empty means a random 22 character id
	Protocol  string // empty means 3.1.1, as for entries migrated from YAML
	Username  *string
	Password  string
	Keepalive time.Duration // 0 means 60s
	Transport string        // empty means tcp
	WSPath    string        // empty means "/"
	WSHeaders map[string]string
	TLS       *tls.Config // nil means no TLS
	Birth     *PublishMessage
	Will      *PublishMessage
}

func (c *Config) port() int {
	if c.Port == 0 {
		return defaultPort
	}
	return c.Port
}

func (c *Config) addr() string {
	return net.JoinHostPort(c.Broker, strconv.Itoa(c.port()))
}

// Message is a received message, HA's ReceiveMessage.
type Message struct {
	Topic           string
	Payload         []byte
	QoS             byte
	Retain          bool
	SubscribedTopic string
	Timestamp       time.Time
}

// ClientOptions are the client's links to the rest of hago.
type ClientOptions struct {
	Log *slog.Logger
	// Started is closed when HA has started; the birth message waits for
	// it. Nil means started.
	Started <-chan struct{}
	// OnAuthFailed is called when the broker refuses the credentials; the
	// client stops retrying (HA starts a reauth flow).
	OnAuthFailed func()
	// Fake replaces the broker (tests).
	Fake *FakeBroker
}

// subscription is one subscriber, HA's Subscription.
type subscription struct {
	f        *filter
	qos      byte
	cb       func(Message)
	retained map[string]bool // topics whose retained message it has had
}

// filter is a topic filter with its subscribers.
type filter struct {
	topic    string
	wildcard bool
	subs     []*subscription
}

// Client is HA's MQTT class.
type Client struct {
	conf Config
	log  *slog.Logger
	opts ClientOptions

	// Cooldowns, shortened in tests.
	discoveryCooldown time.Duration
	reconnectInterval time.Duration

	mu        sync.Mutex
	cli       *mq.Client
	conn      net.Conn // the current connection, closed to drop it without DISCONNECT
	connected bool
	ids       bool // the broker takes subscription identifiers
	filters   map[string]*filter
	wildcards []string // wildcard filter topics in subscription order
	maxQoS    map[string]byte
	pending   map[string]byte // topics to subscribe, with their QoS
	unsubs    map[string]bool // topics to unsubscribe
	subIDs    map[string]int  // wildcard filter subscription identifiers
	freeIDs   []int
	nextID    int
	sub       *debouncer
	unsub     *debouncer

	lastSubscribe time.Time
	lastDiscovery time.Time

	onState   map[int]func(bool)
	onDone    map[int]func([]TopicQoS)
	nextHook  int
	available chan struct{} // closed on the first connection result
	firstOK   bool

	stop     chan struct{}
	stopped  bool
	stopCtx  context.Context
	graceful bool
	wg       sync.WaitGroup
}

// TopicQoS is a topic with the QoS it was subscribed with.
type TopicQoS struct {
	Topic string
	QoS   byte
}

// New returns a client for conf. Start connects it.
func New(conf Config, o ClientOptions) *Client {
	if o.Log == nil {
		o.Log = slog.Default()
	}
	c := &Client{
		conf: conf, log: o.Log, opts: o,
		discoveryCooldown: discoveryCooldown,
		reconnectInterval: reconnectInterval,
		filters:           map[string]*filter{},
		maxQoS:            map[string]byte{},
		pending:           map[string]byte{},
		unsubs:            map[string]bool{},
		subIDs:            map[string]int{},
		nextID:            2,
		onState:           map[int]func(bool){},
		onDone:            map[int]func([]TopicQoS){},
		available:         make(chan struct{}),
		stop:              make(chan struct{}),
	}
	c.sub = newDebouncer(initialSubscribeCooldown, c.performSubscriptions)
	c.unsub = newDebouncer(unsubscribeCooldown, c.performUnsubscribes)
	return c
}

// Start connects in the background and keeps reconnecting until Stop.
func (c *Client) Start() {
	if c.opts.Fake != nil {
		c.fakeStart()
		return
	}
	c.wg.Go(c.run)
}

// WaitAvailable waits for the first connection result, HA's
// async_wait_for_mqtt_client.
func (c *Client) WaitAvailable(ctx context.Context) bool {
	select {
	case <-c.available:
		c.mu.Lock()
		defer c.mu.Unlock()
		return c.firstOK
	case <-ctx.Done():
		return false
	}
}

// Connected reports whether the client has a connection.
func (c *Client) Connected() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.connected
}

// PendingSubscribes reports how many topic filters are waiting for debounced
// subscription dispatch.
func (c *Client) PendingSubscribes() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return len(c.pending)
}

// IsMQTTv5 reports whether the entry uses MQTT 5.
func (c *Client) IsMQTTv5() bool { return c.conf.Protocol == Protocol5 }

// OnConnectionState calls fn with true on connect and false on disconnect,
// HA's MQTT_CONNECTION_STATE signal.
func (c *Client) OnConnectionState(fn func(connected bool)) (cancel func()) {
	c.mu.Lock()
	defer c.mu.Unlock()
	id := c.nextHook
	c.nextHook++
	c.onState[id] = fn
	return func() {
		c.mu.Lock()
		defer c.mu.Unlock()
		delete(c.onState, id)
	}
}

// OnSubscribeDone calls fn once topic is subscribed with qos at the broker,
// right away if it already is, HA's async_on_subscribe_done.
func (c *Client) OnSubscribeDone(topic string, qos byte, fn func()) (cancel func()) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.connected && c.filters[topic] != nil {
		if _, pending := c.pending[topic]; !pending {
			go fn()
		}
	}
	id := c.nextHook
	c.nextHook++
	c.onDone[id] = func(done []TopicQoS) {
		if slices.Contains(done, TopicQoS{topic, qos}) {
			fn()
		}
	}
	return func() {
		c.mu.Lock()
		defer c.mu.Unlock()
		delete(c.onDone, id)
	}
}

// MarkDiscovery records a discovery message, which delays the birth message
// (MqttData.last_discovery).
func (c *Client) MarkDiscovery() {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.lastDiscovery = time.Now()
}

// Subscribe adds a subscriber to topic, a topic filter, and returns the
// function that removes it.
func (c *Client) Subscribe(topic string, qos byte, cb func(Message)) (unsubscribe func()) {
	c.mu.Lock()
	defer c.mu.Unlock()
	f := c.filters[topic]
	if f == nil {
		f = &filter{topic: topic, wildcard: strings.ContainsAny(topic, "+#")}
		c.filters[topic] = f
		if f.wildcard {
			c.wildcards = append(c.wildcards, topic)
			if _, ok := c.subIDs[topic]; !ok {
				c.subIDs[topic] = c.newID()
			}
		}
	}
	s := &subscription{f: f, qos: qos, cb: cb}
	f.subs = append(f.subs, s)
	if c.connected {
		c.queue([]TopicQoS{{topic, qos}})
		c.sub.schedule()
	}
	var once sync.Once
	return func() { once.Do(func() { c.remove(s) }) }
}

func (c *Client) newID() int {
	if n := len(c.freeIDs); n > 0 {
		id := c.freeIDs[n-1]
		c.freeIDs = c.freeIDs[:n-1]
		return id
	}
	id := c.nextID
	if id > maxSubscriptionID {
		// HA raises mqtt_max_subscription_id_reached; without an id the
		// filter is still delivered, only overlaps are not told apart.
		return 0
	}
	c.nextID++
	return id
}

// queue adds topics to the pending subscriptions at their highest QoS and
// drops pending unsubscribes of them. Called with c.mu held.
func (c *Client) queue(topics []TopicQoS) {
	for _, t := range topics {
		q := max(c.maxQoS[t.Topic], t.QoS)
		c.maxQoS[t.Topic] = q
		c.pending[t.Topic] = q
		delete(c.unsubs, t.Topic)
	}
}

// remove drops a subscriber, HA's _async_remove_tracked_subscription.
func (c *Client) remove(s *subscription) {
	c.mu.Lock()
	defer c.mu.Unlock()
	f := s.f
	f.subs = slices.DeleteFunc(f.subs, func(o *subscription) bool { return o == s })
	topic := f.topic
	if len(f.subs) == 0 {
		delete(c.filters, topic)
		if f.wildcard {
			c.wildcards = slices.DeleteFunc(c.wildcards, func(t string) bool { return t == topic })
		}
	}
	if !c.connected {
		return
	}
	if len(f.subs) > 0 {
		// Other subscribers remain: keep the broker subscription. Like HA,
		// a lower QoS is only used on the next subscribe.
		if c.maxQoS[topic] != 0 {
			var q byte
			for _, o := range f.subs {
				q = max(q, o.qos)
			}
			c.maxQoS[topic] = q
		}
		return
	}
	delete(c.maxQoS, topic)
	delete(c.pending, topic)
	c.unsubs[topic] = true
	c.unsub.schedule()
}

// Publish publishes a message and waits up to 10 seconds for the broker to
// acknowledge it (QoS 1 and 2). expiry is the MQTT 5 message expiry
// interval in seconds, or nil.
func (c *Client) Publish(ctx context.Context, topic string, payload []byte, qos byte, retain bool, expiry *uint32) error {
	if expiry != nil && !c.IsMQTTv5() {
		return ErrExpiryNotSupported
	}
	c.mu.Lock()
	cli := c.cli
	connected := c.connected
	c.mu.Unlock()
	if !connected {
		return ErrNotConnected
	}
	if c.opts.Fake != nil {
		c.opts.Fake.publish(PublishMessage{Topic: topic, Payload: payload, QoS: qos, Retain: retain})
		return nil
	}
	opts := []mq.PublishOption{mq.WithQoS(mq.QoS(qos)), mq.WithRetain(retain)}
	if expiry != nil {
		opts = append(opts, mq.WithMessageExpiry(*expiry))
	}
	if c.IsMQTTv5() && cli.ServerCapabilities().TopicAliasMaximum > 0 {
		opts = append(opts, mq.WithAlias())
	}
	c.log.Debug(fmt.Sprintf("Transmitting%s message on %s: '%s', qos: %d", retainedWord(retain), topic, payload, qos))
	return c.waitAck(ctx, cli.Publish(ctx, topic, payload, opts...), topic)
}

func retainedWord(retain bool) string {
	if retain {
		return " retained"
	}
	return ""
}

// waitAck waits for tok like _async_wait_for_mid_or_raise: a missing ACK is
// logged, not returned.
func (c *Client) waitAck(ctx context.Context, tok mq.Token, topic string) error {
	ctx, cancel := context.WithTimeout(ctx, timeoutAck)
	defer cancel()
	err := tok.Wait(ctx)
	if errors.Is(err, context.DeadlineExceeded) {
		c.log.Warn(fmt.Sprintf("No ACK from MQTT server in %d seconds (topic: %s)", int(timeoutAck/time.Second), topic))
		return nil
	}
	return err
}

// Stop disconnects. Without graceful the connection is just closed, so the
// broker publishes the will message (HA disconnects gracefully only when the
// entry is reloaded).
func (c *Client) Stop(ctx context.Context, graceful bool) {
	if c.opts.Fake != nil {
		c.fakeStop()
		return
	}
	c.sub.cancel()
	c.unsub.cancel()
	c.performUnsubscribes()
	c.mu.Lock()
	if c.stopped {
		c.mu.Unlock()
		return
	}
	c.stopped = true
	c.stopCtx, c.graceful = ctx, graceful
	close(c.stop)
	c.mu.Unlock()
	// run disconnects: two Disconnect calls race, and one can close the
	// connection before the other's DISCONNECT is out.
	c.wg.Wait()
	c.sub.cancel()
	c.sub.setTimeout(initialSubscribeCooldown)
}

// run connects and reconnects, HA's async_connect and _reconnect_loop: a
// lost connection is retried at once, then every 10 seconds.
func (c *Client) run() {
	failed := false
	for {
		lost, err := c.connect()
		if err == nil {
			failed = false
			select {
			case <-lost:
				c.disconnected(context.Background(), false)
				continue
			case <-c.stop:
				c.mu.Lock()
				ctx, graceful := c.stopCtx, c.graceful
				c.mu.Unlock()
				c.disconnected(ctx, !graceful)
				return
			}
		}
		if isAuthError(err) {
			c.log.Error("Unable to connect to the MQTT broker: " + err.Error())
			c.result(false)
			if c.opts.OnAuthFailed != nil {
				c.opts.OnAuthFailed()
			}
			return
		}
		if !failed {
			c.log.Error("Failed to connect to MQTT server due to exception: " + err.Error())
		} else {
			c.log.Debug("Error re-connecting to MQTT server due to exception: " + err.Error())
		}
		failed = true
		c.result(false)
		select {
		case <-time.After(c.reconnectInterval):
		case <-c.stop:
			return
		}
	}
}

// result records the first connection result for WaitAvailable.
func (c *Client) result(ok bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	select {
	case <-c.available:
	default:
		c.firstOK = ok
		close(c.available)
	}
}

// isAuthError reports a refusal HA answers with reauth: continue
// authentication, re-authenticate, bad user name or password, not
// authorized, bad authentication method.
func isAuthError(err error) bool {
	if err == nil {
		return false
	}
	if errors.Is(err, mq.ErrBadUsernameOrPassword) || errors.Is(err, mq.ErrNotAuthorized) {
		return true
	}
	if me, ok := errors.AsType[*mq.MqttError](err); ok {
		switch me.ReasonCode {
		case 0x18, 0x19, 0x86, 0x87, 0x8C:
			return true
		}
	}
	return false
}

// connect dials the broker and, on success, sets the connection up and
// returns a channel closed when it is lost.
func (c *Client) connect() (<-chan struct{}, error) {
	lost := make(chan struct{})
	var lostOnce sync.Once
	keepalive := c.conf.Keepalive
	if keepalive == 0 {
		keepalive = defaultKeepalive
	}
	ctx, cancel := context.WithTimeout(context.Background(), keepalive)
	defer cancel()
	go func() {
		select {
		case <-c.stop:
			cancel()
		case <-ctx.Done():
		}
	}()
	cli, conn, err := c.dialMQTT(ctx, func() { lostOnce.Do(func() { close(lost) }) })
	if err != nil {
		return nil, err
	}
	c.onConnect(cli, conn)
	return lost, nil
}

// dialMQTT opens the transport and sends CONNECT; onLost is called when an
// established connection drops.
func (c *Client) dialMQTT(ctx context.Context, onLost func()) (*mq.Client, net.Conn, error) {
	conf := &c.conf
	var conn net.Conn
	var connMu sync.Mutex
	version := mq.ProtocolV311
	if conf.Protocol == Protocol5 {
		version = mq.ProtocolV50
	}
	clientID := conf.ClientID
	if clientID == "" {
		clientID = randomClientID()
	}
	keepalive := conf.Keepalive
	if keepalive == 0 {
		keepalive = defaultKeepalive
	}
	opts := []mq.Option{
		mq.WithClientID(clientID),
		mq.WithProtocolVersion(version),
		mq.WithAutoProtocolVersion(false),
		mq.WithAutoReconnect(false),
		mq.WithCleanSession(true),
		mq.WithKeepAlive(keepalive),
		mq.WithLogger(c.log.With("mq", true)),
		mq.WithDialer(mq.DialFunc(func(ctx context.Context, _, _ string) (net.Conn, error) {
			nc, err := c.dial(ctx)
			connMu.Lock()
			conn = nc
			connMu.Unlock()
			return nc, err
		})),
		mq.WithOnConnectionLost(func(*mq.Client, error) { onLost() }),
	}
	if version == mq.ProtocolV50 {
		opts = append(opts, mq.WithTopicAliasMaximum(topicAliasMaximum))
	}
	if conf.Username != nil {
		opts = append(opts, mq.WithCredentials(*conf.Username, conf.Password))
	}
	if w := conf.Will; w != nil {
		opts = append(opts, mq.WithWill(w.Topic, w.Payload, mq.QoS(w.QoS), w.Retain))
	}
	cli, err := mq.DialContext(ctx, "tcp://"+conf.addr(), opts...)
	if err != nil {
		return nil, nil, err
	}
	connMu.Lock()
	defer connMu.Unlock()
	return cli, conn, nil
}

// TryConnection reports whether conf connects within 5 seconds, HA's
// try_connection (the config flow's and the protocol migration's check).
func TryConnection(conf Config, log *slog.Logger) bool {
	if log == nil {
		log = slog.New(slog.DiscardHandler)
	}
	c := New(conf, ClientOptions{Log: log})
	ctx, cancel := context.WithTimeout(context.Background(), mqttTimeout)
	defer cancel()
	cli, _, err := c.dialMQTT(ctx, func() {})
	if err != nil {
		return false
	}
	_ = cli.Disconnect(ctx)
	return true
}

// dial opens the transport: TCP or websockets, with TLS when configured.
func (c *Client) dial(ctx context.Context) (net.Conn, error) {
	conf := &c.conf
	if conf.Transport == TransportWebsockets {
		return c.dialWebsocket(ctx)
	}
	if conf.TLS != nil {
		d := tls.Dialer{Config: c.tlsConfig()}
		return d.DialContext(ctx, "tcp", conf.addr())
	}
	var d net.Dialer
	return d.DialContext(ctx, "tcp", conf.addr())
}

// tlsConfig is the TLS config with the broker as server name when unset.
func (c *Client) tlsConfig() *tls.Config {
	tc := c.conf.TLS.Clone()
	if tc.ServerName == "" {
		tc.ServerName = c.conf.Broker
	}
	return tc
}

// dialWebsocket opens an MQTT over websockets connection (subprotocol mqtt,
// binary frames), as paho's ws_set_options.
func (c *Client) dialWebsocket(ctx context.Context) (net.Conn, error) {
	conf := &c.conf
	scheme := "ws"
	hc := http.DefaultClient
	if conf.TLS != nil {
		scheme = "wss"
		hc = &http.Client{Transport: &http.Transport{TLSClientConfig: c.tlsConfig()}}
	}
	path := conf.WSPath
	if path == "" {
		path = "/"
	}
	u := url.URL{Scheme: scheme, Host: conf.addr(), Path: path}
	h := http.Header{}
	for k, v := range conf.WSHeaders {
		h.Set(k, v)
	}
	ws, _, err := websocket.Dial(ctx, u.String(), &websocket.DialOptions{
		HTTPClient: hc, HTTPHeader: h, Subprotocols: []string{"mqtt"},
	})
	if err != nil {
		return nil, err
	}
	ws.SetReadLimit(-1)
	return websocket.NetConn(context.Background(), ws, websocket.MessageBinary), nil
}

// onConnect is HA's _async_mqtt_on_connect after a successful CONNACK.
func (c *Client) onConnect(cli *mq.Client, conn net.Conn) {
	c.mu.Lock()
	c.cli, c.conn = cli, conn
	c.connected = true
	c.ids = false
	if c.IsMQTTv5() {
		c.ids = cli.ServerCapabilities().SubscriptionIDAvailable
		if !c.ids {
			c.log.Warn("Your MQTT broker reports it does not support Subscription Identifiers, " +
				"see https://docs.oasis-open.org/mqtt/mqtt/v5.0/os/mqtt-v5.0-os.html#_Toc3901092. " +
				"Please use a supported MQTT broker")
		}
	}
	c.queueResubscribe()
	hooks := c.stateHooks()
	c.mu.Unlock()
	c.log.Debug(fmt.Sprintf("Connected to MQTT server %s:%d", c.conf.Broker, c.conf.port()))
	for _, fn := range hooks {
		fn(true)
	}
	if birth := c.conf.Birth; birth != nil {
		c.wg.Go(func() { c.resubscribeAndBirth(*birth) })
	} else {
		c.sub.schedule()
	}
	c.result(true)
}

func (c *Client) stateHooks() []func(bool) {
	hooks := make([]func(bool), 0, len(c.onState))
	for _, fn := range c.onState {
		hooks = append(hooks, fn)
	}
	return hooks
}

// disconnected is HA's _async_mqtt_on_disconnect. With drop the connection
// is closed without DISCONNECT, so the broker publishes the will message.
func (c *Client) disconnected(ctx context.Context, drop bool) {
	c.mu.Lock()
	if !c.connected {
		c.mu.Unlock()
		return
	}
	c.connected = false
	cli, conn := c.cli, c.conn
	c.cli, c.conn = nil, nil
	hooks := c.stateHooks()
	c.mu.Unlock()
	if drop && conn != nil {
		_ = conn.Close()
	}
	// Sends DISCONNECT if the connection is still up and stops mq's loops.
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	_ = cli.Disconnect(ctx)
	cancel()
	c.log.Debug(fmt.Sprintf("Disconnected from MQTT server %s:%d", c.conf.Broker, c.conf.port()))
	for _, fn := range hooks {
		fn(false)
	}
}

// queueResubscribe queues every filter at its subscribers' highest QoS and
// forgets which retained messages were seen. Called with c.mu held.
func (c *Client) queueResubscribe() {
	clear(c.maxQoS)
	var topics []TopicQoS
	for topic, f := range c.filters {
		var q byte
		for _, s := range f.subs {
			q = max(q, s.qos)
			s.retained = nil
		}
		topics = append(topics, TopicQoS{topic, q})
	}
	c.queue(topics)
}

// resubscribeAndBirth is HA's _async_resubscribe_and_publish_birth_message.
func (c *Client) resubscribeAndBirth(birth PublishMessage) {
	c.sub.schedule()
	if c.opts.Started != nil {
		select {
		case <-c.opts.Started:
		case <-c.stop:
			return
		}
	}
	if !c.waitDiscoveryCooldown() {
		return
	}
	c.sub.execute()
	c.sub.setTimeout(subscribeCooldown)
	if err := c.Publish(context.Background(), birth.Topic, birth.Payload, birth.QoS, birth.Retain, nil); err != nil {
		c.log.Error("Error publishing the MQTT birth message: " + err.Error())
		return
	}
	c.log.Info("MQTT client initialized, birth message sent")
}

// waitDiscoveryCooldown waits until no discovery message or subscription
// came for 5 seconds, HA's _discovery_cooldown. It reports false on Stop.
func (c *Client) waitDiscoveryCooldown() bool {
	c.mu.Lock()
	now := time.Now()
	c.lastDiscovery, c.lastSubscribe = now, now
	c.mu.Unlock()
	for {
		c.mu.Lock()
		now := time.Now()
		last := c.lastSubscribe
		if len(c.pending) > 0 {
			last = now
		}
		wait := maxTime(c.lastDiscovery, last).Add(c.discoveryCooldown).Sub(now)
		c.mu.Unlock()
		if wait <= 0 {
			return true
		}
		select {
		case <-time.After(wait):
		case <-c.stop:
			return false
		}
	}
}

func maxTime(a, b time.Time) time.Time {
	if a.After(b) {
		return a
	}
	return b
}

// performSubscriptions sends the pending subscriptions, HA's
// _async_perform_subscriptions: wildcard filters one by one with their own
// subscription identifier, then the other topics (identifier 1).
func (c *Client) performSubscriptions() {
	c.mu.Lock()
	cli := c.cli
	if len(c.pending) == 0 || cli == nil {
		c.mu.Unlock()
		return
	}
	var order []TopicQoS
	for _, topic := range c.wildcards {
		if q, ok := c.pending[topic]; ok {
			order = append(order, TopicQoS{topic, q})
			delete(c.pending, topic)
		}
	}
	nwild := len(order)
	simple := make([]TopicQoS, 0, len(c.pending))
	for topic, q := range c.pending {
		simple = append(simple, TopicQoS{topic, q})
	}
	slices.SortFunc(simple, func(a, b TopicQoS) int { return strings.Compare(a.Topic, b.Topic) })
	order = append(order, simple...)
	clear(c.pending)
	ids := c.ids
	subIDs := make([]int, len(order))
	for i, t := range order[:nwild] {
		subIDs[i] = c.subIDs[t.Topic]
	}
	c.mu.Unlock()

	toks := make([]mq.Token, len(order))
	for i, t := range order {
		var opts []mq.SubscribeOption
		if ids {
			id := 1
			if i < nwild {
				id = subIDs[i]
			}
			if id > 0 {
				opts = append(opts, mq.WithSubscriptionIdentifier(id))
			}
		}
		c.log.Debug(fmt.Sprintf("Subscribing to topic %s with qos: %d", t.Topic, t.QoS))
		toks[i] = cli.Subscribe(context.Background(), t.Topic, mq.QoS(t.QoS), c.handler(t.Topic), opts...)
	}
	c.mu.Lock()
	c.lastSubscribe = time.Now()
	c.mu.Unlock()
	for i, tok := range toks {
		if err := c.waitAck(context.Background(), tok, order[i].Topic); err != nil {
			c.log.Warn(fmt.Sprintf("Error subscribing to %s: %v", order[i].Topic, err))
		}
	}
	c.mu.Lock()
	hooks := make([]func([]TopicQoS), 0, len(c.onDone))
	for _, fn := range c.onDone {
		hooks = append(hooks, fn)
	}
	c.mu.Unlock()
	for _, fn := range hooks {
		fn(order)
	}
}

// performUnsubscribes sends the pending unsubscribes, HA's
// _async_perform_unsubscribes, and then frees the identifiers of filters
// not subscribed again meanwhile.
func (c *Client) performUnsubscribes() {
	c.mu.Lock()
	cli := c.cli
	if len(c.unsubs) == 0 || cli == nil {
		c.mu.Unlock()
		return
	}
	topics := make([]string, 0, len(c.unsubs))
	for t := range c.unsubs {
		topics = append(topics, t)
	}
	clear(c.unsubs)
	c.mu.Unlock()
	slices.Sort(topics)
	toks := make([]mq.Token, len(topics))
	for i, t := range topics {
		c.log.Debug("Unsubscribing from topic " + t)
		toks[i] = cli.Unsubscribe(context.Background(), t)
	}
	for i, tok := range toks {
		if err := c.waitAck(context.Background(), tok, topics[i]); err != nil {
			c.log.Warn(fmt.Sprintf("Error unsubscribing from %s: %v", topics[i], err))
		}
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	for _, t := range topics {
		if id, ok := c.subIDs[t]; ok && c.filters[t] == nil {
			delete(c.subIDs, t)
			if id > 0 {
				c.freeIDs = append(c.freeIDs, id)
			}
		}
	}
}

// handler is the mq handler for a filter: mq matches the topic, this hands
// the message to the filter's current subscribers.
func (c *Client) handler(topic string) mq.MessageHandler {
	return func(_ *mq.Client, m mq.Message) { c.deliver(topic, m) }
}

// deliver is HA's _async_mqtt_on_message for one filter.
func (c *Client) deliver(filterTopic string, m mq.Message) {
	c.mu.Lock()
	f := c.filters[filterTopic]
	if f == nil || !c.connected {
		c.mu.Unlock()
		return
	}
	if c.ids && m.Properties != nil && len(m.Properties.SubscriptionIdentifier) > 0 {
		id := 1
		if f.wildcard {
			id = c.subIDs[filterTopic]
		}
		if !slices.Contains(m.Properties.SubscriptionIdentifier, id) {
			// Another of our filters asked for this copy.
			c.mu.Unlock()
			return
		}
	}
	var cbs []func(Message)
	for _, s := range f.subs {
		if m.Retained {
			if s.retained[m.Topic] {
				continue
			}
			if s.retained == nil {
				s.retained = map[string]bool{}
			}
			s.retained[m.Topic] = true
		}
		cbs = append(cbs, s.cb)
	}
	c.mu.Unlock()
	c.log.Debug(fmt.Sprintf("Received%s message on %s (qos=%d): %s", retainedWord(m.Retained), m.Topic, m.QoS, truncate(m.Payload)))
	msg := Message{
		Topic: m.Topic, Payload: m.Payload, QoS: byte(m.QoS), Retain: m.Retained,
		SubscribedTopic: filterTopic, Timestamp: time.Now(),
	}
	for _, cb := range cbs {
		c.call(cb, msg)
	}
}

func (c *Client) call(cb func(Message), msg Message) {
	defer func() {
		if r := recover(); r != nil {
			c.log.Error(fmt.Sprintf("Exception in callback when handling msg on '%s': '%s': %v", msg.Topic, truncate(msg.Payload), r))
		}
	}()
	cb(msg)
}

func truncate(b []byte) []byte {
	return b[:min(len(b), 8192)]
}

// randomClientID is paho's _base62(uuid4().int, padding=22).
func randomClientID() string {
	const digits = "0123456789ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz"
	n, err := rand.Int(rand.Reader, new(big.Int).Lsh(big.NewInt(1), 128))
	if err != nil {
		panic(err)
	}
	var out []byte
	base := big.NewInt(62)
	rem := new(big.Int)
	for n.Sign() > 0 {
		n.DivMod(n, base, rem)
		out = append(out, digits[rem.Int64()])
	}
	for len(out) < 22 {
		out = append(out, '0')
	}
	slices.Reverse(out)
	return string(out)
}

// debouncer runs job once calls to schedule stop for the cooldown, HA's
// EnsureJobAfterCooldown. A schedule while the job runs runs it again after.
type debouncer struct {
	mu      sync.Mutex
	timeout time.Duration
	timer   *time.Timer
	running bool
	again   bool
	job     func()
}

func newDebouncer(timeout time.Duration, job func()) *debouncer {
	return &debouncer{timeout: timeout, job: job}
}

func (d *debouncer) setTimeout(t time.Duration) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.timeout = t
}

func (d *debouncer) schedule() {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.timer != nil {
		d.timer.Reset(d.timeout)
		return
	}
	d.timer = time.AfterFunc(d.timeout, d.fire)
}

func (d *debouncer) fire() {
	d.mu.Lock()
	d.timer = nil
	d.mu.Unlock()
	d.execute()
}

// execute runs the job now, waiting for it.
func (d *debouncer) execute() {
	d.mu.Lock()
	if d.timer != nil {
		d.timer.Stop()
		d.timer = nil
	}
	if d.running {
		d.again = true
		d.mu.Unlock()
		return
	}
	d.running = true
	d.mu.Unlock()
	for {
		d.job()
		d.mu.Lock()
		if !d.again {
			d.running = false
			d.mu.Unlock()
			return
		}
		d.again = false
		d.mu.Unlock()
	}
}

func (d *debouncer) cancel() {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.timer != nil {
		d.timer.Stop()
		d.timer = nil
	}
}
