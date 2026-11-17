package light

import (
	"bytes"
	"context"
	"log/slog"
	"reflect"
	"strings"
	"testing"

	"github.com/gonzalop/hago/internal/components/platformtest"
	"github.com/gonzalop/hago/internal/core"
	"github.com/gonzalop/hago/internal/entity"
	"github.com/gonzalop/hago/internal/pyval"
)

func TestParseCSV(t *testing.T) {
	// Expectations from CPython's csv.reader.
	cases := []struct {
		in   string
		want [][]string
	}{
		{"a,b\n1,2\n", [][]string{{"a", "b"}, {"1", "2"}}},
		{"a,b\n\n1,2\n", [][]string{{"a", "b"}, {}, {"1", "2"}}},
		{"x\r\ny,z\r\n", [][]string{{"x"}, {"y", "z"}}},
		{"\"q,1\",\"say \"\"hi\"\"\",3\n", [][]string{{"q,1", "say \"hi\"", "3"}}},
		{"a,\"b\nc\",d\n", [][]string{{"a", "b\nc", "d"}}},
		{"a,,\n", [][]string{{"a", "", ""}}},
		{",\n", [][]string{{"", ""}}},
		{"ab\"c,d\n", [][]string{{"ab\"c", "d"}}},
		{"\"ab\"c,d\n", [][]string{{"abc", "d"}}},
		{"last,no newline", [][]string{{"last", "no newline"}}},
		{"\"unterminated,x\n", [][]string{{"unterminated,x\n"}}},
	}
	for _, c := range cases {
		if got := parseCSV(c.in); !reflect.DeepEqual(got, c.want) {
			t.Errorf("%q: got %q, want %q", c.in, got, c.want)
		}
	}
}

func TestFilterSupportedColorModes(t *testing.T) {
	cases := []struct {
		in, want []string
		err      bool
	}{
		{[]string{"onoff"}, []string{"onoff"}, false},
		{[]string{"onoff", "brightness"}, []string{"brightness"}, false},
		{[]string{"brightness", "hs", "onoff"}, []string{"hs"}, false},
		{[]string{"hs", "white"}, []string{"hs", "white"}, false},
		{[]string{"white"}, nil, true},
		{[]string{"unknown"}, nil, true},
		{nil, nil, true},
	}
	for _, c := range cases {
		got, err := FilterSupportedColorModes(c.in)
		if (err != nil) != c.err || !reflect.DeepEqual(got, c.want) {
			t.Errorf("%v: got %v %v", c.in, got, err)
		}
	}
	if _, err := ValidSupportedColorModes([]string{"onoff", "brightness"}); err == nil ||
		err.Error() != "Invalid supported_color_modes [<ColorMode.BRIGHTNESS: 'brightness'>, <ColorMode.ONOFF: 'onoff'>]" {
		t.Errorf("valid: %v", err)
	}
}

// overrider overrides properties and the toggle.
type overrider struct {
	Entity
	toggled *pyval.Dict
	on      *pyval.Dict
}

func (o *overrider) Brightness() *int64 { b := int64(42); return &b }

func (o *overrider) SupportedColorModes() []string { return []string{ColorModeBrightness} }

func (o *overrider) ToggleOnOff(_ context.Context, p *pyval.Dict) error {
	o.toggled = p
	return nil
}

func (o *overrider) TurnOn(_ context.Context, p *pyval.Dict) error {
	o.on = p
	return nil
}

func TestOverridesAndHelpers(t *testing.T) {
	env := platformtest.NewEnv(t)
	c := Setup(env.M)
	o := &overrider{}
	o.Attr.Name = entity.Set(entity.Ptr("Over"))
	o.Attr.ShouldPoll = entity.Set(false)
	o.AttrIsOn = entity.Ptr(true)
	o.AttrColorMode = entity.Ptr(ColorModeBrightness)
	ctx := context.Background()
	if err := c.AddEntities(ctx, []entity.Entity{o}, false); err != nil {
		t.Fatal(err)
	}
	st := env.Hass.States.Get("light.over")
	if b, _ := st.Attributes.GetStr(AttrBrightness); b != int64(42) {
		t.Fatalf("overridden brightness not used: %v", st.Attributes)
	}
	if !IsOn(env.Hass, "light.over") {
		t.Fatal("IsOn")
	}
	modes, ok, err := GetSupportedColorModes(env.Hass, env.Reg.Entities, "light.over")
	if err != nil || !ok || !reflect.DeepEqual(modes, []string{"brightness"}) {
		t.Fatalf("GetSupportedColorModes: %v %v %v", modes, ok, err)
	}
	if _, _, err := GetSupportedColorModes(env.Hass, env.Reg.Entities, "light.nope"); err == nil || err.Error() != "Unknown entity light.nope" {
		t.Fatalf("unknown entity: %v", err)
	}
	if _, err := env.Hass.Services.Call(ctx, Domain, "toggle", pyval.DictOf("entity_id", "light.over", "color_name", "red"), core.CallOptions{Blocking: true}); err != nil {
		t.Fatal(err)
	}
	if got, _ := pyval.Orjson(o.toggled); string(got) != `{"rgb_color":[255,0,0]}` {
		t.Fatalf("toggle override got %s", got)
	}
	// brightness_step starts from the overridden brightness.
	if _, err := env.Hass.Services.Call(ctx, Domain, "turn_on", pyval.DictOf("entity_id", "light.over", "brightness_step", int64(8)), core.CallOptions{Blocking: true}); err != nil {
		t.Fatal(err)
	}
	if got, _ := pyval.Orjson(o.on); string(got) != `{"brightness":50}` {
		t.Fatalf("turn_on got %s", got)
	}
}

func TestInvalidLightErrors(t *testing.T) {
	var buf bytes.Buffer
	old := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&buf, nil)))
	defer slog.SetDefault(old)

	e := &Entity{}
	e.SetEntityID("light.bad")
	e.AttrIsOn = entity.Ptr(true)
	_ = e.CapabilityAttributes()
	_ = e.StateAttributes()
	if !strings.Contains(buf.String(), "light.bad (<class 'light.Entity'>) does not set supported color modes") ||
		!strings.Contains(buf.String(), "does not report a color mode") {
		t.Fatalf("log: %s", buf.String())
	}
	if _, err := ProcessTurnOnParams(nil, e, pyval.NewDict()); err == nil ||
		err.Error() != "light.bad (<class 'light.Entity'>) does not set supported color modes" {
		t.Fatalf("process: %v", err)
	}
	e.AttrSupportedColorModes = []string{"onoff", "hs"}
	if _, err := FilterTurnOnParams(e, pyval.NewDict()); err == nil ||
		err.Error() != "light.bad (<class 'light.Entity'>) sets invalid supported color modes {<ColorMode.HS: 'hs'>, <ColorMode.ONOFF: 'onoff'>}" {
		t.Fatalf("filter: %v", err)
	}
}
