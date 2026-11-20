package mqtt

import (
	"sync"

	"github.com/gonzalop/mq"
)

// FakeBroker stands in for the broker in tests (HA's mqtt_mock): a client
// started with it is connected at once, the messages it publishes are
// recorded and Fire delivers a message to its subscribers.
type FakeBroker struct {
	mu        sync.Mutex
	clients   []*Client
	published []PublishMessage
}

// Take returns the messages published since the last Take.
func (b *FakeBroker) Take() []PublishMessage {
	b.mu.Lock()
	defer b.mu.Unlock()
	out := b.published
	b.published = nil
	return out
}

// Fire delivers a message to the connected clients' matching filters, in
// subscription order of the wildcard filters after the plain one.
func (b *FakeBroker) Fire(topic string, payload []byte, qos byte, retain bool) {
	b.mu.Lock()
	clients := append([]*Client(nil), b.clients...)
	b.mu.Unlock()
	for _, c := range clients {
		c.mu.Lock()
		var filters []string
		if c.filters[topic] != nil {
			filters = append(filters, topic)
		}
		for _, w := range c.wildcards {
			if mq.MatchTopic(w, topic) {
				filters = append(filters, w)
			}
		}
		c.mu.Unlock()
		for _, f := range filters {
			c.deliver(f, mq.Message{Topic: topic, Payload: payload, QoS: mq.QoS(qos), Retained: retain})
		}
	}
}

func (b *FakeBroker) publish(m PublishMessage) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.published = append(b.published, m)
}

// fakeStart connects c to its fake broker.
func (c *Client) fakeStart() {
	b := c.opts.Fake
	b.mu.Lock()
	b.clients = append(b.clients, c)
	b.mu.Unlock()
	c.mu.Lock()
	c.connected = true
	hooks := c.stateHooks()
	c.mu.Unlock()
	for _, fn := range hooks {
		fn(true)
	}
	c.result(true)
}

// fakeStop disconnects c from its fake broker.
func (c *Client) fakeStop() {
	b := c.opts.Fake
	b.mu.Lock()
	for i, o := range b.clients {
		if o == c {
			b.clients = append(b.clients[:i], b.clients[i+1:]...)
			break
		}
	}
	b.mu.Unlock()
	c.mu.Lock()
	was := c.connected
	c.connected, c.stopped = false, true
	hooks := c.stateHooks()
	c.mu.Unlock()
	if was {
		for _, fn := range hooks {
			fn(false)
		}
	}
}

// SetConnected drops or restores the clients' connection, as the broker
// going away and coming back (MQTT_CONNECTION_STATE).
func (b *FakeBroker) SetConnected(connected bool) {
	b.mu.Lock()
	clients := append([]*Client(nil), b.clients...)
	b.mu.Unlock()
	for _, c := range clients {
		c.mu.Lock()
		changed := c.connected != connected
		c.connected = connected
		hooks := c.stateHooks()
		c.mu.Unlock()
		if changed {
			for _, fn := range hooks {
				fn(connected)
			}
		}
	}
}
