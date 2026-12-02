package weather

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/gonzalop/hago/internal/auth"
	"github.com/gonzalop/hago/internal/core"
	"github.com/gonzalop/hago/internal/entity"
	"github.com/gonzalop/hago/internal/httpapi"
	"github.com/gonzalop/hago/internal/pyval"
	"github.com/gonzalop/hago/internal/registry"
	"github.com/gonzalop/hago/internal/units"
	"github.com/gonzalop/hago/internal/wsapi"
)

type testWeather struct {
	Entity
	hourly     []Forecast
	twiceDaily []Forecast
}

func (w *testWeather) ForecastHourly(context.Context) ([]Forecast, error) {
	return w.hourly, nil
}

func (w *testWeather) ForecastTwiceDaily(context.Context) ([]Forecast, error) {
	return w.twiceDaily, nil
}

func TestWeatherStateAndUnitConversion(t *testing.T) {
	h := core.New(core.Options{})
	units.SetFor(h, units.USCustomary)
	m := entity.NewManager(h, registry.New(h, registry.Options{}), entity.Options{})
	Setup(m)
	p := m.NewPlatform(Domain, "test", entity.PlatformOptions{})

	tw := &testWeather{
		hourly: []Forecast{
			{
				Datetime:                 "2026-11-24T14:00:00-05:00",
				Condition:                new(ConditionSunny),
				NativeTemp:               new(20.0), // 20°C -> 68°F
				NativeWindSpeed:          new(16.09344),
				PrecipitationProbability: new(int64(15)),
			},
		},
		twiceDaily: []Forecast{
			{
				Datetime:   "2026-11-24T18:00:00-05:00",
				IsDaytime:  new(false),
				Condition:  new(ConditionClearNight),
				NativeTemp: new(10.0), // 10°C -> 50°F
			},
		},
	}
	tw.Attr.Name = registry.Set(new("Home"))
	tw.Attr.SupportedFeatures = new(FeatureForecastHourly | FeatureForecastTwiceDaily)
	tw.Fields = Fields{
		Condition:             new(ConditionPartlyCloudy),
		NativeTemperature:     new(20.0), // 68°F
		NativeTemperatureUnit: units.TemperatureCelsius,
		Humidity:              new(55.4),
		NativePressure:        new(101325.0), // Pa -> 29.92 inHg
		NativePressureUnit:    units.PressurePa,
		NativeWindSpeed:       new(16.09344), // km/h -> 10 mph
		NativeWindSpeedUnit:   units.SpeedKilometersPerHour,
		WindBearing:           int64(180),
		NativeVisibility:      new(16093.44), // m -> 10 mi
		NativeVisibilityUnit:  units.LengthMeters,
	}

	if err := p.AddEntities(context.Background(), []entity.Entity{tw}, false, nil); err != nil {
		t.Fatalf("AddEntities: %v", err)
	}
	h.BlockTillDone()

	st := h.States.Get("weather.home")
	if st == nil {
		t.Fatal("missing weather.home state")
	}
	if st.State != ConditionPartlyCloudy {
		t.Fatalf("state = %q, want %q", st.State, ConditionPartlyCloudy)
	}
	if got, _ := st.Attributes.GetStr(AttrTemperature); got != 68.0 {
		t.Fatalf("temperature = %v, want 68.0", got)
	}
	if got, _ := st.Attributes.GetStr(AttrTemperatureUnit); got != units.TemperatureFahrenheit {
		t.Fatalf("temperature_unit = %v, want °F", got)
	}
	if got, _ := st.Attributes.GetStr(AttrPressure); got != 29.92 {
		t.Fatalf("pressure = %v, want 29.92", got)
	}
	if got, _ := st.Attributes.GetStr(AttrWindSpeed); got != 10.0 {
		t.Fatalf("wind_speed = %v, want 10.0", got)
	}
	if got, _ := st.Attributes.GetStr(AttrVisibility); got != 10.0 {
		t.Fatalf("visibility = %v, want 10.0", got)
	}

	// Call weather.get_forecasts (hourly)
	data := pyval.NewDict()
	_ = data.Set("entity_id", "weather.home")
	_ = data.Set("type", ForecastHourly)
	resp, err := h.Services.Call(context.Background(), Domain, ServiceGetForecasts, data, core.CallOptions{Blocking: true, ReturnResponse: true})
	if err != nil {
		t.Fatalf("get_forecasts hourly: %v", err)
	}
	entResp, ok := resp.GetStr("weather.home")
	if !ok {
		t.Fatalf("missing weather.home in response: %v", resp)
	}
	fcList, _ := entResp.(*pyval.Dict).GetStr("forecast")
	fl := fcList.(*pyval.List)
	if len(fl.Items) != 1 {
		t.Fatalf("forecast len = %d, want 1", len(fl.Items))
	}
	first := fl.Items[0].(*pyval.Dict)
	if temp, _ := first.GetStr(AttrForecastTemp); temp != 68.0 {
		t.Fatalf("forecast temp = %v, want 68.0", temp)
	}

	// Unsupported forecast type ("daily") should fail validation.
	badData := pyval.NewDict()
	_ = badData.Set("entity_id", "weather.home")
	_ = badData.Set("type", ForecastDaily)
	if _, err := h.Services.Call(context.Background(), Domain, ServiceGetForecasts, badData, core.CallOptions{Blocking: true, ReturnResponse: true}); err == nil {
		t.Fatal("expected error for unsupported daily forecast")
	}

	// Forecast subscription receives updates.
	var gotEvents int
	unsub := tw.SubscribeForecast(ForecastHourly, func(fc *pyval.List) {
		if fc != nil && len(fc.Items) == 1 {
			gotEvents++
		}
	})
	tw.NotifyForecastListeners(context.Background(), ForecastHourly)
	if gotEvents != 1 {
		t.Fatalf("gotEvents = %d, want 1", gotEvents)
	}
	unsub()
	tw.NotifyForecastListeners(context.Background(), ForecastHourly)
	if gotEvents != 1 {
		t.Fatalf("expected no events after unsub, got %d", gotEvents)
	}
}

func TestWeatherTemperaturePrecisionAndForecastNull(t *testing.T) {
	// °F defaults to whole-degree rounding (PRECISION_WHOLE); °C defaults to tenths.
	h := core.New(core.Options{})
	units.SetFor(h, units.USCustomary)
	m := entity.NewManager(h, registry.New(h, registry.Options{}), entity.Options{})
	Setup(m)
	p := m.NewPlatform(Domain, "test", entity.PlatformOptions{})

	tw := &testWeather{
		hourly: []Forecast{
			{Datetime: "2026-11-24T14:00:00-05:00", NativeTemp: new(20.2)}, // 68.36°F -> 68.0
			{Datetime: "2026-11-24T15:00:00-05:00", NativeTemp: nil},       // explicit null
		},
	}
	tw.Attr.Name = registry.Set(new("Home"))
	tw.Attr.SupportedFeatures = new(FeatureForecastHourly)
	tw.Fields = Fields{
		Condition:             new(ConditionSunny),
		NativeTemperature:     new(20.2), // 68.36°F -> 68.0
		NativeTemperatureUnit: units.TemperatureCelsius,
	}
	if err := p.AddEntities(context.Background(), []entity.Entity{tw}, false, nil); err != nil {
		t.Fatalf("AddEntities: %v", err)
	}
	h.BlockTillDone()

	st := h.States.Get("weather.home")
	if got, _ := st.Attributes.GetStr(AttrTemperature); got != 68.0 {
		t.Fatalf("°F temperature = %v, want 68.0", got)
	}
	// StateAttributes should not duplicate *_unit attributes (they live in CapabilityAttributes).
	if _, ok := tw.StateAttributes().GetStr(AttrTemperatureUnit); ok {
		t.Fatal("StateAttributes should not duplicate temperature_unit")
	}
	// ConvertForecast rounds °F to whole and sets explicit temperature: nil when NativeTemp is nil.
	fc := tw.ConvertForecast(tw.hourly)
	if got, _ := fc.Items[0].(*pyval.Dict).GetStr(AttrForecastTemp); got != 68.0 {
		t.Fatalf("forecast[0].temperature = %v, want 68.0", got)
	}
	if v, ok := fc.Items[1].(*pyval.Dict).GetStr(AttrForecastTemp); !ok || v != nil {
		t.Fatalf("forecast[1].temperature = (%v, %v), want (nil, true)", v, ok)
	}

	// Precision override (0.5).
	tw.Fields.Precision = new(0.5)
	if got, _ := tw.StateAttributes().GetStr(AttrTemperature); got != 68.5 {
		t.Fatalf("0.5 precision temperature = %v, want 68.5", got)
	}

	// Metric (°C) defaults to tenths (0.1).
	tw.Fields.Precision = nil
	units.SetFor(h, units.Metric)
	if got, _ := tw.StateAttributes().GetStr(AttrTemperature); got != 20.2 {
		t.Fatalf("°C temperature = %v, want 20.2", got)
	}
}

func TestWeatherWSAPI(t *testing.T) {
	h := core.New(core.Options{ConfigDir: t.TempDir()})
	am, err := auth.New(h, auth.Options{})
	if err != nil {
		t.Fatal(err)
	}
	user, err := am.CreateUser("Admin", []string{auth.GroupIDAdmin}, nil)
	if err != nil {
		t.Fatal(err)
	}
	srv := httpapi.NewServer(h, &httpapi.ServerConfig{}, httpapi.Options{})
	ws, err := wsapi.Setup(h, wsapi.Options{HTTP: srv, Auth: am})
	if err != nil {
		t.Fatal(err)
	}
	m := entity.NewManager(h, registry.New(h, registry.Options{}), entity.Options{})
	RegisterAPI(m, ws)
	c := Setup(m)
	p := c.YAMLPlatform("test", 0, nil, nil)

	tw := &testWeather{
		hourly: []Forecast{{Datetime: "2026-01-01T00:00:00Z", NativeTemp: new(20.0)}},
	}
	tw.Attr.Name = entity.Set(new("Home"))
	tw.Attr.SupportedFeatures = new(FeatureForecastHourly)
	tw.Fields = Fields{NativeTemperatureUnit: units.TemperatureCelsius}
	if err := p.AddEntities(context.Background(), []entity.Entity{tw}, false, nil); err != nil {
		t.Fatal(err)
	}

	msgs := make(chan map[string]any, 16)
	conn := ws.LocalConn(user, func(b []byte) {
		var m map[string]any
		if err := json.Unmarshal(b, &m); err == nil {
			msgs <- m
		}
	})
	defer conn.CancelSubscriptions()

	// weather/convertible_units
	conn.Handle(pyval.DictOf("id", int64(1), "type", "weather/convertible_units"))
	res := <-msgs
	if res["success"] != true {
		t.Fatalf("convertible_units = %v", res)
	}

	// subscribe_forecast: unknown entity
	conn.Handle(pyval.DictOf("id", int64(2), "type", "weather/subscribe_forecast", "entity_id", "weather.nope", "forecast_type", ForecastHourly))
	res = <-msgs
	if res["success"] != false || res["error"].(map[string]any)["code"] != "invalid_entity_id" {
		t.Fatalf("missing entity = %v", res)
	}

	// subscribe_forecast: unsupported forecast type
	conn.Handle(pyval.DictOf("id", int64(3), "type", "weather/subscribe_forecast", "entity_id", "weather.home", "forecast_type", ForecastDaily))
	res = <-msgs
	if res["success"] != false || res["error"].(map[string]any)["code"] != "forecast_not_supported" {
		t.Fatalf("unsupported type = %v", res)
	}

	// subscribe_forecast: valid subscription receives result + initial event + pushed event
	conn.Handle(pyval.DictOf("id", int64(4), "type", "weather/subscribe_forecast", "entity_id", "weather.home", "forecast_type", ForecastHourly))
	r1, r2 := <-msgs, <-msgs
	if r1["type"] != "result" || r1["success"] != true || r2["type"] != "event" {
		t.Fatalf("subscribe_forecast initial = %v, %v", r1, r2)
	}
	tw.NotifyForecastListeners(context.Background(), ForecastHourly)
	r3 := <-msgs
	if r3["type"] != "event" {
		t.Fatalf("expected pushed forecast event, got %v", r3)
	}
}
