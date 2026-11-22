package entity

import (
	"github.com/gonzalop/hago/internal/core"
	"github.com/gonzalop/hago/internal/registry"
)

func lookupStateOrEntry(h *core.Hass, er *registry.EntityRegistry, entityID string) (*core.State, *registry.EntityEntry, error) {
	if h != nil {
		if st := h.States.Get(entityID); st != nil {
			return st, nil, nil
		}
	}
	if er != nil {
		if e := er.Get(entityID); e != nil {
			return nil, e, nil
		}
	}
	return nil, nil, &core.HomeAssistantError{Msg: "Unknown entity " + entityID}
}

// GetCapability is helpers/entity.get_capability: try the state machine
// then the entity registry.
func GetCapability(h *core.Hass, er *registry.EntityRegistry, entityID, capability string) (any, error) {
	st, e, err := lookupStateOrEntry(h, er, entityID)
	if err != nil {
		return nil, err
	}
	if st != nil {
		v, _ := st.Attributes.GetStr(capability)
		return v, nil
	}
	if e.Capabilities == nil {
		return nil, nil
	}
	v, _ := e.Capabilities.GetStr(capability)
	return v, nil
}

// GetDeviceClass is helpers/entity.get_device_class: try the state
// machine then the entity registry.
func GetDeviceClass(h *core.Hass, er *registry.EntityRegistry, entityID string) (*string, error) {
	st, e, err := lookupStateOrEntry(h, er, entityID)
	if err != nil {
		return nil, err
	}
	if st != nil {
		if v, ok := st.Attributes.GetStr(AttrDeviceClass); ok && v != nil {
			if s, ok := v.(string); ok {
				return &s, nil
			}
		}
		return nil, nil
	}
	if e.DeviceClass != nil && *e.DeviceClass != "" {
		return e.DeviceClass, nil
	}
	return e.OriginalDeviceClass, nil
}

// GetSupportedFeatures is helpers/entity.get_supported_features: try
// the state machine then the entity registry.
func GetSupportedFeatures(h *core.Hass, er *registry.EntityRegistry, entityID string) (int64, error) {
	st, e, err := lookupStateOrEntry(h, er, entityID)
	if err != nil {
		return 0, err
	}
	if st != nil {
		if v, ok := st.Attributes.GetStr(AttrSupportedFeatures); ok && v != nil {
			if n, ok := v.(int64); ok {
				return n, nil
			}
		}
		return 0, nil
	}
	return e.SupportedFeatures, nil
}

// GetUnitOfMeasurement is helpers/entity.get_unit_of_measurement: try
// the state machine then the entity registry.
func GetUnitOfMeasurement(h *core.Hass, er *registry.EntityRegistry, entityID string) (*string, error) {
	st, e, err := lookupStateOrEntry(h, er, entityID)
	if err != nil {
		return nil, err
	}
	if st != nil {
		if v, ok := st.Attributes.GetStr(AttrUnitOfMeasurement); ok && v != nil {
			if s, ok := v.(string); ok {
				return &s, nil
			}
		}
		return nil, nil
	}
	return e.UnitOfMeasurement, nil
}
