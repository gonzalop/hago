package mqtt

import (
	"context"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gonzalop/hago/internal/components/cover"
	"github.com/gonzalop/hago/internal/components/light"
	"github.com/gonzalop/hago/internal/components/vacuum"
	"github.com/gonzalop/hago/internal/configentries"
	"github.com/gonzalop/hago/internal/pyval"
)

func TestReplaceTopicBaseEmptyBase(t *testing.T) {
	cases := []struct {
		name    string
		payload *pyval.Dict
	}{
		{
			name:    "empty_base_state_topic",
			payload: pyval.DictOf("~", "", "state_topic", "~"),
		},
		{
			name:    "missing_base_state_topic",
			payload: pyval.DictOf("state_topic", "~"),
		},
		{
			name: "empty_base_availability_topic",
			payload: pyval.DictOf(
				"~", "",
				"availability", pyval.NewList(pyval.DictOf("topic", "~")),
			),
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(_ *testing.T) {
			replaceTopicBase(tc.payload)
		})
	}
}

func TestDiscoveryNilUpdaterNotWedged(t *testing.T) {
	_, mq, _, _, _, _ := setupDeviceTriggerTest(t)
	entry := &configentries.Entry{EntryID: "mqtt_entry_1"}
	d := mq.disc

	h := discoveryHash{component: "nonexistent_platform", id: "obj1"}
	p := &discoveryPayload{
		d:     pyval.DictOf("state_topic", "a/b"),
		hash:  h,
		topic: "homeassistant/nonexistent_platform/obj1/config",
	}

	// 1. addComponent with nil platformHelper must clear already[h] and call done.
	d.addComponent(p, entry)
	d.mu.Lock()
	already := d.already[h]
	_, pending := d.pending[h]
	d.mu.Unlock()
	if already {
		t.Fatal("expected already[h] to be cleared when platformHelper is nil")
	}
	if pending {
		t.Fatal("expected pending[h] to be cleared after addComponent")
	}

	// 2. If already[h] is true but updated[h] is nil, process must still call done
	// rather than wedging pending[h] forever.
	d.setHash(h)
	mq.mu.Lock()
	mq.loaded[h.component] = true
	mq.mu.Unlock()

	d.process(h, p, entry)
	d.mu.Lock()
	_, stillPending := d.pending[h]
	d.mu.Unlock()
	if stillPending {
		t.Fatal("expected pending[h] to be cleared when upd is nil")
	}
}

func TestBinarySensorWillRemoveCancelsOffDelay(t *testing.T) {
	_, mq, _, _, _, _ := setupDeviceTriggerTest(t)

	sc := newSchemas(mq.o.Template, mq.log)
	_, bsDisc := sc.binarySensor()
	rawConf, err := bsDisc(pyval.DictOf("state_topic", "bs/t", "off_delay", int64(30)))
	if err != nil {
		t.Fatal(err)
	}
	b := newBinarySensor(mq, rawConf.(*pyval.Dict), nil, nil).(*mqttBinarySensor)
	b.EntityBase().SetEntityID("binary_sensor.test_off_delay")

	var fired atomic.Bool
	b.delayCancel = func() { fired.Store(true) }
	b.WillRemoveFromHass(context.Background())

	if !fired.Load() {
		t.Fatal("expected WillRemoveFromHass to cancel delayCancel")
	}
	if b.delayCancel != nil {
		t.Fatal("expected delayCancel to be nil after WillRemoveFromHass")
	}

	var expireCanceled, delayCanceled atomic.Bool
	b.expireCancel = func() { expireCanceled.Store(true) }
	b.delayCancel = func() { delayCanceled.Store(true) }
	b.setupFromConfig(pyval.DictOf("state_topic", "bs/t"))
	if !expireCanceled.Load() || b.expireCancel != nil {
		t.Fatal("expected setupFromConfig to cancel and nil expireCancel")
	}
	if !delayCanceled.Load() || b.delayCancel != nil {
		t.Fatal("expected setupFromConfig to cancel and nil delayCancel")
	}
}

func TestSensorSetupFromConfigCancelsExpireTimer(t *testing.T) {
	_, mq, _, _, _, _ := setupDeviceTriggerTest(t)

	var canceled atomic.Bool
	s := &mqttSensor{
		m:            mq,
		expireCancel: func() { canceled.Store(true) },
	}
	s.setupFromConfig(pyval.DictOf("state_topic", "sensors/t"))

	if !canceled.Load() {
		t.Fatal("expected setupFromConfig to cancel existing expireCancel")
	}
	if s.expireCancel != nil {
		t.Fatal("expected expireCancel to be nil after setupFromConfig")
	}
}

func TestConcurrentCoverDiscoveryUpdateAndServiceCalls(t *testing.T) {
	_, mq, _, _, _, _ := setupDeviceTriggerTest(t)

	sc := newSchemas(mq.o.Template, mq.log)
	_, coverDisc := sc.cover()
	raw1, err := coverDisc(pyval.DictOf(
		"name", "Blind A",
		"position_topic", "cover/pos",
		"set_position_topic", "cover/set_pos",
		"set_position_template", "{{ position }}",
		"tilt_command_topic", "cover/tilt",
		"tilt_command_template", "{{ tilt_position }}",
		"position_open", int64(100),
		"position_closed", int64(0),
	))
	if err != nil {
		t.Fatal(err)
	}
	raw2, err := coverDisc(pyval.DictOf(
		"name", "Blind B",
		"position_topic", "cover/pos",
		"set_position_topic", "cover/set_pos",
		"set_position_template", "{{ name }}:{{ position }}",
		"tilt_command_topic", "cover/tilt",
		"tilt_command_template", "{{ name }}:{{ tilt_position }}",
		"position_open", int64(200),
		"position_closed", int64(10),
	))
	if err != nil {
		t.Fatal(err)
	}
	conf1 := raw1.(*pyval.Dict)
	conf2 := raw2.(*pyval.Dict)

	c := newCover(mq, conf1, nil, nil).(*mqttCover)
	c.EntityBase().SetEntityID("cover.test_blind")

	ctx := context.Background()
	var wg sync.WaitGroup
	wg.Add(2)
	go func() {
		defer wg.Done()
		for i := range 50 {
			cfg := conf1
			if i%2 == 1 {
				cfg = conf2
			}
			c.Mutate(func() {
				c.conf = cfg
				c.setupFromConfig(cfg)
				c.setName(cfg)
			})
		}
	}()
	go func() {
		defer wg.Done()
		posParams := pyval.DictOf(cover.AttrPosition, int64(50))
		tiltParams := pyval.DictOf(cover.AttrTiltPosition, int64(50))
		for range 50 {
			_ = c.SetCoverPosition(ctx, posParams)
			_ = c.SetCoverTiltPosition(ctx, tiltParams)
			_ = c.OpenCoverTilt(ctx, nil)
		}
	}()
	wg.Wait()
}

func TestConcurrentLightDiscoveryUpdateAndTurnOn(t *testing.T) {
	_, mq, _, _, _, _ := setupDeviceTriggerTest(t)

	sc := newSchemas(mq.o.Template, mq.log)
	_, lightDisc := sc.light()

	type lightTester interface {
		TurnOn(context.Context, *pyval.Dict) error
		setupFromConfig(*pyval.Dict)
		base() *lightBase
	}
	mustValidate := func(d *pyval.Dict) *pyval.Dict {
		t.Helper()
		out, err := lightDisc(d)
		if err != nil {
			t.Fatal(err)
		}
		return out.(*pyval.Dict)
	}
	cases := []struct {
		name string
		make func() (lightTester, *pyval.Dict, *pyval.Dict)
	}{
		{
			name: "basic",
			make: func() (lightTester, *pyval.Dict, *pyval.Dict) {
				c1 := mustValidate(pyval.DictOf("command_topic", "l/set", "color_temp_command_topic", "l/ct", "color_temp_kelvin", false))
				c2 := mustValidate(pyval.DictOf("command_topic", "l/set", "color_temp_command_topic", "l/ct", "color_temp_kelvin", true))
				l := newLight(mq, c1, nil, nil).(*mqttLight)
				l.EntityBase().SetEntityID("light.test_basic")
				return l, c1, c2
			},
		},
		{
			name: "json",
			make: func() (lightTester, *pyval.Dict, *pyval.Dict) {
				c1 := mustValidate(pyval.DictOf("schema", "json", "command_topic", "l/set", "supported_color_modes", pyval.NewList("color_temp"), "color_temp_kelvin", false))
				c2 := mustValidate(pyval.DictOf("schema", "json", "command_topic", "l/set", "supported_color_modes", pyval.NewList("color_temp"), "color_temp_kelvin", true))
				l := newLight(mq, c1, nil, nil).(*mqttLightJSON)
				l.EntityBase().SetEntityID("light.test_json")
				return l, c1, c2
			},
		},
		{
			name: "template",
			make: func() (lightTester, *pyval.Dict, *pyval.Dict) {
				c1 := mustValidate(pyval.DictOf("schema", "template", "command_topic", "l/set", "command_on_template", "{{ color_temp }}", "command_off_template", "off", "color_temp_kelvin", false))
				c2 := mustValidate(pyval.DictOf("schema", "template", "command_topic", "l/set", "command_on_template", "{{ color_temp }}", "command_off_template", "off", "color_temp_kelvin", true))
				l := newLight(mq, c1, nil, nil).(*mqttLightTemplate)
				l.EntityBase().SetEntityID("light.test_tpl")
				return l, c1, c2
			},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(_ *testing.T) {
			l, c1, c2 := tc.make()
			b := l.base()
			ctx := context.Background()
			params := pyval.DictOf(light.AttrColorTempKelvin, int64(4000))

			var wg sync.WaitGroup
			wg.Add(2)
			go func() {
				defer wg.Done()
				for i := range 50 {
					cfg := c1
					if i%2 == 1 {
						cfg = c2
					}
					b.Mutate(func() {
						b.conf = cfg
						l.setupFromConfig(cfg)
					})
				}
			}()
			go func() {
				defer wg.Done()
				for range 50 {
					_ = l.TurnOn(ctx, params)
				}
			}()
			wg.Wait()
		})
	}
}

func TestConcurrentDiscoveryCallbackAndRemovedFromRegistry(t *testing.T) {
	_, mq, _, _, _, _ := setupDeviceTriggerTest(t)

	sc := newSchemas(mq.o.Template, mq.log)
	_, sensorDisc := sc.sensor()
	rawConf, err := sensorDisc(pyval.DictOf("state_topic", "s/t"))
	if err != nil {
		t.Fatal(err)
	}
	conf := rawConf.(*pyval.Dict)
	disc := &discoveryPayload{
		d:     pyval.DictOf("state_topic", "s/t", "origin", pyval.DictOf("name", "app")),
		hash:  discoveryHash{component: "sensor", id: "race1"},
		topic: "homeassistant/sensor/race1/config",
	}
	s := newSensor(mq, conf, nil, disc).(*mqttSensor)
	s.EntityBase().SetEntityID("sensor.race1")

	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()

	var wg sync.WaitGroup
	wg.Add(2)
	go func() {
		defer wg.Done()
		s.removedFromRegistry(ctx)
	}()
	go func() {
		defer wg.Done()
		s.discoveryCallback(&discoveryPayload{
			d:     pyval.DictOf("state_topic", "s/t2"),
			hash:  disc.hash,
			topic: disc.topic,
		})
	}()
	wg.Wait()
}

func TestVacuumStateMessageAcceptsRawBytes(t *testing.T) {
	_, mq, _, _, _, _ := setupDeviceTriggerTest(t)
	sc := newSchemas(mq.o.Template, mq.log)
	_, vacDisc := sc.vacuumPlatform()

	c, err := vacDisc(pyval.DictOf("state_topic", "v/state", "encoding", ""))
	if err != nil {
		t.Fatal(err)
	}
	v := newVacuum(mq, c.(*pyval.Dict), nil, nil).(*mqttVacuum)
	if err := v.stateMessageReceived(receiveMessage{
		Topic:   "v/state",
		Payload: []byte(`{"state":"cleaning"}`),
	}); err != nil {
		t.Fatal(err)
	}
	if v.AttrActivity == nil || *v.AttrActivity != vacuum.ActivityCleaning {
		t.Fatalf("AttrActivity = %v, want %q", v.AttrActivity, vacuum.ActivityCleaning)
	}
}

func TestLightTrackDistinguishesNilAndNilString(t *testing.T) {
	var l lightBase
	kNil := l.lightTrack()
	s := "<nil>"
	l.AttrEffect = &s
	kStr := l.lightTrack()
	if kNil == kStr {
		t.Fatalf("lightTrack collided between nil and \"<nil>\"")
	}
}
