package zwavejs

import (
	"context"
	"fmt"
	"sync"

	"github.com/gonzalop/hago/internal/awesomeversion"
	"github.com/gonzalop/hago/internal/components/update"
	"github.com/gonzalop/hago/internal/components/zwavejs/client"
	"github.com/gonzalop/hago/internal/core"
	"github.com/gonzalop/hago/internal/entity"
)

const apiKeyFirmwareUpdateService = "2e39d98fc56386389fbb35e5a98fa1b44b9fdd8f971460303587cff408430d4cfcde6134"

// zwaveFirmwareUpdateEntity represents a Z-Wave node's OTA firmware update entity.
type zwaveFirmwareUpdateEntity struct {
	update.Entity
	zwaveNodeBase

	mu             sync.Mutex
	latestFirmware *client.FirmwareUpdateInfo
	progressUnsub  func()
	finishedUnsub  func()
	finishedCh     chan *client.FirmwareUpdateResult
}

func isControllerNode(rt *EntryRuntime, node *client.Node) bool {
	return node != nil && rt != nil && rt.driver != nil && node.NodeID == rt.driver.Controller.State.OwnNodeID
}

func nodeSupportsFirmwareUpdate(rt *EntryRuntime, node *client.Node) bool {
	if node == nil {
		return false
	}
	if isControllerNode(rt, node) {
		sdk := rt.driver.Controller.State.SDKVersion
		if sdk == "" {
			return false
		}
		v, minV := awesomeversion.New(sdk), awesomeversion.New("6.50.0")
		gt, err := v.Greater(minV)
		return err == nil && (gt || v.Equal(minV))
	}
	for _, ep := range node.Endpoints {
		for _, cc := range ep.CommandClasses {
			if cc.ID == client.CCFirmwareUpdateMD {
				return true
			}
		}
	}
	return false
}

func newZWaveFirmwareUpdateEntity(rt *EntryRuntime, node *client.Node) *zwaveFirmwareUpdateEntity {
	e := &zwaveFirmwareUpdateEntity{}
	e.initNodeBase(&e.Base, rt, node)
	e.removeOnReinterview = true

	uid := e.baseUniqueID + ".firmware_update"
	e.Attr.UniqueID = &uid
	e.Attr.Name = entity.Str("Firmware")
	e.Attr.EntityCategory = entity.Str("config")
	e.Attr.DeviceClass = entity.Str("firmware")
	sf := update.FeatureInstall | update.FeatureReleaseNotes | update.FeatureProgress
	e.Attr.SupportedFeatures = &sf

	if node.FirmwareVersion != "" {
		v := node.FirmwareVersion
		e.AttrInstalledVersion = &v
		e.AttrLatestVersion = &v
	}
	return e
}

func (e *zwaveFirmwareUpdateEntity) Available() bool { return e.rt.client.Connected() }

func (e *zwaveFirmwareUpdateEntity) AddedToHass(_ context.Context) error {
	e.addedToHass(e)
	return nil
}

func (e *zwaveFirmwareUpdateEntity) WillRemoveFromHass(_ context.Context) error {
	e.unsubFirmwareEvents(false)
	return nil
}

// CheckForUpdates queries the zwave-js-server firmware update service for this node.
func (e *zwaveFirmwareUpdateEntity) CheckForUpdates(ctx context.Context) error {
	updates, err := e.rt.client.GetAvailableFirmwareUpdates(ctx, e.node.NodeID, apiKeyFirmwareUpdateService, true)
	if err != nil {
		return err
	}

	var latest *client.FirmwareUpdateInfo
	for i := range updates {
		u := &updates[i]
		if u.Channel != "" && u.Channel != "stable" {
			continue
		}
		if latest == nil {
			latest = u
			continue
		}
		if newer, err := update.VersionIsNewer(u.Version, latest.Version); err == nil && newer {
			latest = u
		}
	}

	e.mu.Lock()
	if latest != nil && e.node.FirmwareVersion != "" {
		if newer, err := update.VersionIsNewer(latest.Version, e.node.FirmwareVersion); err == nil && newer {
			cp := *latest
			e.latestFirmware = &cp
			v := cp.Version
			e.mu.Unlock()
			e.Mutate(func() { e.AttrLatestVersion = &v })
			entity.WriteState(e)
			return nil
		}
	}
	e.latestFirmware = nil
	e.mu.Unlock()
	var changed bool
	e.Mutate(func() {
		if e.AttrLatestVersion != e.AttrInstalledVersion {
			e.AttrLatestVersion = e.AttrInstalledVersion
			changed = true
		}
	})
	if changed {
		entity.WriteState(e)
	}
	return nil
}

// ReleaseNotes returns the changelog for the pending firmware update, if any.
func (e *zwaveFirmwareUpdateEntity) ReleaseNotes() *string {
	e.mu.Lock()
	fw := e.latestFirmware
	e.mu.Unlock()
	if fw == nil || fw.Changelog == "" {
		return nil
	}
	notes := fw.Changelog
	return &notes
}

func (e *zwaveFirmwareUpdateEntity) onFirmwareProgress(ev client.Event) {
	e.mu.Lock()
	hasFW := e.latestFirmware != nil
	e.mu.Unlock()
	if !hasFW {
		return
	}
	var pct int64
	if prog, ok := ev.Raw["progress"].(map[string]any); ok {
		if p, ok := toFloat64(prog["progress"]); ok {
			pct = int64(p)
		}
	} else if p, ok := toFloat64(ev.Raw["progress"]); ok {
		pct = int64(p)
	}
	t := true
	e.Mutate(func() {
		e.AttrInProgress = entity.Set(&t)
		e.AttrUpdatePercentage = pct
	})
	entity.WriteState(e)
}

func (e *zwaveFirmwareUpdateEntity) onFirmwareFinished(ev client.Event) {
	res := &client.FirmwareUpdateResult{}
	if m, ok := ev.Raw["result"].(map[string]any); ok {
		if s, ok := m["success"].(bool); ok {
			res.Success = s
		}
		if st, ok := toInt(m["status"]); ok {
			res.Status = st
		}
		if msg, ok := m["message"].(string); ok {
			res.Message = msg
		}
	}
	e.mu.Lock()
	if e.finishedCh != nil {
		select {
		case e.finishedCh <- res:
		default:
		}
	}
	e.mu.Unlock()
}

func (e *zwaveFirmwareUpdateEntity) unsubFirmwareEvents(writeState bool) {
	e.mu.Lock()
	if e.progressUnsub != nil {
		e.progressUnsub()
		e.progressUnsub = nil
	}
	if e.finishedUnsub != nil {
		e.finishedUnsub()
		e.finishedUnsub = nil
	}
	if e.finishedCh != nil {
		close(e.finishedCh)
		e.finishedCh = nil
	}
	e.mu.Unlock()
	f := false
	e.Mutate(func() {
		e.AttrInProgress = entity.Set(&f)
		e.AttrUpdatePercentage = nil
	})
	if writeState {
		entity.WriteState(e)
	}
}

func (e *zwaveFirmwareUpdateEntity) Install(ctx context.Context, _ *string, _ bool) error {
	e.mu.Lock()
	fw := e.latestFirmware
	e.mu.Unlock()
	if fw == nil {
		return &core.HomeAssistantError{Msg: "No firmware update available"}
	}
	if isControllerNode(e.rt, e.node) {
		// shortcut: controller OTW firmware install omitted; node OTA install supported
		return &core.HomeAssistantError{Msg: "Controller OTW firmware install is not supported"}
	}

	e.unsubFirmwareEvents(false)
	ch := make(chan *client.FirmwareUpdateResult, 1)

	e.mu.Lock()
	e.finishedCh = ch
	e.progressUnsub = e.node.On("firmware update progress", e.onFirmwareProgress)
	e.finishedUnsub = e.node.On("firmware update finished", e.onFirmwareFinished)
	e.mu.Unlock()
	t := true
	e.Mutate(func() {
		e.AttrInProgress = entity.Set(&t)
		e.AttrUpdatePercentage = nil
	})
	entity.WriteState(e)

	if _, err := e.rt.client.FirmwareUpdateOTA(ctx, e.node.NodeID, *fw); err != nil {
		e.unsubFirmwareEvents(true)
		return &core.HomeAssistantError{Msg: fmt.Sprintf("Firmware update failed: %v", err)}
	}

	var res *client.FirmwareUpdateResult
	select {
	case res = <-ch:
	case <-ctx.Done():
		e.unsubFirmwareEvents(true)
		return ctx.Err()
	}

	if res == nil || !res.Success {
		e.unsubFirmwareEvents(true)
		msg := "Firmware update failed"
		if res != nil && res.Message != "" {
			msg = res.Message
		}
		return &core.HomeAssistantError{Msg: msg}
	}

	e.mu.Lock()
	v := fw.Version
	e.latestFirmware = nil
	e.mu.Unlock()
	e.Mutate(func() {
		e.AttrInstalledVersion = &v
		e.AttrLatestVersion = &v
	})
	e.unsubFirmwareEvents(true)
	return nil
}
