package platforms_test

import (
	"encoding/json"
	"os"
	"slices"
	"testing"

	"github.com/gonzalop/hago/internal/components/automation"
	"github.com/gonzalop/hago/internal/components/camera"
	"github.com/gonzalop/hago/internal/components/climate"
	"github.com/gonzalop/hago/internal/components/cover"
	"github.com/gonzalop/hago/internal/components/event"
	"github.com/gonzalop/hago/internal/components/fan"
	"github.com/gonzalop/hago/internal/components/group"
	"github.com/gonzalop/hago/internal/components/humidifier"
	"github.com/gonzalop/hago/internal/components/image"
	"github.com/gonzalop/hago/internal/components/inputboolean"
	"github.com/gonzalop/hago/internal/components/inputbutton"
	"github.com/gonzalop/hago/internal/components/inputdatetime"
	"github.com/gonzalop/hago/internal/components/inputnumber"
	"github.com/gonzalop/hago/internal/components/inputselect"
	"github.com/gonzalop/hago/internal/components/inputtext"
	"github.com/gonzalop/hago/internal/components/light"
	"github.com/gonzalop/hago/internal/components/number"
	"github.com/gonzalop/hago/internal/components/person"
	"github.com/gonzalop/hago/internal/components/script"
	selectcomp "github.com/gonzalop/hago/internal/components/select"
	"github.com/gonzalop/hago/internal/components/sensor"
	"github.com/gonzalop/hago/internal/components/siren"
	"github.com/gonzalop/hago/internal/components/tag"
	"github.com/gonzalop/hago/internal/components/text"
	"github.com/gonzalop/hago/internal/components/update"
	"github.com/gonzalop/hago/internal/components/vacuum"
	"github.com/gonzalop/hago/internal/components/waterheater"
	"github.com/gonzalop/hago/internal/entity"
)

// TestUnrecordedAttributes compares the unrecorded attributes of the entity
// classes with the pinned release's (testdata/golden/recorder/unrecorded.json,
// tools/golden/run.sh recorder): every domain base class and every
// integration entity of its own domain; the platform entities embed them.
// The schedule's set is per entity (its custom data keys).
func TestUnrecordedAttributes(t *testing.T) {
	raw, err := os.ReadFile("../../../testdata/golden/recorder/unrecorded.json")
	if err != nil {
		t.Fatal(err)
	}
	var g struct {
		Domains   map[string][]string
		Platforms map[string]any
	}
	if err := json.Unmarshal(raw, &g); err != nil {
		t.Fatal(err)
	}
	want := func(key string) []string {
		if v, ok := g.Platforms[key]; ok {
			var out []string
			for _, a := range v.([]any) {
				out = append(out, a.(string))
			}
			return out
		}
		return g.Domains[key]
	}
	for key, e := range map[string]entity.Entity{
		"automation":                    &automation.Entity{},
		"camera":                        &camera.Entity{},
		"climate":                       &climate.Entity{},
		"cover":                         &cover.Entity{},
		"event":                         &event.Entity{},
		"fan":                           &fan.Entity{},
		"humidifier":                    &humidifier.Entity{},
		"image":                         &image.Entity{},
		"light":                         &light.Entity{},
		"number":                        &number.Entity{},
		"person":                        &person.Person{},
		"script":                        &script.Entity{},
		"select":                        &selectcomp.Entity{},
		"sensor":                        &sensor.Entity{},
		"siren":                         &siren.Entity{},
		"text":                          &text.Entity{},
		"update":                        &update.Entity{},
		"vacuum":                        &vacuum.Entity{},
		"water_heater":                  &waterheater.Entity{},
		"group.group":                   &group.Group{},
		"group.light":                   &group.LightGroup{},
		"group.binary_sensor":           &group.BinarySensorGroup{},
		"group.button":                  &group.ButtonGroup{},
		"group.switch":                  &group.SwitchGroup{},
		"group.sensor":                  &group.SensorGroup{},
		"group.cover":                   &group.CoverGroup{},
		"group.event":                   &group.EventGroup{},
		"group.fan":                     &group.FanGroup{},
		"group.lock":                    &group.LockGroup{},
		"group.notify":                  &group.NotifyGroup{},
		"group.valve":                   &group.ValveGroup{},
		"input_boolean.input_boolean":   &inputboolean.InputBoolean{},
		"input_button.input_button":     &inputbutton.InputButton{},
		"input_datetime.input_datetime": &inputdatetime.InputDatetime{},
		"input_number.input_number":     &inputnumber.InputNumber{},
		"input_select":                  &inputselect.InputSelect{},
		"input_text.input_text":         &inputtext.InputText{},
		"tag.tag":                       &tag.Entity{},
	} {
		var got []string
		if u, ok := e.(entity.UnrecordedAttributes); ok {
			got = slices.Clone(u.UnrecordedAttributes())
		}
		slices.Sort(got)
		got = slices.Compact(got)
		if w := want(key); !slices.Equal(got, w) {
			t.Errorf("%s: got %q, want %q", key, got, w)
		}
	}
}
