package light

import (
	_ "embed"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"sync"

	"github.com/gonzalop/hago/internal/color"
	"github.com/gonzalop/hago/internal/core"
	"github.com/gonzalop/hago/internal/pyval"
	"github.com/gonzalop/hago/internal/schema"
)

//go:embed light_profiles.csv
var builtinProfiles string

// Profile is a light profile (Profile): a named colour, brightness and
// transition.
type Profile struct {
	Name       string
	ColorX     *float64
	ColorY     *float64
	Brightness *int64
	Transition *float64
	// HSColor is ColorX/ColorY converted to hue and saturation (nil when
	// either is missing).
	HSColor *[2]float64
}

// coerceNone is _coerce_none: an empty string becomes None.
func coerceNone(v any) (any, error) {
	s, ok := v.(string)
	if !ok {
		return nil, schema.Errorf("Expected a string")
	}
	if s != "" {
		return nil, schema.Errorf("Not an empty string")
	}
	return nil, nil
}

// profileSchema is Profile.SCHEMA.
var profileSchema = func() schema.Validator {
	f := schema.Any(schema.SmallFloat, coerceNone)
	b := schema.Any(schema.Byte, coerceNone)
	t := schema.Any(ValidTransition, coerceNone)
	return schema.Any(
		schema.ExactSequence(schema.Str, f, f, b),
		schema.ExactSequence(schema.Str, f, f, b, t),
	)
}()

// profileFromRow is Profile.from_csv_row.
func profileFromRow(row []string) (*Profile, error) {
	items := make([]any, len(row))
	for i, s := range row {
		items[i] = s
	}
	v, err := profileSchema(pyval.NewList(items...))
	if err != nil {
		return nil, err
	}
	vals, _ := pyval.ToSlice(v)
	p := &Profile{Name: vals[0].(string)}
	optF := func(x any) *float64 {
		if x == nil {
			return nil
		}
		f, _ := pyval.AsFloat(x)
		return &f
	}
	p.ColorX, p.ColorY = optF(vals[1]), optF(vals[2])
	if vals[3] != nil {
		b := toInt(vals[3])
		p.Brightness = &b
	}
	if len(vals) > 4 {
		p.Transition = optF(vals[4])
	}
	if p.ColorX != nil && p.ColorY != nil {
		hs := color.XYToHS(*p.ColorX, *p.ColorY)
		p.HSColor = &hs
	}
	return p, nil
}

// Profiles holds the light profiles (Profiles): the built-in ones and
// those of light_profiles.csv in the configuration directory.
type Profiles struct {
	hass *core.Hass
	mu   sync.RWMutex
	data map[string]*Profile
}

var profilesByHass sync.Map

// NewProfiles returns the (not yet loaded) profiles of an instance and
// makes them its profiles (hass.data[DATA_PROFILES]).
func NewProfiles(h *core.Hass) *Profiles {
	p := &Profiles{hass: h, data: map[string]*Profile{}}
	profilesByHass.Store(h, p)
	return p
}

// GetProfiles returns the profiles of an instance set up with Setup.
func GetProfiles(h *core.Hass) *Profiles {
	if p, ok := profilesByHass.Load(h); ok {
		return p.(*Profiles)
	}
	return nil
}

func (p *Profiles) logger() *slog.Logger {
	if p != nil && p.hass != nil && p.hass.Log != nil {
		return p.hass.Log
	}
	return slog.Default()
}

// Load (re)loads the built-in profiles and the configuration directory's
// light_profiles.csv (_load_profile_data). A row that fails validation is
// logged and ends the reading of its file.
func (p *Profiles) Load() {
	profiles := map[string]*Profile{}
	p.loadText(profiles, builtinProfiles, "homeassistant/components/light/"+ProfilesFile)
	if p.hass != nil {
		path := filepath.Join(p.hass.ConfigDir, ProfilesFile)
		if raw, err := os.ReadFile(path); err == nil {
			p.loadText(profiles, string(raw), path)
		}
	}
	p.mu.Lock()
	p.data = profiles
	p.mu.Unlock()
}

func (p *Profiles) loadText(profiles map[string]*Profile, text, path string) {
	rows := parseCSV(text)
	if len(rows) > 0 {
		rows = rows[1:] // the header
	}
	for _, row := range rows {
		prof, err := profileFromRow(row)
		if err != nil {
			items := make([]any, len(row))
			for i, s := range row {
				items[i] = s
			}
			p.logger().Error(fmt.Sprintf("Error parsing light profile row '%s' from %s: %s",
				pyval.Repr(pyval.NewList(items...)), path, err))
			return
		}
		profiles[prof.Name] = prof
	}
}

// Get returns a profile by name.
func (p *Profiles) Get(name string) *Profile {
	p.mu.RLock()
	defer p.mu.RUnlock()
	return p.data[name]
}

// ApplyDefault applies the light's default profile (<entity_id>.default,
// then group.all_lights.default) to turn_on parameters (apply_default):
// all of it when the light is off or no parameters are given, else only
// its transition.
func (p *Profiles) ApplyDefault(entityID string, stateOn bool, params *pyval.Dict) {
	for _, id := range []string{entityID, "group.all_lights"} {
		name := id + ".default"
		prof := p.Get(name)
		if prof == nil {
			continue
		}
		if !stateOn || params.Len() == 0 {
			p.ApplyProfile(name, params)
		} else if prof.Transition != nil {
			setDefault(params, AttrTransition, *prof.Transition)
		}
	}
}

// ApplyProfile applies a profile to turn_on parameters (apply_profile):
// its colour unless a colour is given, its brightness and transition
// unless given.
func (p *Profiles) ApplyProfile(name string, params *pyval.Dict) {
	prof := p.Get(name)
	if prof == nil {
		return
	}
	if prof.HSColor != nil {
		colored := false
		for _, k := range []string{AttrColorName, AttrColorTempKelvin, AttrHSColor, AttrRGBColor,
			AttrRGBWColor, AttrRGBWWColor, AttrXYColor, AttrWhite} {
			if has(params, k) {
				colored = true
				break
			}
		}
		if !colored {
			_ = params.Set(AttrHSColor, floatTuple(prof.HSColor[:]...))
		}
	}
	if prof.Brightness != nil {
		setDefault(params, AttrBrightness, *prof.Brightness)
	}
	if prof.Transition != nil {
		setDefault(params, AttrTransition, *prof.Transition)
	}
}

// parseCSV splits text into rows as Python's csv.reader does with the
// default (excel, non-strict) dialect: a blank line is an empty row.
func parseCSV(text string) [][]string {
	text = strings.ReplaceAll(strings.ReplaceAll(text, "\r\n", "\n"), "\r", "\n")
	var rows [][]string
	var row []string
	var field strings.Builder
	inQuotes, quoted, started := false, false, false
	endField := func() {
		row = append(row, field.String())
		field.Reset()
		quoted = false
	}
	for i := 0; i < len(text); i++ {
		c := text[i]
		switch {
		case inQuotes:
			if c == '"' {
				if i+1 < len(text) && text[i+1] == '"' {
					field.WriteByte('"')
					i++
				} else {
					inQuotes = false
				}
			} else {
				field.WriteByte(c)
			}
		case c == ',':
			endField()
			started = true
		case c == '\n':
			if started || field.Len() > 0 || quoted {
				endField()
			}
			if row == nil {
				row = []string{}
			}
			rows = append(rows, row)
			row, started = nil, false
		case c == '"' && field.Len() == 0 && !quoted:
			inQuotes, quoted, started = true, true, true
		default:
			field.WriteByte(c)
			started = true
		}
	}
	if started || field.Len() > 0 || inQuotes || quoted {
		endField()
		rows = append(rows, row)
	}
	return rows
}
