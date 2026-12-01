package esphome

import (
	"context"
	"slices"
	"strings"

	"github.com/gonzalop/hago/internal/components/esphome/api/pb"
	"github.com/gonzalop/hago/internal/components/update"
	"github.com/gonzalop/hago/internal/entity"
	"google.golang.org/protobuf/proto"
)

// shortcut: ESPHome dashboard firmware update entity omitted (no dashboard coordinator).

type esphomeUpdate struct {
	update.Entity
	esp *esphomeEntity
}

func newUpdate(esp *ESPHome, rd *RuntimeEntryData, info proto.Message) entity.Entity {
	e := &esphomeUpdate{}
	initEsphomeEntity(e, &e.esp, esp, rd, update.Domain, info)
	return e
}

func (e *esphomeUpdate) applyStaticInfo(msg proto.Message) {
	info := msg.(*pb.ListEntitiesUpdateResponse)
	features := update.FeatureInstall | update.FeatureProgress | update.FeatureReleaseNotes
	e.Attr.SupportedFeatures = &features
	if slices.Contains(update.DeviceClasses, info.DeviceClass) {
		dc := info.DeviceClass
		e.Attr.DeviceClass = entity.Set(&dc)
	} else {
		e.Attr.DeviceClass = entity.Set[*string](nil)
	}
}

func (e *esphomeUpdate) applyState(msg proto.Message, hasState bool) {
	if !hasState {
		e.clearState()
		return
	}
	st := msg.(*pb.UpdateStateResponse)
	if st.MissingState {
		e.clearState()
		return
	}
	e.AttrInstalledVersion = new(st.CurrentVersion)
	e.AttrLatestVersion = new(st.LatestVersion)
	e.AttrInProgress = entity.Set(new(st.InProgress))
	e.AttrReleaseSummary = optNonEmpty(st.ReleaseSummary)
	e.AttrReleaseURL = new(st.ReleaseUrl)
	e.AttrTitle = optNonEmpty(st.Title)
	if st.HasProgress {
		e.AttrUpdatePercentage = int64(st.Progress)
	} else {
		e.AttrUpdatePercentage = nil
	}
}

func (e *esphomeUpdate) clearState() {
	e.AttrInstalledVersion = nil
	e.AttrLatestVersion = nil
	e.AttrInProgress = entity.Set[*bool](nil)
	e.AttrReleaseSummary = nil
	e.AttrReleaseURL = nil
	e.AttrTitle = nil
	e.AttrUpdatePercentage = nil
}

func optNonEmpty(s string) *string {
	if s == "" {
		return nil
	}
	return &s
}

// HasUpdate strips optional "_<build>" suffixes so AwesomeVersion compares the base version.
func (e *esphomeUpdate) HasUpdate() bool {
	installed, latest := e.InstalledVersion(), e.LatestVersion()
	if installed == nil || latest == nil {
		return false
	}
	l, _, _ := strings.Cut(*latest, "_")
	i, _, _ := strings.Cut(*installed, "_")
	newer, err := update.VersionIsNewer(l, i)
	return err != nil || newer
}

func (e *esphomeUpdate) writeOnDeviceUpdate() bool { return false }

func (e *esphomeUpdate) AddedToHass(ctx context.Context) error {
	if err := e.Entity.AddedToHass(ctx); err != nil {
		return err
	}
	e.esp.addedToHass()
	return nil
}

func (e *esphomeUpdate) Update(context.Context) error {
	if !e.esp.rd.isAvailable() {
		return nil
	}
	var key uint32
	e.Mutate(func() {
		key = e.esp.key
	})
	return e.esp.sendCommand(&pb.UpdateCommandRequest{
		Key:      key,
		Command:  pb.UpdateCommand_UPDATE_COMMAND_CHECK,
		DeviceId: e.esp.deviceID,
	})
}

func (e *esphomeUpdate) Install(_ context.Context, _ *string, _ bool) error {
	var key uint32
	e.Mutate(func() {
		key = e.esp.key
	})
	return e.esp.sendCommand(&pb.UpdateCommandRequest{
		Key:      key,
		Command:  pb.UpdateCommand_UPDATE_COMMAND_UPDATE,
		DeviceId: e.esp.deviceID,
	})
}
