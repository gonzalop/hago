package weather

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/gonzalop/hago/internal/core"
	"github.com/gonzalop/hago/internal/entity"
	"github.com/gonzalop/hago/internal/pyval"
	"github.com/gonzalop/hago/internal/schema"
	"github.com/gonzalop/hago/internal/wsapi"
)

// ScanInterval is the default polling interval for weather entities.
const ScanInterval = 30 * time.Second

// Weather is implemented by any entity embedding *weather.Entity.
type Weather interface {
	entity.Entity
	WeatherEntity() *Entity
}

// WeatherEntity returns the embedded *Entity.
func (e *Entity) WeatherEntity() *Entity { return e }

// Setup registers the weather component and its entity services.
func Setup(m *entity.Manager) *entity.Component {
	c := m.NewComponent(Domain, ScanInterval)
	c.RegisterEntityService(ServiceGetForecasts, entity.Service{
		Fields: []schema.Field{
			schema.F(schema.Required("type"), schema.In(ForecastDaily, ForecastHourly, ForecastTwiceDaily)),
		},
		RequiredFeatures: []int64{
			FeatureForecastDaily,
			FeatureForecastHourly,
			FeatureForecastTwiceDaily,
		},
		SupportsResponse: core.ResponseOnly,
		Func: func(ctx context.Context, e entity.Entity, call *core.ServiceCall) (any, error) {
			w, ok := e.(Weather)
			if !ok {
				return nil, entity.ErrNotImplemented
			}
			we := w.WeatherEntity()
			ftVal, _ := call.Data.GetStr("type")
			ft, _ := ftVal.(string)
			flag := forecastTypeToFlag[ft]
			sf := we.SupportedFeatures()
			if sf == nil || (*sf&flag) == 0 {
				return nil, &core.ServiceValidationError{
					TranslationDomain: Domain,
					TranslationKey:    "unsupported_forecast_type",
					Placeholders: map[string]string{
						"entity_id":     e.EntityBase().EntityID(),
						"forecast_type": ft,
					},
				}
			}
			fc, err := we.FetchForecast(ctx, ft)
			if err != nil {
				return nil, err
			}
			res := pyval.NewDict()
			_ = res.Set("forecast", fc)
			return res, nil
		},
	})
	return c
}

// RegisterAPI registers the weather websocket commands when the weather
// component is set up.
func RegisterAPI(m *entity.Manager, ws *wsapi.API) {
	if ws == nil {
		return
	}
	m.OnComponent(Domain, func(c *entity.Component) {
		ws.Register(&wsapi.Command{
			Type: "weather/convertible_units",
			Handler: func(conn *wsapi.Conn, msg *wsapi.Msg) error {
				unitsDict := pyval.NewDict()
				keys := make([]string, 0, len(ValidUnits))
				for k := range ValidUnits {
					keys = append(keys, k)
				}
				slices.Sort(keys)
				for _, k := range keys {
					sorted := slices.Clone(ValidUnits[k])
					slices.SortFunc(sorted, func(a, b string) int {
						return strings.Compare(strings.ToLower(a), strings.ToLower(b))
					})
					items := make([]any, len(sorted))
					for i, u := range sorted {
						items[i] = u
					}
					_ = unitsDict.Set(k, pyval.NewList(items...))
				}
				res := pyval.NewDict()
				_ = res.Set("units", unitsDict)
				conn.SendResult(msg.ID, res)
				return nil
			},
		})

		ws.Register(&wsapi.Command{
			Type:  "weather/subscribe_forecast",
			Async: true,
			Fields: []schema.Field{
				schema.F(schema.Required("entity_id"), entity.ID),
				schema.F(schema.Required("forecast_type"), schema.In(ForecastDaily, ForecastHourly, ForecastTwiceDaily)),
			},
			Handler: func(conn *wsapi.Conn, msg *wsapi.Msg) error {
				eidVal, _ := msg.Data.GetStr("entity_id")
				entityID, _ := eidVal.(string)
				ftVal, _ := msg.Data.GetStr("forecast_type")
				forecastType, _ := ftVal.(string)

				e := c.Entity(entityID)
				if e == nil {
					conn.SendError(msg.ID, "invalid_entity_id", fmt.Sprintf("Weather entity not found: %s", entityID))
					return nil
				}
				w, ok := e.(Weather)
				if !ok {
					conn.SendError(msg.ID, "invalid_entity_id", fmt.Sprintf("Weather entity not found: %s", entityID))
					return nil
				}
				we := w.WeatherEntity()
				flag := forecastTypeToFlag[forecastType]
				sf := we.SupportedFeatures()
				if sf == nil || (*sf&flag) == 0 {
					conn.SendError(msg.ID, "forecast_not_supported", fmt.Sprintf("The weather entity does not support forecast type: %s", forecastType))
					return nil
				}

				sendForecast := func(fc *pyval.List) {
					ev := pyval.NewDict()
					_ = ev.Set("type", forecastType)
					_ = ev.Set("forecast", fc)
					conn.SendEvent(msg.ID, ev)
				}

				unsub := we.SubscribeForecast(forecastType, sendForecast)
				conn.Subscribe(msg.ID, unsub)
				conn.SendResult(msg.ID, nil)

				fc, err := we.FetchForecast(context.Background(), forecastType)
				if err == nil {
					sendForecast(fc)
				}
				return nil
			},
		})
	})
}
