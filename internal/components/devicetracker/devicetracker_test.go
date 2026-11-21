package devicetracker

import (
	"testing"

	"github.com/gonzalop/hago/internal/components/platformtest"
	"github.com/gonzalop/hago/internal/pyval"
)

func strs(v any) []string {
	l, ok := v.(*pyval.List)
	if !ok {
		return nil
	}
	out := []string{}
	for _, x := range l.Items {
		out = append(out, pyval.Str(x))
	}
	return out
}

func optBool(v any) *bool {
	if v == nil {
		return nil
	}
	b := pyval.Truthy(v)
	return &b
}

// setCommon sets BaseTrackerEntity's attributes and capability_attributes.
func setCommon(c *common, name string, v any) bool {
	switch name {
	case "source_type":
		c.AttrSourceType = pyval.Str(v)
	case "battery_level":
		c.AttrBatteryLevel = v
	case "capability_attributes":
		c.Attr.CapabilityAttributes, _ = v.(*pyval.Dict)
	default:
		return false
	}
	return true
}

type goldenTracker struct{ TrackerEntity }

func (g *goldenTracker) SetAttr(name string, v any) bool {
	switch name {
	case "latitude":
		g.AttrLatitude = v
	case "longitude":
		g.AttrLongitude = v
	case "location_accuracy":
		g.AttrLocationAccuracy = v
	case "location_name":
		g.AttrLocationName = platformtest.OptStr(v)
	case "in_zones":
		g.AttrInZones = strs(v)
	default:
		return setCommon(&g.common, name, v)
	}
	return true
}

type goldenBaseScanner struct{ BaseScannerEntity }

func (g *goldenBaseScanner) SetAttr(name string, v any) bool {
	if name == "is_connected" {
		g.AttrIsConnected = optBool(v)
		return true
	}
	return setCommon(&g.common, name, v)
}

type goldenScanner struct{ ScannerEntity }

func (g *goldenScanner) SetAttr(name string, v any) bool {
	switch name {
	case "is_connected":
		g.AttrIsConnected = optBool(v)
	case "ip_address":
		g.AttrIPAddress = platformtest.OptStr(v)
	case "mac_address":
		g.AttrMACAddress = platformtest.OptStr(v)
	case "hostname":
		g.AttrHostname = platformtest.OptStr(v)
	default:
		return setCommon(&g.common, name, v)
	}
	return true
}

func TestGolden(t *testing.T) {
	platformtest.ReplayExt(t, Domain, Domain, Setup, func(t *testing.T, spec platformtest.Spec, _ *platformtest.Recorder) platformtest.Settable {
		switch spec.Class {
		case "tracker":
			return &goldenTracker{}
		case "base_scanner":
			return &goldenBaseScanner{}
		case "scanner":
			return &goldenScanner{}
		}
		t.Fatalf("unknown class %q", spec.Class)
		return nil
	}, platformtest.ExtOptions{})
}
