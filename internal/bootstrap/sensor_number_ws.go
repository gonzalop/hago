package bootstrap

import (
	"github.com/gonzalop/hago/internal/components/number"
	"github.com/gonzalop/hago/internal/components/sensor"
	"github.com/gonzalop/hago/internal/entity"
	"github.com/gonzalop/hago/internal/pyval"
	"github.com/gonzalop/hago/internal/schema"
	"github.com/gonzalop/hago/internal/wsapi"
)

func strSliceToList(ss []string) *pyval.List {
	items := make([]any, len(ss))
	for i, s := range ss {
		items[i] = s
	}
	return pyval.NewList(items...)
}

// registerSensorNumberWS registers sensor/* and number/* websocket commands
// when those components are set up. Kept in bootstrap because sensor and number
// are imported by selector -> form -> flow -> auth -> wsapi.
func registerSensorNumberWS(m *entity.Manager, ws *wsapi.API) {
	if ws == nil {
		return
	}
	numeric := sensor.NumericDeviceClasses()
	m.OnComponent(sensor.Domain, func(*entity.Component) {
		ws.Register(&wsapi.Command{
			Type: "sensor/device_class_convertible_units",
			Fields: []schema.Field{
				schema.F(schema.Required("device_class"), schema.Str),
			},
			Handler: func(conn *wsapi.Conn, msg *wsapi.Msg) error {
				dc, _ := msg.Data.GetStr("device_class")
				dcStr, _ := dc.(string)
				conn.SendResult(msg.ID, pyval.DictOf("units", strSliceToList(sensor.ConvertibleUnits(dcStr))))
				return nil
			},
		})
		ws.Register(&wsapi.Command{
			Type: "sensor/numeric_device_classes",
			Handler: func(conn *wsapi.Conn, msg *wsapi.Msg) error {
				conn.SendResult(msg.ID, pyval.DictOf("numeric_device_classes", strSliceToList(numeric)))
				return nil
			},
		})
	})
	m.OnComponent(number.Domain, func(*entity.Component) {
		ws.Register(&wsapi.Command{
			Type: "number/device_class_convertible_units",
			Fields: []schema.Field{
				schema.F(schema.Required("device_class"), schema.Str),
			},
			Handler: func(conn *wsapi.Conn, msg *wsapi.Msg) error {
				dc, _ := msg.Data.GetStr("device_class")
				dcStr, _ := dc.(string)
				conn.SendResult(msg.ID, pyval.DictOf("units", strSliceToList(number.ConvertibleUnits(dcStr))))
				return nil
			},
		})
	})
}
