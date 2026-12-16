package thread

import (
	"errors"
	"fmt"

	"github.com/gonzalop/hago/internal/pyval"
	"github.com/gonzalop/hago/internal/schema"
	"github.com/gonzalop/hago/internal/wsapi"
)

func (t *Thread) registerWS(ws *wsapi.API) {
	if ws == nil {
		return
	}

	ws.Register(&wsapi.Command{
		Type:  "thread/add_dataset_tlv",
		Admin: true,
		Async: true,
		Fields: []schema.Field{
			schema.F(schema.Required("source"), schema.String),
			schema.F(schema.Required("tlv"), schema.String),
		},
		Handler: func(c *wsapi.Conn, m *wsapi.Msg) error {
			if err := t.store.Load(); err != nil {
				c.SendError(m.ID, wsapi.ErrUnknownError, err.Error())
				return nil
			}
			res, err := t.store.Add(m.Str("source"), m.Str("tlv"), nil, nil)
			if err != nil {
				if tlvErr, ok := errors.AsType[*TLVError](err); ok {
					c.SendError(m.ID, wsapi.ErrInvalidFormat, tlvErr.Error())
					return nil
				}
				c.SendError(m.ID, wsapi.ErrUnknownError, err.Error())
				return nil
			}
			c.SendResult(m.ID, pyval.DictOf("result", string(res)))
			return nil
		},
	})

	ws.Register(&wsapi.Command{
		Type:  "thread/set_preferred_border_agent",
		Admin: true,
		Async: true,
		Fields: []schema.Field{
			schema.F(schema.Required("dataset_id"), schema.String),
			schema.F(schema.Required("border_agent_id"), schema.Any(schema.String, schema.Literal(nil))),
			schema.F(schema.Required("extended_address"), schema.String),
		},
		Handler: func(c *wsapi.Conn, m *wsapi.Msg) error {
			if err := t.store.Load(); err != nil {
				c.SendError(m.ID, wsapi.ErrUnknownError, err.Error())
				return nil
			}
			var borderAgentID *string
			if s, ok := m.Get("border_agent_id").(string); ok {
				borderAgentID = &s
			}
			if err := t.store.SetPreferredBorderAgent(m.Str("dataset_id"), borderAgentID, m.Str("extended_address")); err != nil {
				if errors.Is(err, ErrDatasetNotFound) {
					c.SendError(m.ID, wsapi.ErrNotFound, "unknown dataset")
					return nil
				}
				c.SendError(m.ID, wsapi.ErrUnknownError, err.Error())
				return nil
			}
			c.SendResult(m.ID, nil)
			return nil
		},
	})

	ws.Register(&wsapi.Command{
		Type:  "thread/set_preferred_dataset",
		Admin: true,
		Async: true,
		Fields: []schema.Field{
			schema.F(schema.Required("dataset_id"), schema.String),
		},
		Handler: func(c *wsapi.Conn, m *wsapi.Msg) error {
			if err := t.store.Load(); err != nil {
				c.SendError(m.ID, wsapi.ErrUnknownError, err.Error())
				return nil
			}
			if err := t.store.SetPreferredDataset(m.Str("dataset_id")); err != nil {
				if errors.Is(err, ErrDatasetNotFound) {
					c.SendError(m.ID, wsapi.ErrNotFound, "unknown dataset")
					return nil
				}
				c.SendError(m.ID, wsapi.ErrUnknownError, err.Error())
				return nil
			}
			c.SendResult(m.ID, nil)
			return nil
		},
	})

	ws.Register(&wsapi.Command{
		Type:  "thread/delete_dataset",
		Admin: true,
		Async: true,
		Fields: []schema.Field{
			schema.F(schema.Required("dataset_id"), schema.String),
		},
		Handler: func(c *wsapi.Conn, m *wsapi.Msg) error {
			if err := t.store.Load(); err != nil {
				c.SendError(m.ID, wsapi.ErrUnknownError, err.Error())
				return nil
			}
			idStr := m.Str("dataset_id")
			if err := t.store.Delete(idStr); err != nil {
				switch {
				case errors.Is(err, ErrDatasetPreferred):
					c.SendError(m.ID, wsapi.ErrNotAllowed, err.Error())
				case errors.Is(err, ErrDatasetNotFound):
					c.SendError(m.ID, wsapi.ErrNotFound, fmt.Sprintf("'%s'", idStr))
				default:
					c.SendError(m.ID, wsapi.ErrUnknownError, err.Error())
				}
				return nil
			}
			c.SendResult(m.ID, nil)
			return nil
		},
	})

	ws.Register(&wsapi.Command{
		Type:  "thread/get_dataset_tlv",
		Admin: true,
		Async: true,
		Fields: []schema.Field{
			schema.F(schema.Required("dataset_id"), schema.String),
		},
		Handler: func(c *wsapi.Conn, m *wsapi.Msg) error {
			if err := t.store.Load(); err != nil {
				c.SendError(m.ID, wsapi.ErrUnknownError, err.Error())
				return nil
			}
			entry, ok := t.store.Get(m.Str("dataset_id"))
			if !ok {
				c.SendError(m.ID, wsapi.ErrNotFound, "unknown dataset")
				return nil
			}
			c.SendResult(m.ID, pyval.DictOf("tlv", entry.TLV))
			return nil
		},
	})

	ws.Register(&wsapi.Command{
		Type:  "thread/list_datasets",
		Admin: true,
		Async: true,
		Handler: func(c *wsapi.Conn, m *wsapi.Msg) error {
			if err := t.store.Load(); err != nil {
				c.SendError(m.ID, wsapi.ErrUnknownError, err.Error())
				return nil
			}
			entries, preferred := t.store.List()
			list := pyval.NewList()
			for _, ds := range entries {
				var ch any
				if p := ds.Dataset.Channel(); p != nil {
					ch = int64(*p)
				}
				isPref := preferred != nil && *preferred == ds.ID
				list.Items = append(list.Items, pyval.DictOf(
					"channel", ch,
					"created", ds.Created.UTC().Format(iso8601UTCFormat),
					"dataset_id", ds.ID,
					"extended_pan_id", ds.Dataset.ExtPanID(),
					"network_name", optStr(ds.Dataset.NetworkName()),
					"pan_id", optStr(ds.Dataset.PanID()),
					"preferred", isPref,
					"preferred_border_agent_id", optStr(ds.PreferredBorderAgentID),
					"preferred_extended_address", optStr(ds.PreferredExtendedAddress),
					"source", ds.Source,
				))
			}
			c.SendResult(m.ID, pyval.DictOf("datasets", list))
			return nil
		},
	})

	ws.Register(&wsapi.Command{
		Type:  "thread/discover_routers",
		Admin: true,
		Async: true,
		Handler: func(c *wsapi.Conn, m *wsapi.Msg) error {
			rd := NewRouterDiscovery(
				t.o.Zeroconf,
				func(key string, data RouterDiscoveryData) {
					c.SendEvent(m.ID, pyval.DictOf(
						"type", "router_discovered",
						"key", key,
						"data", data.pyDict(),
					))
				},
				func(key string) {
					c.SendEvent(m.ID, pyval.DictOf(
						"type", "router_removed",
						"key", key,
					))
				},
			)
			c.Subscribe(m.ID, rd.Stop)
			c.SendResult(m.ID, nil)
			rd.Start()
			return nil
		},
	})
}
