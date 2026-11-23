package ssdp

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/gonzalop/hago/internal/configentries"
	"github.com/gonzalop/hago/internal/core"
	"github.com/gonzalop/hago/internal/flow"
	"github.com/gonzalop/hago/internal/pyval"
	"github.com/gonzalop/hago/internal/storage"
)

type testSSDPFlow struct {
	cf  *configentries.ConfigFlow
	got chan *pyval.Dict
}

func (f *testSSDPFlow) Step(id string) flow.StepFunc {
	if id == "ssdp" {
		return func(data *pyval.Dict) (*flow.Result, error) {
			f.got <- data
			return f.cf.ShowForm(flow.FormOpts{StepID: "confirm"}), nil
		}
	}
	return nil
}

func TestSSDPNotifyXMLFetchAndByeBye(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`<?xml version="1.0"?>
<root xmlns="urn:schemas-upnp-org:device-1-0">
  <device>
    <deviceType>urn:schemas-upnp-org:device:Basic:1</deviceType>
    <friendlyName>Test Bridge</friendlyName>
    <manufacturer>Acme</manufacturer>
    <modelName>Bridge v2</modelName>
    <UDN>uuid:1234-5678</UDN>
  </device>
</root>`))
	}))
	defer srv.Close()

	clk := core.NewManualClock(time.Date(2026, 6, 15, 12, 0, 0, 0, time.UTC))
	h := core.New(core.Options{ConfigDir: t.TempDir(), Clock: clk, Timers: clk})
	entries := configentries.New(h, configentries.Options{
		Store: storage.Options{AfterFunc: func(time.Duration, func()) func() bool { return func() bool { return true } }},
	})
	if err := entries.Load(); err != nil {
		t.Fatal(err)
	}
	got := make(chan *pyval.Dict, 1)
	entries.Register(&configentries.Integration{
		Domain: "test_bridge",
		Setup:  func(context.Context, *configentries.Entry) error { return nil },
		Flow: &configentries.Flow{
			New: func(cf *configentries.ConfigFlow) flow.Handler { return &testSSDPFlow{cf: cf, got: got} },
		},
	})
	h.Start()
	defer h.Stop(context.Background())

	s := Setup(Options{
		Hass:          h,
		ConfigEntries: entries,
		Offline:       true,
		HTTPClient:    srv.Client(),
		Matchers: map[string][]map[string]string{
			"test_bridge": {{"manufacturer": "Acme"}},
		},
	})

	var changes []Change
	s.scanner.subscribe(func(_ ServiceInfo, ch Change) {
		changes = append(changes, ch)
	})

	notifyAlive := "NOTIFY * HTTP/1.1\r\n" +
		"HOST: 239.255.255.250:1900\r\n" +
		"CACHE-CONTROL: max-age=1800\r\n" +
		"LOCATION: " + srv.URL + "/desc.xml\r\n" +
		"NT: upnp:rootdevice\r\n" +
		"NTS: ssdp:alive\r\n" +
		"SERVER: Linux/1.0 UPnP/1.0 Test/1.0\r\n" +
		"USN: uuid:1234-5678::upnp:rootdevice\r\n\r\n"

	now := time.Now()
	s.scanner.handlePacket([]byte(notifyAlive), now)

	if len(changes) != 1 || changes[0] != Alive {
		t.Fatalf("changes = %v, want [alive]", changes)
	}
	select {
	case d := <-got:
		upnp, _ := d.GetStr("upnp")
		name, _ := upnp.(*pyval.Dict).GetStr("friendlyName")
		if name != "Test Bridge" {
			t.Fatalf("friendlyName = %v, want Test Bridge", name)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for ssdp discovery flow")
	}

	notifyBye := "NOTIFY * HTTP/1.1\r\n" +
		"HOST: 239.255.255.250:1900\r\n" +
		"NT: upnp:rootdevice\r\n" +
		"NTS: ssdp:byebye\r\n" +
		"USN: uuid:1234-5678::upnp:rootdevice\r\n\r\n"
	s.scanner.handlePacket([]byte(notifyBye), now.Add(time.Second))
	if len(changes) != 2 || changes[1] != ByeBye {
		t.Fatalf("changes = %v, want [alive byebye]", changes)
	}
	if len(s.Services()) != 0 {
		t.Fatalf("services not cleared on byebye: %+v", s.Services())
	}
}
