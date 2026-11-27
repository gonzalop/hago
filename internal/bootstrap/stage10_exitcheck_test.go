package bootstrap

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/coder/websocket"
)

type stage10HAEnv struct {
	haCore string
	venv   string
}

func locateStage10HAEnv(t *testing.T) stage10HAEnv {
	t.Helper()
	repo, err := filepath.Abs("../..")
	if err != nil {
		t.Fatal(err)
	}
	haCore := os.Getenv("HA_CORE")
	if haCore == "" {
		haCore = filepath.Join(repo, "scratch/github.com/home-assistant/core")
	}
	venv := os.Getenv("VENV")
	if venv == "" {
		venv = filepath.Join(repo, "scratch/venv")
	}
	py := filepath.Join(venv, "bin/python")
	if _, err := os.Stat(filepath.Join(haCore, "homeassistant/__main__.py")); err != nil {
		t.Skipf("real HA Core checkout not present (%v)", err)
	}
	if _, err := os.Stat(py); err != nil {
		t.Skipf("real HA Core venv not present (%v)", err)
	}
	return stage10HAEnv{haCore: haCore, venv: venv}
}

func writeStage10CustomComponents(t *testing.T, haDir string) {
	t.Helper()
	writeFiles := func(rel string, files map[string]string) {
		dir := filepath.Join(haDir, rel)
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
		for name, body := range files {
			p := filepath.Join(dir, name)
			if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
				t.Fatal(err)
			}
		}
	}

	cloudStrings := `{"config":{"step":{"user":{"title":"Connect ExitCheck Cloud","data":{"url":"Cloud API URL","name":"Name"}}}}}` + "\n"
	writeFiles("custom_components/exitcheck_cloud", map[string]string{
		"manifest.json":        `{"domain":"exitcheck_cloud","name":"ExitCheck Cloud","version":"1.0.0","config_flow":true,"iot_class":"cloud_polling"}` + "\n",
		"strings.json":         cloudStrings,
		"translations/en.json": cloudStrings,
		"services.yaml":        "fetch_snapshot:\n  name: Fetch Snapshot\n  description: Poll the cloud endpoint and return its reading.\n",
		"config_flow.py": `from typing import Any
import probatio
from homeassistant.config_entries import ConfigFlow, ConfigFlowResult
from . import DOMAIN

class ExitCheckCloudFlow(ConfigFlow, domain=DOMAIN):
    VERSION = 1

    async def async_step_user(self, user_input: dict[str, Any] | None = None) -> ConfigFlowResult:
        if user_input is None:
            return self.async_show_form(
                step_id="user",
                data_schema=probatio.Schema({
                    probatio.Required("url"): str,
                    probatio.Optional("name", default="Cloud Hub"): str,
                }),
            )
        return self.async_create_entry(title=user_input.get("name", "Cloud Hub"), data=dict(user_input))
`,
		"__init__.py": `from datetime import timedelta
import json
import logging
import urllib.request
from typing import Any
import probatio
from homeassistant.config_entries import ConfigEntry
from homeassistant.const import Platform
from homeassistant.core import HomeAssistant, ServiceCall, ServiceResponse, SupportsResponse
from homeassistant.helpers.device_registry import DeviceInfo
from homeassistant.helpers.update_coordinator import DataUpdateCoordinator

DOMAIN = "exitcheck_cloud"
PLATFORMS = [Platform.SENSOR, Platform.WEATHER, Platform.SWITCH]
_LOGGER = logging.getLogger(__name__)

def _fetch_json(url: str) -> dict[str, Any]:
    with urllib.request.urlopen(url, timeout=5) as resp:
        return json.loads(resp.read().decode("utf-8"))

class CloudCoordinator(DataUpdateCoordinator[dict[str, Any]]):
    def __init__(self, hass: HomeAssistant, entry: ConfigEntry) -> None:
        super().__init__(hass, _LOGGER, name=entry.title, update_interval=timedelta(seconds=30))
        self.entry = entry
        self.url = entry.data["url"]

    async def _async_update_data(self) -> dict[str, Any]:
        return await self.hass.async_add_executor_job(_fetch_json, self.url)

def cloud_device_info(entry: ConfigEntry) -> DeviceInfo:
    return DeviceInfo(
        identifiers={(DOMAIN, entry.entry_id)},
        name=entry.title,
        manufacturer="ExitCheck Cloud",
        model="Poller v1",
        sw_version="1.0.0",
    )

async def async_setup(hass: HomeAssistant, config: dict[str, Any]) -> bool:
    hass.data.setdefault(DOMAIN, {})

    async def handle_fetch(call: ServiceCall) -> ServiceResponse:
        latest: dict[str, Any] = {}
        for coord in hass.data[DOMAIN].values():
            await coord.async_refresh()
            latest = dict(coord.data or {})
        return latest

    hass.services.async_register(
        DOMAIN, "fetch_snapshot", handle_fetch,
        schema=probatio.Schema({}), supports_response=SupportsResponse.OPTIONAL,
    )
    return True

async def async_setup_entry(hass: HomeAssistant, entry: ConfigEntry) -> bool:
    coord = CloudCoordinator(hass, entry)
    await coord.async_config_entry_first_refresh()
    hass.data.setdefault(DOMAIN, {})[entry.entry_id] = coord
    await hass.config_entries.async_forward_entry_setups(entry, PLATFORMS)
    return True

async def async_unload_entry(hass: HomeAssistant, entry: ConfigEntry) -> bool:
    ok = await hass.config_entries.async_unload_platforms(entry, PLATFORMS)
    if ok:
        hass.data.get(DOMAIN, {}).pop(entry.entry_id, None)
    return ok
`,
		"sensor.py": `from homeassistant.components.sensor import SensorDeviceClass, SensorEntity
from homeassistant.config_entries import ConfigEntry
from homeassistant.const import UnitOfTemperature
from homeassistant.core import HomeAssistant
from homeassistant.helpers.entity_platform import AddConfigEntryEntitiesCallback
from homeassistant.helpers.update_coordinator import CoordinatorEntity
from . import CloudCoordinator, DOMAIN, cloud_device_info

async def async_setup_entry(hass: HomeAssistant, entry: ConfigEntry, async_add_entities: AddConfigEntryEntitiesCallback) -> None:
    coord: CloudCoordinator = hass.data[DOMAIN][entry.entry_id]
    async_add_entities([CloudTempSensor(coord, entry)])

class CloudTempSensor(CoordinatorEntity[CloudCoordinator], SensorEntity):
    _attr_device_class = SensorDeviceClass.TEMPERATURE
    _attr_native_unit_of_measurement = UnitOfTemperature.CELSIUS

    def __init__(self, coord: CloudCoordinator, entry: ConfigEntry) -> None:
        super().__init__(coord)
        self._attr_unique_id = f"{entry.entry_id}_temp"
        self._attr_name = f"{entry.title} Temperature"
        self._attr_device_info = cloud_device_info(entry)

    @property
    def native_value(self) -> float | None:
        return (self.coordinator.data or {}).get("temperature")
`,
		"weather.py": `from homeassistant.components.weather import WeatherEntity
from homeassistant.config_entries import ConfigEntry
from homeassistant.const import UnitOfTemperature
from homeassistant.core import HomeAssistant
from homeassistant.helpers.entity_platform import AddConfigEntryEntitiesCallback
from homeassistant.helpers.update_coordinator import CoordinatorEntity
from . import CloudCoordinator, DOMAIN, cloud_device_info

async def async_setup_entry(hass: HomeAssistant, entry: ConfigEntry, async_add_entities: AddConfigEntryEntitiesCallback) -> None:
    coord: CloudCoordinator = hass.data[DOMAIN][entry.entry_id]
    async_add_entities([CloudWeather(coord, entry)])

class CloudWeather(CoordinatorEntity[CloudCoordinator], WeatherEntity):
    _attr_native_temperature_unit = UnitOfTemperature.CELSIUS

    def __init__(self, coord: CloudCoordinator, entry: ConfigEntry) -> None:
        super().__init__(coord)
        self._attr_unique_id = f"{entry.entry_id}_weather"
        self._attr_name = f"{entry.title} Weather"
        self._attr_device_info = cloud_device_info(entry)

    @property
    def condition(self) -> str | None:
        return (self.coordinator.data or {}).get("condition")

    @property
    def native_temperature(self) -> float | None:
        return (self.coordinator.data or {}).get("temperature")

    @property
    def humidity(self) -> float | None:
        return (self.coordinator.data or {}).get("humidity")
`,
		"switch.py": `from typing import Any
from homeassistant.components.switch import SwitchEntity
from homeassistant.config_entries import ConfigEntry
from homeassistant.core import HomeAssistant
from homeassistant.helpers.entity_platform import AddConfigEntryEntitiesCallback
from . import cloud_device_info

async def async_setup_entry(hass: HomeAssistant, entry: ConfigEntry, async_add_entities: AddConfigEntryEntitiesCallback) -> None:
    async_add_entities([CloudRelaySwitch(entry)])

class CloudRelaySwitch(SwitchEntity):
    _attr_should_poll = False

    def __init__(self, entry: ConfigEntry) -> None:
        self._attr_unique_id = f"{entry.entry_id}_relay"
        self._attr_name = f"{entry.title} Relay"
        self._attr_device_info = cloud_device_info(entry)
        self._attr_is_on = False

    async def async_turn_on(self, **kwargs: Any) -> None:
        self._attr_is_on = True
        self.async_write_ha_state()

    async def async_turn_off(self, **kwargs: Any) -> None:
        self._attr_is_on = False
        self.async_write_ha_state()
`,
	})

	pushStrings := `{"config":{"step":{"user":{"title":"Configure ExitCheck Push","data":{"device_name":"Device Name"}}}},"options":{"step":{"init":{"title":"Push Options","data":{"debounce_ms":"Debounce (ms)"}}}}}` + "\n"
	writeFiles("custom_components/exitcheck_push", map[string]string{
		"manifest.json":        `{"domain":"exitcheck_push","name":"ExitCheck Push","version":"1.0.0","config_flow":true,"iot_class":"local_push"}` + "\n",
		"strings.json":         pushStrings,
		"translations/en.json": pushStrings,
		"services.yaml":        "simulate_push:\n  name: Simulate Push\n  description: Push a counter update and emit an exitcheck_push_event.\n  fields:\n    label:\n      required: false\n      selector:\n        text:\n    count:\n      required: false\n      selector:\n        number:\n          min: 0\n          max: 1000\nping_device:\n  name: Ping Device\n  description: Echo payload with response.\n  fields:\n    echo:\n      required: false\n      selector:\n        text:\n",
		"config_flow.py": `from typing import Any
import probatio
from homeassistant.config_entries import ConfigEntry, ConfigFlow, ConfigFlowResult, OptionsFlow
from homeassistant.core import callback
from . import DOMAIN

class ExitCheckPushFlow(ConfigFlow, domain=DOMAIN):
    VERSION = 1

    @staticmethod
    @callback
    def async_get_options_flow(config_entry: ConfigEntry) -> "ExitCheckPushOptionsFlow":
        return ExitCheckPushOptionsFlow()

    async def async_step_user(self, user_input: dict[str, Any] | None = None) -> ConfigFlowResult:
        if user_input is None:
            return self.async_show_form(
                step_id="user",
                data_schema=probatio.Schema({probatio.Optional("device_name", default="Push Bridge"): str}),
            )
        return self.async_create_entry(title=user_input.get("device_name", "Push Bridge"), data=dict(user_input))

class ExitCheckPushOptionsFlow(OptionsFlow):
    async def async_step_init(self, user_input: dict[str, Any] | None = None) -> ConfigFlowResult:
        if user_input is None:
            cur = self.config_entry.options.get("debounce_ms", 50)
            return self.async_show_form(
                step_id="init",
                data_schema=probatio.Schema({probatio.Optional("debounce_ms", default=cur): int}),
            )
        return self.async_create_entry(title="", data=dict(user_input))
`,
		"__init__.py": `from typing import Any
import probatio
from homeassistant.config_entries import ConfigEntry
from homeassistant.const import Platform
from homeassistant.core import HomeAssistant, ServiceCall, ServiceResponse, SupportsResponse
from homeassistant.helpers import device_registry as dr

DOMAIN = "exitcheck_push"
PLATFORMS = [Platform.LIGHT, Platform.SENSOR]

def push_device_info(entry: ConfigEntry) -> dr.DeviceInfo:
    return dr.DeviceInfo(
        identifiers={(DOMAIN, entry.entry_id)},
        name=entry.title,
        manufacturer="ExitCheck Push",
        model="Local Bridge",
        sw_version="2.0.0",
    )

async def async_setup(hass: HomeAssistant, config: dict[str, Any]) -> bool:
    hass.data.setdefault(DOMAIN, {})

    async def handle_simulate(call: ServiceCall) -> None:
        label = call.data.get("label", "pressed")
        for rec in hass.data[DOMAIN].values():
            sensor = rec.get("sensor")
            if sensor is not None:
                val = call.data.get("count")
                sensor.push_value(int(val) if val is not None else (sensor.native_value or 0) + 1)
            hass.bus.async_fire("exitcheck_push_event", {
                "device_id": rec["device_id"],
                "entity_id": sensor.entity_id if sensor is not None else None,
                "action": label,
            })

    async def handle_ping(call: ServiceCall) -> ServiceResponse:
        return {"pong": call.data.get("echo", "ok"), "source": "real_ha_core"}

    hass.services.async_register(
        DOMAIN, "simulate_push", handle_simulate,
        schema=probatio.Schema({probatio.Optional("label"): str, probatio.Optional("count"): int}),
    )
    hass.services.async_register(
        DOMAIN, "ping_device", handle_ping,
        schema=probatio.Schema({probatio.Optional("echo"): str}),
        supports_response=SupportsResponse.OPTIONAL,
    )
    return True

async def async_setup_entry(hass: HomeAssistant, entry: ConfigEntry) -> bool:
    dev_reg = dr.async_get(hass)
    dev = dev_reg.async_get_or_create(
        config_entry_id=entry.entry_id,
        identifiers={(DOMAIN, entry.entry_id)},
        name=entry.title,
        manufacturer="ExitCheck Push",
        model="Local Bridge",
    )
    hass.data.setdefault(DOMAIN, {})[entry.entry_id] = {"device_id": dev.id}
    await hass.config_entries.async_forward_entry_setups(entry, PLATFORMS)
    return True

async def async_unload_entry(hass: HomeAssistant, entry: ConfigEntry) -> bool:
    ok = await hass.config_entries.async_unload_platforms(entry, PLATFORMS)
    if ok:
        hass.data.get(DOMAIN, {}).pop(entry.entry_id, None)
    return ok
`,
		"light.py": `from typing import Any
from homeassistant.components.light import ATTR_BRIGHTNESS, ColorMode, LightEntity
from homeassistant.config_entries import ConfigEntry
from homeassistant.core import HomeAssistant
from homeassistant.helpers.entity_platform import AddConfigEntryEntitiesCallback
from . import push_device_info

async def async_setup_entry(hass: HomeAssistant, entry: ConfigEntry, async_add_entities: AddConfigEntryEntitiesCallback) -> None:
    async_add_entities([PushLamp(entry)])

class PushLamp(LightEntity):
    _attr_should_poll = False
    _attr_supported_color_modes = {ColorMode.BRIGHTNESS}
    _attr_color_mode = ColorMode.BRIGHTNESS

    def __init__(self, entry: ConfigEntry) -> None:
        self._attr_unique_id = f"{entry.entry_id}_lamp"
        self._attr_name = f"{entry.title} Lamp"
        self._attr_device_info = push_device_info(entry)
        self._attr_is_on = False
        self._attr_brightness = 128

    async def async_turn_on(self, **kwargs: Any) -> None:
        self._attr_is_on = True
        if ATTR_BRIGHTNESS in kwargs:
            self._attr_brightness = kwargs[ATTR_BRIGHTNESS]
        self.async_write_ha_state()

    async def async_turn_off(self, **kwargs: Any) -> None:
        self._attr_is_on = False
        self.async_write_ha_state()
`,
		"sensor.py": `from homeassistant.components.sensor import SensorEntity
from homeassistant.config_entries import ConfigEntry
from homeassistant.core import HomeAssistant
from homeassistant.helpers.entity_platform import AddConfigEntryEntitiesCallback
from . import DOMAIN, push_device_info

async def async_setup_entry(hass: HomeAssistant, entry: ConfigEntry, async_add_entities: AddConfigEntryEntitiesCallback) -> None:
    ent = PushCountSensor(entry)
    hass.data[DOMAIN][entry.entry_id]["sensor"] = ent
    async_add_entities([ent])

class PushCountSensor(SensorEntity):
    _attr_should_poll = False

    def __init__(self, entry: ConfigEntry) -> None:
        self._attr_unique_id = f"{entry.entry_id}_count"
        self._attr_name = f"{entry.title} Push Count"
        self._attr_device_info = push_device_info(entry)
        self._attr_native_value = 0

    def push_value(self, value: int) -> None:
        self._attr_native_value = value
        self.async_write_ha_state()
`,
	})
}

type realHACoreProc struct {
	cmd   *exec.Cmd
	haDir string
	port  int
	base  string
	logs  *syncBuffer
	mu    sync.Mutex
}

func startRealHACore(t *testing.T, env stage10HAEnv, haDir, pycache string, port int) *realHACoreProc {
	t.Helper()
	if port == 0 {
		l, err := net.Listen("tcp4", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		port = l.Addr().(*net.TCPAddr).Port
		_ = l.Close()
	}
	cfgPath := filepath.Join(haDir, "configuration.yaml")
	if _, err := os.Stat(cfgPath); os.IsNotExist(err) {
		sd := filepath.Join(haDir, ".storage")
		if err := os.MkdirAll(sd, 0o755); err != nil {
			t.Fatal(err)
		}
		for _, k := range []string{"auth", "auth_provider.homeassistant", "onboarding"} {
			b, err := os.ReadFile(filepath.Join(pinnedDir, ".storage", k))
			if err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(sd, k), b, 0o600); err != nil {
				t.Fatal(err)
			}
		}
		cfg := fmt.Sprintf("homeassistant:\n  name: Sidecar Core\n  auth_mfa_modules: []\nhttp:\n  server_host: 127.0.0.1\n  server_port: %d\napi:\nauth:\nconfig:\ndevice_automation:\nfrontend:\nlovelace:\nonboarding:\nperson:\nwebsocket_api:\n", port)
		if err := os.WriteFile(cfgPath, []byte(cfg), 0o600); err != nil {
			t.Fatal(err)
		}
	}

	var logs syncBuffer
	cmd := exec.Command(filepath.Join(env.venv, "bin/python"), "-m", "homeassistant", "--config", haDir, "--skip-pip")
	cmd.Dir = env.haCore
	cmd.Env = append(os.Environ(),
		"PYTHONPATH="+env.haCore,
		"PYTHONPYCACHEPREFIX="+pycache,
		"PYTHONHASHSEED=0",
	)
	cmd.Stdout = &logs
	cmd.Stderr = &logs
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}

	proc := &realHACoreProc{
		cmd:   cmd,
		haDir: haDir,
		port:  port,
		base:  fmt.Sprintf("http://127.0.0.1:%d", port),
		logs:  &logs,
	}
	t.Cleanup(func() { proc.stop() })

	deadline := time.Now().Add(45 * time.Second)
	for time.Now().Before(deadline) {
		resp, err := http.Get(proc.base + "/api/onboarding")
		if err == nil {
			_ = resp.Body.Close()
			if resp.StatusCode == http.StatusOK || resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusNotFound {
				return proc
			}
		}
		time.Sleep(150 * time.Millisecond)
	}
	t.Fatalf("real HA Core did not become ready on %s; logs:\n%s", proc.base, logs.String())
	return nil
}

type syncBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (s *syncBuffer) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.buf.Write(p)
}

func (s *syncBuffer) String() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.buf.String()
}

func (p *realHACoreProc) stop() {
	p.mu.Lock()
	cmd := p.cmd
	p.cmd = nil
	p.mu.Unlock()
	if cmd == nil || cmd.Process == nil {
		return
	}
	_ = syscall.Kill(-cmd.Process.Pid, syscall.SIGTERM)
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()
	select {
	case <-done:
	case <-time.After(8 * time.Second):
		_ = syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
		<-done
	}
}

func mintRealHALLAT(t *testing.T, base string) string {
	t.Helper()
	accessTok := wsLogin(t, base, base+"/", "owner", "hago-golden-password")
	ws := dialStage5WS(t, base, accessTok)
	res := ws.call(t, "auth/long_lived_access_token", map[string]any{
		"client_name": "hago-sidecar",
		"lifespan":    365,
	})
	llat, _ := res.(string)
	if llat == "" {
		t.Fatalf("HA long_lived_access_token = %v", res)
	}
	return llat
}

func completeFlowViaHago(t *testing.T, base, token, handler string, data map[string]any) map[string]any {
	t.Helper()
	body, _ := json.Marshal(map[string]any{"handler": handler, "show_advanced_options": true})
	st, step := stage5HTTP(t, "POST", base+"/api/config/config_entries/flow", token, string(body))
	if st != http.StatusOK {
		t.Fatalf("start flow %s = %d %v", handler, st, step)
	}
	flowID, _ := step["flow_id"].(string)
	stepType, _ := step["type"].(string)
	if stepType == "form" {
		subBody, _ := json.Marshal(data)
		st, step = stage5HTTP(t, "POST", base+"/api/config/config_entries/flow/"+flowID, token, string(subBody))
		if st != http.StatusOK {
			t.Fatalf("submit flow %s = %d %v", handler, st, step)
		}
	}
	if step["type"] != "create_entry" {
		t.Fatalf("flow %s result = %v, want create_entry", handler, step)
	}
	return step
}

func setupStage10HagoInstance(t *testing.T) (string, *Instance, string, string, *stage5WS, *syncBuffer) {
	t.Helper()
	yamlCfg := `default_config:
automation: !include automations.yaml
input_boolean:
  native_lamp:
    name: Native Lamp Toggle
  automation_ran:
    name: Automation Ran
template:
  - light:
      - name: Native Hall Lamp
        unique_id: native_hall_lamp_1
        state: "{{ is_state('input_boolean.native_lamp', 'on') }}"
        turn_on:
          action: input_boolean.turn_on
          target:
            entity_id: input_boolean.native_lamp
        turn_off:
          action: input_boolean.turn_off
          target:
            entity_id: input_boolean.native_lamp
`
	dir, port := seedStage9Dir(t, yamlCfg)
	if err := os.WriteFile(filepath.Join(dir, "automations.yaml"), []byte("[]\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	var hagoLogs syncBuffer
	in, err := Start(Options{
		ConfigDir:                   dir,
		Log:                         slog.New(slog.NewTextHandler(&hagoLogs, &slog.HandlerOptions{Level: slog.LevelDebug})),
		HTTP:                        true,
		Recorder:                    true,
		DisableBackupScheduleJitter: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		in.Stop(ctx)
	})
	base := fmt.Sprintf("http://127.0.0.1:%d", port)
	token := wsLogin(t, base, base+"/", "owner", "hago-golden-password")
	ws := dialStage5WS(t, base, token)
	return dir, in, base, token, ws, &hagoLogs
}

func waitStateTimeout(t *testing.T, in *Instance, entityID, want string, timeout time.Duration) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if st := in.Hass.States.Get(entityID); st != nil && st.State == want {
			return
		}
		time.Sleep(25 * time.Millisecond)
	}
	t.Fatalf("%s state = %v, want %q", entityID, in.Hass.States.Get(entityID), want)
}

func waitSidecarReady(t *testing.T, in *Instance) {
	t.Helper()
	deadline := time.Now().Add(20 * time.Second)
	for time.Now().Before(deadline) {
		if in.Sidecar.ActiveRuntime() != nil && len(in.Sidecar.FlowDomains(context.Background(), "")) > 0 {
			return
		}
		time.Sleep(50 * time.Millisecond)
	}
	t.Fatalf("sidecar did not become connected and ready within 20s")
}

// TestStage10ExitCheck boots a real Home Assistant Core process from
// scratch/venv as the sidecar alongside hago, sets up a polled cloud
// integration, a push integration, and built-in random entirely via hago's flow
// API, and verifies automations, mixed service targets, return_response,
// SQLite recorder history, and disconnect/reconnect customization preservation.
func TestStage10ExitCheck(t *testing.T) {
	t.Parallel()
	env := locateStage10HAEnv(t)

	// Simulated cloud HTTP endpoint polled by exitcheck_cloud running in HA Core.
	var cloudTemp atomic.Value
	cloudTemp.Store(21.5)
	cloudSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"temperature": cloudTemp.Load().(float64),
			"humidity":    48,
			"condition":   "sunny",
		})
	}))
	defer cloudSrv.Close()

	haDir := t.TempDir()
	pycache := t.TempDir()
	writeStage10CustomComponents(t, haDir)

	haProc := startRealHACore(t, env, haDir, pycache, 0)
	haPort := haProc.port
	haBase := haProc.base
	llat := mintRealHALLAT(t, haBase)

	hagoDir, in, base, token, ws, hagoLogs := setupStage10HagoInstance(t)

	// 1. Connect hago to the real HA Core sidecar via hago's own config flow API.
	completeFlowViaHago(t, base, token, "sidecar", map[string]any{
		"url":   haBase,
		"token": llat,
	})
	waitSidecarReady(t, in)

	// Verify flow_handlers exposes both native handlers and sidecar integrations.
	resp, err := httpGetJSONList(t, base+"/api/config/config_entries/flow_handlers", token)
	if err != nil {
		t.Fatal(err)
	}
	hasHandlers := map[string]bool{}
	for _, h := range resp {
		hasHandlers[h] = true
	}
	for _, want := range []string{"exitcheck_cloud", "exitcheck_push", "random", "mqtt", "template"} {
		if !hasHandlers[want] {
			t.Fatalf("flow_handlers missing %q (got %v)", want, resp)
		}
	}

	// 2. Configure a polled cloud integration (exitcheck_cloud), a push integration
	// (exitcheck_push), and built-in random entirely via hago's flow REST API.
	cloudEntryRes := completeFlowViaHago(t, base, token, "exitcheck_cloud", map[string]any{
		"url":  cloudSrv.URL + "/status",
		"name": "Cloud Hub",
	})
	pushEntryRes := completeFlowViaHago(t, base, token, "exitcheck_push", map[string]any{
		"device_name": "Push Bridge",
	})

	// Built-in random uses a menu step ("sensor" / "binary_sensor") then form step.
	rSt, rStep := stage5HTTP(t, "POST", base+"/api/config/config_entries/flow", token, `{"handler":"random"}`)
	if rSt != http.StatusOK || rStep["type"] != "menu" {
		t.Fatalf("random step1 = %d %v, want menu", rSt, rStep)
	}
	rFlowID, _ := rStep["flow_id"].(string)
	rSt, rStep = stage5HTTP(t, "POST", base+"/api/config/config_entries/flow/"+rFlowID, token, `{"next_step_id":"sensor"}`)
	if rSt != http.StatusOK || rStep["type"] != "form" {
		t.Fatalf("random step2 = %d %v, want form", rSt, rStep)
	}
	rSt, rStep = stage5HTTP(t, "POST", base+"/api/config/config_entries/flow/"+rFlowID, token, `{"name":"Sidecar Rand","minimum":1,"maximum":10}`)
	if rSt != http.StatusOK || rStep["type"] != "create_entry" {
		t.Fatalf("random step3 = %d %v, want create_entry", rSt, rStep)
	}

	// Wait for mirrored entities across native & non-native domains.
	waitState(t, in, "sensor.cloud_hub_temperature", "21.5")
	waitState(t, in, "weather.cloud_hub_weather", "sunny")
	waitState(t, in, "switch.cloud_hub_relay", "off")
	waitState(t, in, "light.push_bridge_lamp", "off")
	waitState(t, in, "sensor.push_bridge_push_count", "0")
	waitPresence(t, in, "sensor.sidecar_rand", true)

	// Virtual config entries show up in config_entries/get, never persisted locally in hago.
	entriesRaw := ws.call(t, "config_entries/get", nil).([]any)
	foundVirtual := map[string]string{}
	for _, raw := range entriesRaw {
		m, _ := raw.(map[string]any)
		dom, _ := m["domain"].(string)
		eid, _ := m["entry_id"].(string)
		foundVirtual[dom] = eid
	}
	for _, dom := range []string{"exitcheck_cloud", "exitcheck_push", "random"} {
		if foundVirtual[dom] == "" {
			t.Fatalf("config_entries/get missing virtual entry for %q", dom)
		}
	}
	if _, err := pushEntryRes["result"].(map[string]any); !err {
		t.Fatalf("push create_entry missing result: %v", pushEntryRes)
	}
	if _, err := cloudEntryRes["result"].(map[string]any); !err {
		t.Fatalf("cloud create_entry missing result: %v", cloudEntryRes)
	}
	var rawLocalEntries []byte
	deadlineCE := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadlineCE) {
		if rawLocalEntries, err = os.ReadFile(filepath.Join(hagoDir, ".storage/core.config_entries")); err == nil && strings.Contains(string(rawLocalEntries), `"sidecar"`) {
			break
		}
		time.Sleep(50 * time.Millisecond)
	}
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(rawLocalEntries), "exitcheck_cloud") || strings.Contains(string(rawLocalEntries), "exitcheck_push") {
		t.Fatalf("proxied entries must not persist in hago .storage/core.config_entries")
	}

	// Check options flow via hago for virtual sidecar entry.
	optSt, optStep := stage5HTTP(t, "POST", base+"/api/config/config_entries/options/flow", token, fmt.Sprintf(`{"handler":%q}`, foundVirtual["exitcheck_push"]))
	if optSt != http.StatusOK || optStep["type"] != "form" {
		t.Fatalf("options flow start = %d %v", optSt, optStep)
	}
	optID, _ := optStep["flow_id"].(string)
	optSt, optStep = stage5HTTP(t, "POST", base+"/api/config/config_entries/options/flow/"+optID, token, `{"debounce_ms":120}`)
	if optSt != http.StatusOK || optStep["type"] != "create_entry" {
		t.Fatalf("options flow finish = %d %v", optSt, optStep)
	}

	// Check non-native domain in get_config components + manifest/get + translations proxy.
	cfgRes := ws.call(t, "get_config", nil).(map[string]any)
	comps, _ := cfgRes["components"].([]any)
	hasWeather := false
	for _, c := range comps {
		if c == "weather" {
			hasWeather = true
			break
		}
	}
	if !hasWeather {
		t.Fatalf("config/get components missing non-native weather: %v", comps)
	}
	mRes := ws.call(t, "manifest/get", map[string]any{"integration": "exitcheck_cloud"}).(map[string]any)
	if mRes["domain"] != "exitcheck_cloud" {
		t.Fatalf("manifest/get exitcheck_cloud = %v", mRes)
	}
	trRes := ws.call(t, "frontend/get_translations", map[string]any{
		"language":    "en",
		"category":    "config",
		"integration": []string{"exitcheck_cloud"},
	}).(map[string]any)
	if resources, _ := trRes["resources"].(map[string]any); len(resources) == 0 {
		t.Fatalf("frontend/get_translations for sidecar domain empty: %v", trRes)
	}

	// 3. Customize in hago: create area Kitchen, assign both native & sidecar lights + custom name.
	areaRes := ws.call(t, "config/area_registry/create", map[string]any{"name": "Kitchen"}).(map[string]any)
	areaID, _ := areaRes["area_id"].(string)
	for _, eid := range []string{"light.native_hall_lamp", "light.push_bridge_lamp"} {
		ws.call(t, "config/entity_registry/update", map[string]any{
			"entity_id": eid,
			"area_id":   areaID,
		})
	}
	ws.call(t, "config/entity_registry/update", map[string]any{
		"entity_id": "sensor.cloud_hub_temperature",
		"area_id":   areaID,
		"name":      "Kitchen Cloud Temp",
	})

	// 4. Mixed service target call (native + sidecar lights in one area) & return_response calls.
	ws.call(t, "call_service", map[string]any{
		"domain":       "light",
		"service":      "turn_on",
		"target":       map[string]any{"area_id": areaID},
		"service_data": map[string]any{"brightness": 200},
	})
	waitState(t, in, "light.native_hall_lamp", "on")
	waitState(t, in, "light.push_bridge_lamp", "on")

	pingRes := ws.call(t, "call_service", map[string]any{
		"domain":          "exitcheck_push",
		"service":         "ping_device",
		"service_data":    map[string]any{"echo": "stage10-ok"},
		"return_response": true,
	}).(map[string]any)
	if respMap, _ := pingRes["response"].(map[string]any); respMap["pong"] != "stage10-ok" || respMap["source"] != "real_ha_core" {
		t.Fatalf("ping_device return_response = %v", pingRes)
	}

	// Poll updated cloud temperature through real HA Core -> hago.
	cloudTemp.Store(26.25)
	snapRes := ws.call(t, "call_service", map[string]any{
		"domain":          "exitcheck_cloud",
		"service":         "fetch_snapshot",
		"return_response": true,
	}).(map[string]any)
	if respMap, _ := snapRes["response"].(map[string]any); respMap["temperature"] != 26.25 {
		t.Fatalf("fetch_snapshot return_response = %v", snapRes)
	}
	waitState(t, in, "sensor.cloud_hub_temperature", "26.25")

	// 5. Automation triggered by forwarded sidecar event updates native input_boolean.
	autoCfg := `{
		"alias": "Sidecar Push Event Trigger",
		"triggers": [{"trigger": "event", "event_type": "exitcheck_push_event"}],
		"actions": [{"action": "input_boolean.turn_on", "target": {"entity_id": "input_boolean.automation_ran"}}]
	}`
	aSt, aOut := stage5HTTP(t, "POST", base+"/api/config/automation/config/stage10_push_auto", token, autoCfg)
	if aSt != http.StatusOK {
		t.Fatalf("create automation = %d %v", aSt, aOut)
	}
	// Give event trigger listener reconciliation a brief turn to register subscription with HA Core.
	deadlineSub := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadlineSub) {
		ws.call(t, "call_service", map[string]any{
			"domain":       "exitcheck_push",
			"service":      "simulate_push",
			"service_data": map[string]any{"label": "double_tap"},
		})
		if st := in.Hass.States.Get("input_boolean.automation_ran"); st != nil && st.State == "on" {
			break
		}
		time.Sleep(150 * time.Millisecond)
	}
	waitState(t, in, "input_boolean.automation_ran", "on")
	if st := in.Hass.States.Get("sensor.push_bridge_push_count"); st == nil || st.State == "0" {
		t.Fatalf("sensor.push_bridge_push_count did not update on push: %v", st)
	}

	// 6. Verify SQLite recorder recorded state history for both polled & push entities.
	recCtx, recCancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer recCancel()
	if !in.Recorder.Flush(recCtx) {
		t.Fatal("recorder Flush failed")
	}
	hist, err := in.Recorder.StateChangesDuringPeriod(recCtx, time.Now().Add(-time.Hour), time.Time{}, "sensor.cloud_hub_temperature", false, false, 0, false)
	if err != nil {
		t.Fatal(err)
	}
	if len(hist["sensor.cloud_hub_temperature"]) < 2 {
		t.Fatalf("recorded history for sensor.cloud_hub_temperature = %d rows, want >= 2 (21.5 -> 26.25)", len(hist["sensor.cloud_hub_temperature"]))
	}
	lightHist, err := in.Recorder.StateChangesDuringPeriod(recCtx, time.Now().Add(-time.Hour), time.Time{}, "light.push_bridge_lamp", false, false, 0, false)
	if err != nil {
		t.Fatal(err)
	}
	if len(lightHist["light.push_bridge_lamp"]) < 2 {
		t.Fatalf("recorded history for light.push_bridge_lamp = %d rows, want >= 2 (off -> on)", len(lightHist["light.push_bridge_lamp"]))
	}

	// 7. Wait for HA Core's SAVE_DELAY (1s) flush to disk, then kill HA Core
	// sidecar -> entities become unavailable; restart on same port -> reconnects
	// & preserves hago customizations.
	deadlineSave := time.Now().Add(5 * time.Second)
	var ceBeforeStop []byte
	for time.Now().Before(deadlineSave) {
		ceBeforeStop, _ = os.ReadFile(filepath.Join(haDir, ".storage/core.config_entries"))
		if strings.Contains(string(ceBeforeStop), "exitcheck_cloud") {
			break
		}
		time.Sleep(100 * time.Millisecond)
	}
	if !strings.Contains(string(ceBeforeStop), "exitcheck_cloud") {
		t.Fatalf("HA core.config_entries before stop missing exitcheck_cloud:\n%s\nfirst HA logs:\n%s",
			string(ceBeforeStop), haProc.logs.String())
	}
	haProc.stop()
	waitState(t, in, "sensor.cloud_hub_temperature", "unavailable")
	waitState(t, in, "light.push_bridge_lamp", "unavailable")
	waitState(t, in, "weather.cloud_hub_weather", "unavailable")

	// Native entities remain operational while sidecar is down.
	ws.call(t, "call_service", map[string]any{
		"domain":  "light",
		"service": "turn_off",
		"target":  map[string]any{"entity_id": "light.native_hall_lamp"},
	})
	waitState(t, in, "light.native_hall_lamp", "off")

	// Restart real HA Core on the same directory and port.
	cloudTemp.Store(19.0)
	restartedHA := startRealHACore(t, env, haDir, pycache, haPort)
	deadlineRec := time.Now().Add(25 * time.Second)
	for time.Now().Before(deadlineRec) {
		if st := in.Hass.States.Get("sensor.cloud_hub_temperature"); st != nil && st.State == "19" {
			break
		}
		time.Sleep(50 * time.Millisecond)
	}
	if st := in.Hass.States.Get("sensor.cloud_hub_temperature"); st == nil || st.State != "19" {
		ce, _ := os.ReadFile(filepath.Join(haDir, ".storage/core.config_entries"))
		er, _ := os.ReadFile(filepath.Join(haDir, ".storage/core.entity_registry"))
		var sids []string
		for _, s := range in.Hass.States.All() {
			sids = append(sids, s.EntityID+"="+s.State)
		}
		t.Fatalf("after restart sensor.cloud_hub_temperature = %v, want 19\nhago states (%d): %v\nhago logs:\n%s\nha .storage/core.config_entries:\n%s\nha .storage/core.entity_registry:\n%s\nha logs:\n%s",
			st, len(sids), sids, hagoLogs.String(), string(ce), string(er), restartedHA.logs.String())
	}
	waitStateTimeout(t, in, "weather.cloud_hub_weather", "sunny", 10*time.Second)

	ent := in.Registries.Entities.Get("sensor.cloud_hub_temperature")
	if ent == nil || ent.Name == nil || *ent.Name != "Kitchen Cloud Temp" || ent.AreaID == nil || *ent.AreaID != areaID {
		t.Fatalf("hago customizations lost after HA sidecar restart: %+v", ent)
	}
}

func httpGetJSONList(t *testing.T, rawURL, token string) ([]string, error) {
	t.Helper()
	req, err := http.NewRequest("GET", rawURL, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Authorization", "Bearer "+token)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		b, _ := io.ReadAll(resp.Body)
		return nil, fmt.Errorf("GET %s = %d %s", rawURL, resp.StatusCode, b)
	}
	var out []string
	if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
		return nil, err
	}
	return out, nil
}

// TestStage10ExitCheckBrowser drives the real embedded Lovelace and
// Integrations UI in headless Chrome against hago + real HA Core sidecar
// (skipped cleanly if Chrome or scratch HA Core is not present).
func TestStage10ExitCheckBrowser(t *testing.T) {
	t.Parallel()
	chromeBin := findChromeBinary()
	if chromeBin == "" {
		t.Skip("no headless Chrome binary found")
	}
	env := locateStage10HAEnv(t)

	cloudSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{"temperature": 23.0, "humidity": 42, "condition": "cloudy"})
	}))
	defer cloudSrv.Close()

	haDir := t.TempDir()
	pycache := t.TempDir()
	writeStage10CustomComponents(t, haDir)
	haProc := startRealHACore(t, env, haDir, pycache, 0)
	llat := mintRealHALLAT(t, haProc.base)

	_, in, base, token, ws, _ := setupStage10HagoInstance(t)
	completeFlowViaHago(t, base, token, "sidecar", map[string]any{"url": haProc.base, "token": llat})
	waitSidecarReady(t, in)
	completeFlowViaHago(t, base, token, "exitcheck_cloud", map[string]any{"url": cloudSrv.URL + "/status", "name": "Cloud Hub"})
	completeFlowViaHago(t, base, token, "exitcheck_push", map[string]any{"device_name": "Push Bridge"})
	waitState(t, in, "weather.cloud_hub_weather", "cloudy")
	waitState(t, in, "light.push_bridge_lamp", "off")

	ws.call(t, "lovelace/dashboards/create", map[string]any{
		"title":           "Stage 10 Browser",
		"url_path":        "stage10-dash",
		"icon":            "mdi:view-dashboard",
		"require_admin":   false,
		"show_in_sidebar": true,
	})
	ws.call(t, "lovelace/config/save", map[string]any{
		"url_path": "stage10-dash",
		"config": map[string]any{
			"title": "Stage 10 Browser",
			"views": []any{
				map[string]any{
					"title": "Main",
					"cards": []any{
						map[string]any{
							"type":   "weather-forecast",
							"entity": "weather.cloud_hub_weather",
							"name":   "Cloud Weather",
						},
						map[string]any{
							"type":     "entities",
							"entities": []any{"light.native_hall_lamp", "light.push_bridge_lamp", "sensor.cloud_hub_temperature"},
						},
					},
				},
			},
		},
	})

	cdpLn, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	cdpPort := cdpLn.Addr().(*net.TCPAddr).Port
	_ = cdpLn.Close()

	profile := t.TempDir()
	cmd := exec.Command(chromeBin, "--headless=new", "--no-sandbox", "--no-first-run",
		fmt.Sprintf("--remote-debugging-port=%d", cdpPort),
		"--user-data-dir="+profile, "--lang=en-US", "--window-size=1280,900", "about:blank")
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() {
		_ = syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
		_ = cmd.Wait()
	}()

	wsURL := waitStage5ChromeCDP(t, cdpPort)
	ctx := context.Background()
	cdp, _, err := websocket.Dial(ctx, wsURL, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer cdp.CloseNow()
	cdp.SetReadLimit(16 << 20)

	var pageExceptions []string
	nextID := 0
	cdpCall := func(method string, params map[string]any) map[string]any {
		nextID++
		id := nextID
		b, _ := json.Marshal(map[string]any{"id": id, "method": method, "params": params})
		if err := cdp.Write(ctx, websocket.MessageText, b); err != nil {
			t.Fatal(err)
		}
		for {
			_, rb, err := cdp.Read(ctx)
			if err != nil {
				t.Fatal(err)
			}
			var msg map[string]any
			if json.Unmarshal(rb, &msg) != nil {
				continue
			}
			if msg["method"] == "Runtime.exceptionThrown" {
				pageExceptions = append(pageExceptions, string(rb))
			}
			if rid, ok := msg["id"].(float64); ok && int(rid) == id {
				res, _ := msg["result"].(map[string]any)
				return res
			}
		}
	}
	eval := func(expr string) any {
		res := cdpCall("Runtime.evaluate", map[string]any{"expression": expr, "returnByValue": true})
		r, _ := res["result"].(map[string]any)
		return r["value"]
	}

	tokJSON, _ := json.Marshal(map[string]any{
		"access_token": token,
		"token_type":   "Bearer",
		"expires_in":   1800,
		"hassUrl":      base,
		"clientId":     base + "/",
		"expires":      time.Now().UnixMilli() + 1800*1000,
	})
	cdpCall("Page.enable", nil)
	cdpCall("Runtime.enable", nil)
	cdpCall("Page.navigate", map[string]any{"url": base + "/"})
	deadlineOrigin := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadlineOrigin) {
		if orig, _ := eval("location.origin").(string); orig == base {
			break
		}
		time.Sleep(100 * time.Millisecond)
	}
	eval(fmt.Sprintf("localStorage.setItem('hassTokens', %s)", strconv.Quote(string(tokJSON))))
	cdpCall("Page.navigate", map[string]any{"url": base + "/"})
	deadlineHass := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadlineHass) {
		if ok, _ := eval(`Boolean(document.querySelector('home-assistant')?.hass?.states)`).(bool); ok {
			break
		}
		time.Sleep(100 * time.Millisecond)
	}

	hasTagJS := `(function hasTag(root, tag) {
		if (!root) return false;
		if (root.localName === tag) return true;
		if (root.shadowRoot && hasTag(root.shadowRoot, tag)) return true;
		for (const c of (root.children || [])) { if (hasTag(c, tag)) return true; }
		return false;
	})`
	listHuiTagsJS := `(function collect(root, out) {
		if (!root) return out;
		if (root.localName && (root.localName.startsWith('hui-') || root.localName.startsWith('ha-panel-'))) out[root.localName] = true;
		if (root.shadowRoot) collect(root.shadowRoot, out);
		for (const c of (root.children || [])) collect(c, out);
		return out;
	})(document.querySelector('home-assistant'), {})`

	for _, tc := range []struct {
		path string
		tag  string
	}{
		{path: "/stage10-dash/0", tag: "hui-weather-forecast-card"},
		{path: "/config/integrations/integration/exitcheck_push", tag: "ha-config-integrations"},
	} {
		cdpCall("Page.navigate", map[string]any{"url": base + tc.path})
		deadline := time.Now().Add(15 * time.Second)
		loaded := false
		expr := hasTagJS + `(document.querySelector('home-assistant'), ` + strconv.Quote(tc.tag) + `)`
		for time.Now().Before(deadline) {
			if ok, _ := eval(expr).(bool); ok {
				loaded = true
				break
			}
			time.Sleep(150 * time.Millisecond)
		}
		if !loaded {
			tags := eval("JSON.stringify(Object.keys(" + listHuiTagsJS + ").sort())")
			t.Errorf("page %s did not render <%s> (url=%v weather=%v tags=%v)",
				tc.path, tc.tag, eval("location.href"),
				eval("document.querySelector('home-assistant')?.hass?.states?.['weather.cloud_hub_weather']?.state"),
				tags)
		}
		if tc.path == "/stage10-dash/0" {
			eval(`document.querySelector('home-assistant').hass.callService('light', 'turn_on', {entity_id: 'light.push_bridge_lamp'})`)
			waitState(t, in, "light.push_bridge_lamp", "on")
		}
	}
	if len(pageExceptions) > 0 {
		t.Fatalf("unexpected Chrome page exceptions: %v", pageExceptions)
	}
}

// TestStage10LiveSidecar validates hago against an operator-supplied HA Core
// instance when HAGO_SIDECAR_URL and HAGO_SIDECAR_TOKEN are both set.
func TestStage10LiveSidecar(t *testing.T) {
	rawURL := strings.TrimSpace(os.Getenv("HAGO_SIDECAR_URL"))
	tok := strings.TrimSpace(os.Getenv("HAGO_SIDECAR_TOKEN"))
	if rawURL == "" || tok == "" {
		t.Skip("set HAGO_SIDECAR_URL and HAGO_SIDECAR_TOKEN to run live sidecar smoke test")
	}

	_, in, base, hTok, ws, _ := setupStage10HagoInstance(t)
	completeFlowViaHago(t, base, hTok, "sidecar", map[string]any{
		"url":   rawURL,
		"token": tok,
	})
	waitSidecarReady(t, in)

	handlers, err := httpGetJSONList(t, base+"/api/config/config_entries/flow_handlers", hTok)
	if err != nil {
		t.Fatal(err)
	}
	if len(handlers) == 0 {
		t.Fatal("flow_handlers returned 0 entries from live sidecar")
	}
	entries := ws.call(t, "config_entries/get", nil).([]any)
	t.Logf("live sidecar connected: %d mirrored/native states, %d config entries, %d flow handlers",
		len(in.Hass.States.All()), len(entries), len(handlers))
}
