package mobileapp

import (
	"crypto/rand"
	"encoding/hex"

	"github.com/gonzalop/hago/internal/components/devicetracker"
	"github.com/gonzalop/hago/internal/components/person"
	"github.com/gonzalop/hago/internal/configentries"
	"github.com/gonzalop/hago/internal/flow"
	"github.com/gonzalop/hago/internal/pyval"
	"github.com/gonzalop/hago/internal/registry"
)

type mobileAppFlow struct {
	m  *MobileApp
	cf *configentries.ConfigFlow
}

func newConfigFlow(m *MobileApp, cf *configentries.ConfigFlow) flow.Handler {
	return &mobileAppFlow{m: m, cf: cf}
}

func (f *mobileAppFlow) Step(stepID string) flow.StepFunc {
	switch stepID {
	case "user":
		return f.stepUser
	case "registration":
		return f.stepRegistration
	default:
		return nil
	}
}

func (f *mobileAppFlow) stepUser(_ *pyval.Dict) (*flow.Result, error) {
	return f.cf.Abort("install_app", pyval.DictOf(
		"apps_url", "https://www.home-assistant.io/integrations/mobile_app/#apps",
	), nil), nil
}

func (f *mobileAppFlow) stepRegistration(input *pyval.Dict) (*flow.Result, error) {
	if input == nil {
		input = pyval.NewDict()
	}
	data := input.Copy()
	deviceID, ok := data.GetStr(attrDeviceID)
	if ok && pyval.Str(deviceID) != "" {
		appID, _ := data.GetStr(attrAppID)
		uid := pyval.Str(appID) + "-" + pyval.Str(deviceID)
		if _, err := f.cf.SetUniqueID(&uid, false); err != nil {
			return nil, err
		}
		if err := f.cf.AbortIfUniqueIDConfigured(nil, false); err != nil {
			return nil, err
		}
	} else {
		var b [16]byte
		_, _ = rand.Read(b[:])
		b[6] = (b[6] & 0x0f) | 0x40
		b[8] = (b[8] & 0x3f) | 0x80
		_ = data.Set(attrDeviceID, hex.EncodeToString(b[:]))
	}

	devIDVal, _ := data.GetStr(attrDeviceID)
	devNameVal, _ := data.GetStr(attrDeviceName)
	userIDVal, _ := data.GetStr(confUserID)
	devID := pyval.Str(devIDVal)
	devName := pyval.Str(devNameVal)
	userID := pyval.Str(userIDVal)

	if f.m.o.Registries != nil && f.m.o.Registries.Entities != nil {
		ent, err := f.m.o.Registries.Entities.GetOrCreate(devicetracker.Domain, Domain, devID, registry.EntityCreate{
			ObjectIDBase: registry.Set(&devName),
		})
		if err == nil && ent != nil && f.m.o.Persons != nil && userID != "" {
			_ = person.AddUserDeviceTracker(f.m.o.Persons, userID, ent.EntityID)
		}
	}

	return f.cf.CreateEntry(configentries.ConfigEntryOpts{
		Title: devName,
		Data:  data,
	})
}
