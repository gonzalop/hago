# tools/golden — golden files from real Home Assistant

Runs the pinned Home Assistant Core checkout and writes JSON files that Go
tests replay (overview decision P3). Nothing under `scratch/github.com` is
modified: HA is used through `PYTHONPATH`, bytecode goes to
`scratch/tmp-golden/pycache`, pytest's cache is disabled.

```
tools/golden/run.sh template   # -> testdata/golden/template/*.json
tools/golden/run.sh storage    # -> testdata/golden/storage/pinned/
tools/golden/run.sh all
```

The first run creates `scratch/venv` (`python3.14 -m venv`, then
`pip install -r requirements.txt` from the checkout plus the pinned test
packages; needs network). `storage` additionally installs the pinned
`home-assistant-frontend` wheel. Overrides: `HA_CORE`, `VENV`, `PYTHON`.
Logs: `scratch/tmp-golden/template-pytest.log`, `storage-seed.log`.

Makefile hint (not added to the Makefile on purpose):

```make
golden:
	tools/golden/run.sh all
```

| File | Purpose |
| --- | --- |
| `run.sh` | entry point |
| `hago_golden/plugin.py` | pytest plugin: wraps the template entry points, freezes time, writes the JSON |
| `hago_golden/encode.py` | value encoding (type tags) |
| `template_nofreeze.txt` | tests that must run without the global time freeze |
| `template_skip.txt` | tests whose renders are not recorded |
| `summary.py` | prints the table from `_summary.json` |
| `storage_seed.py` | seeds a throwaway HA instance for `.storage` fixtures |
| `pyre_cases.py` | Python `re` results for `internal/pyre` (`python3 -I tools/golden/pyre_cases.py testdata/golden/pyre/re.json`) |
| `script_cases.py` | `run.sh script`: `testdata/golden/script/schema.json` (cv.SCRIPT_SCHEMA, then `script.async_validate_actions_config`) for `internal/automation/cv` TestSchemaGolden and `internal/automation/script` TestValidateActionsGolden, `runs.json` (Script runs with mock services, frozen time, English exception translations: calls, events, `helpers.script` logs, results, run count and last action per step) for TestRunsGolden, and `conditions.json` (one condition each: cv.CONDITION_SCHEMA plus `condition.async_validate_condition_config`, then `async_from_config` checked after state, clock and variable steps, results or ConditionError text) for `internal/automation/condition` TestConditionsGolden, and `triggers.json` (cv.TRIGGER_SCHEMA plus `trigger.async_validate_trigger_config`, then `async_initialize_triggers` replayed over state, event, clock, location (`hass.config.async_update`), persistent notification, webhook (`webhook.async_handle_webhook` with a local MockRequest) and remove steps, for the classic, sun, zone, geo_location, tag, persistent_notification and webhook platforms: action run variables, log_cb lines and trigger platform logs; the replay keeps its clock 0.5 s ahead after the first advance, as `async_fire_time_changed` fires that window) for `internal/automation/trigger` TestTriggersGolden, and `entity.json` (new-style entity triggers and conditions over a registry fixture: validation, repair issues, trigger calls and condition results after state, clock, registry and remove steps) for TestEntityGolden |
| `script_component_cases.py` | `run.sh script`: `testdata/golden/script/component.json`, the real script integration on a config dir (calls with and without return_response, background calls, clock advances, rewrites plus script.reload, a seeded restore cache), recording after each step the script states, `test_event`/`script_started` events (run_id as a bool), script repair issues and WARNING+ logs, and after the start and each reload the script service descriptions and each entity's raw config; steps settle with 100 loop iterations, as block_till_done would wait for delayed runs; replayed by `internal/components/script` TestGolden |
| `automation_cases.py` | `run.sh automation`: `testdata/golden/automation/component.json`, the real automation and script integrations on a config dir (fired events, set states, service calls, clock advances, rewrites plus automation.reload with and without an id, a seeded restore cache, and the automation and script config editor views driven with a fake admin request), recording after each step the automation and script states, `test_event`/`automation_triggered`/`automation_reloaded` events (run_id as a bool, whether the context is or descends from the step's), both domains' repair issues and WARNING+ logs (the config dir as `<config>`), the editor's status, body and file, and after the start, each reload and each edit each automation's raw config; replayed by `internal/components/automation` TestGolden (editor ids made by uuid4 and HA's untranslated `service_not_found` are normalized) |
| `trace_cases.py` | `run.sh trace`: `testdata/golden/trace/cases.json`, script and automation traces on the real integrations with the clock frozen (fired events, set states, service calls, background calls, clock advances, a seeded `.storage/trace.saved_traces`), the `trace/*` websocket commands through a real admin `ActiveConnection` (list, get, contexts and their errors; breakpoint subscribe/set/clear/list, step, continue and stop), then trace/list of both domains, trace/get of every trace, trace/contexts and, for some cases, the traces saved at stop; run ids and context ids are numbered in order of first appearance; replayed by `internal/components/trace` TestGolden over an in-process `wsapi.LocalConn` |
| `check_config_cases.py` | `hass --script check_config` results for `internal/checkconfig` (recorded by `run.sh config`) |
| `exitcheck.py` | stage 3/5 exit check: check_config, states after start and the config's templates from the pinned HA on a copy of a config dir (the stage 3/5 integrations including scene, script and automation, plus the group and template config entries, time frozen, no pip); `run.sh exitcheck` records the fixture `testdata/exitcheck/config` for `internal/bootstrap` TestExitCheck |
| `exitcheck.sh <dir>` | the same check on any config dir (a copy of a real house): records into `scratch/tmp-golden/exitcheck` and runs TestExitCheck against it; nothing is committed |
| `mqtt_snapshot.sh <out> [...]` | read-only `mosquitto_sub` capture of retained messages into `scratch/` (never committed) for the stage 4 exit check |
| `mqtt_exitcheck.py` | stage 4 exit check: pinned HA on a copy of a config dir against a local mosquitto replaying a snapshot, recording states, MQTT entity/device registries, names and WARNING+ logs; `run.sh mqtt-exitcheck` records `testdata/golden/mqtt_exitcheck/result.json` from the Zigbee2MQTT-style fixture `testdata/mqtt_exitcheck/` |
| `mqtt_exitcheck.sh <dir> <snap>` | stage 4 exit check on any config dir and retained-message snapshot into `scratch/tmp-golden/mqtt-exitcheck` (starts a throwaway podman mosquitto unless `--broker` is given) and runs TestMQTTExitCheck against it; nothing is committed |
| `configentries_cases.py` | config entries: seeded `core.config_entries` (and devices) driven through setup, retries, migration, unload, reload, removal, disabling, updates and forwarded platforms with two mock integrations; each step records the entries as the API sends them, changes, hooks, registries, states and logs, and the stored file; `run.sh configentries`, replayed by `internal/configentries` TestGolden |
| `flow_cases.py` | config, options and subentry flows: two mock integrations (forms with errors, menu, external and progress steps, unique ids, single instance, ignore, reauth with its issue, reconfigure, options with reload, subentries), plus the real group integration's helper flows for binary_sensor, button, cover, light, sensor and switch groups (menu, forms, options, `group/start_preview` events, hidden members, member states, forwarded service calls, sensor issues) and the template integration's helper flows for its eight platforms (`template/start_preview` events with listeners and errors, entities from the entries, options), driven through the flow views and websocket commands with `config_entries/flow/subscribe` open; each step records the reply, flows in progress, entries, reauth issues, flow events and subscription events, ids as `{idN}`; `run.sh flow`, replayed by `internal/bootstrap` TestFlowGolden |
| `mqtt_cases.py` | MQTT discovery and the entity platforms (alarm_control_panel, binary_sensor, button, camera, climate, cover, date, datetime, device_tracker, event, fan, humidifier, image, lawn_mower, light, lock, notify, number, scene, select, sensor, siren, switch, text, time, update, vacuum, valve, water_heater): the real mqtt integration on a config dir with mqtt: YAML items and a seeded entry, the client patched (connected without a broker, broker subscriptions not sent, publishes recorded), English translations installed; each step fires a message, removes an entity or a device, drops or restores the connection, rewrites configuration.yaml or calls mqtt.reload or fetches a camera/image entity image (`async_get_image`) or attaches/removes an mqtt trigger (`async_initialize_triggers`; the step records its run variables and log_cb lines), and records the states (camera/image access tokens as `{token}`), the mqtt entity and device registry entries, published messages, mqtt issues and the mqtt logs at INFO and above (a logged exception without its traceback); `run.sh mqtt`, replayed by `internal/bootstrap` TestMQTTGolden on a fake broker |
| `esphome_cases.py` | `run.sh esphome`: `testdata/golden/esphome/cases.json`, ESPHome config & options flows (user, connection error, Noise PSK, legacy password, zeroconf + IP update abort, reauth, reconfigure, name conflict overwrite, options) and entity/device/service parity across all 21 upstream platforms (incl. sub-devices VIA/CHILD, user service, device→HA event, HA state subscription, camera image, unexpected disconnect & deep-sleep expected disconnect), replayed by `internal/bootstrap` TestESPHomeGolden against live TCP ESPHome fake nodes |
| `zwave_js_discovery_cases.py` | `run.sh zwave_js_discovery`: `testdata/golden/zwave_js/discovery.json`, Z-Wave JS value → entity discovery and endpoint-device placement across 16 curated upstream node dump fixtures (838 discoveries), replayed by `internal/components/zwavejs` TestDiscoveryGolden |
| `zwave_js_cases.py` | `run.sh zwave_js`: `testdata/golden/zwave_js/cases.json`, Z-Wave JS config flows (user manual URL + errors + duplicate, zeroconf confirm, reconfigure different_device + success) and full device/entity registry, initial state, attribute and service-command parity across 9 curated fixtures covering all 15 platforms (`binary_sensor`, `button`, `climate`, `cover`, `event`, `fan`, `humidifier`, `light`, `lock`, `number`, `select`, `sensor`, `siren`, `switch`, `update`), replayed by `internal/bootstrap` TestGoldenZWaveJS |
| `mobile_app_cases.py` | `run.sh mobile_app`: `testdata/golden/mobile_app/cases.json`, `mobile_app` HTTP registration (cleartext & encrypted, validation/auth errors, re-registration preserving user entity/device customizations), NaCl `SecretBox` webhook commands (`get_config`, `get_zones`, `update_registration`, `enable_encryption`, `update_location`, `register_sensor`, `update_sensor_states`, `fire_event`, `scan_tag`, `call_service`, `render_template`), `device_automation/action/list`, and `mobile_app/push_notification_channel` + `confirm` with `notify` service & entity delivery; replayed by `internal/bootstrap` TestMobileAppGolden |
| `backup_cases.py` | `run.sh backup`: `testdata/golden/backup/{cases.json,ha_plain.tar,ha_encrypted.tar}`, `backup` WS commands (`agents/info`, `config/info`, `subscribe_events`, `generate`, `generate_with_automatic_settings`, `info`, `details`, `can_decrypt_on_download`, `config/update` + retention, `delete`, `restore`), HTTP `/api/backup/download` & `/api/backup/upload`, `/api/onboarding/backup/info` (fresh vs post-onboarding), and offline HA-archive decryption/restore; replayed by `internal/bootstrap` TestBackupGolden. `backup_cases.py interop-create` / `interop-restore` drive live two-way SecureTar (plain, v2, v3) and `backup_restore` interop for `run.sh backup-interop` (`HAGO_BACKUP_INTEROP=1`, `internal/bootstrap` TestBackupInterop) |
| `selector_cases.py` | helpers/selector: HA's `tests/helpers/test_selector.py` parametrizations for the ported selector types, replayed without pytest (`_test_selector` replaced by a recorder): config → normalized/serialized or error, each selection → output or error; `run.sh schema`, replayed by `internal/selector` TestGolden |
| `form_cases.py` | config flow forms: schemas with the constructs the group, template and MQTT flows build, serialized as the flow views send them (`to_field_list` + `cv.custom_serializer`), with suggested values, and user inputs → output or `schema_errors`; `run.sh schema`, replayed by `internal/form` TestGolden |
| `awesomeversion_cases.py` | AwesomeVersion results for `internal/awesomeversion` (`scratch/venv/bin/python -I tools/golden/awesomeversion_cases.py testdata/golden/awesomeversion/cases.json`; needs the venv's awesomeversion) |
| `device_automation_cases.py` | `run.sh device_automation`: `testdata/golden/device_automation/cases.json`, `device_automation/*` WS commands (`list` and `capabilities` for triggers/conditions/actions), trigger/condition/action validation, trigger fires over state/clock steps, condition checks and device action service calls over the 18 entity-based domains plus missing/unknown errors; replayed by `internal/components/deviceautomation` TestDeviceAutomationGolden over `wsapi.LocalConn` |
| `scene_cases.py` | `run.sh scene`: `testdata/golden/scene/cases.json`, the real `scene` integration (`homeassistant` platform YAML scenes, restore, `scene.turn_on`/`reload`/`apply`/`create`/`delete`, `EditSceneConfigView` on `scenes.yaml`, `reproduce_state` across 22 domains with mock target services), recording scene states, service calls, `scene_reloaded`/`test_event` events, WARNING+ logs and editor responses/files; replayed by `internal/components/scene` TestIntegrationGolden |
| `blueprint_cases.py` | `run.sh blueprint`: `testdata/golden/blueprint/cases.json`, blueprint models/schemas (`!input` extraction & substitution, `visible` field conditions & defaults, `min_version`), `blueprint/*` WS commands (with mocked HTTP for `blueprint/import`), and the real `automation`, `script` and `template` integrations using blueprints (traces, reload, save override, delete in-use, editor views, invalid/missing blueprint issues & logs); replayed by `internal/components/blueprint` TestGolden |
| `prometheus_cases.py` | `run.sh prometheus`: `testdata/golden/prometheus/cases.json`, the real `prometheus` integration across all 21 entity domains, unit conversions (°F→°C, km→m), metric sanitization, `namespace`/`filter`/`default_metric`/`override_metric`/`component_config*`, friendly_name/unavailable transitions, and floor/area/device/entity registry updates; replayed by `internal/components/prometheus` TestPrometheusGolden |
| `calendar_cases.py` | `run.sh calendar`: `testdata/golden/calendar/cases.json`, real `calendar` + `local_calendar` entity states/attributes, `create_event`/`get_events` services & validation errors, RFC 5545 `RRULE` expansion (`DAILY`/`WEEKLY`/`MONTHLY`), single-instance and `THIS_AND_FUTURE` edit/delete, and `.ics` import (`DURATION`, `EXDATE`, `RECURRENCE-ID`, `STATUS`, line folding/escaping, API event format); replayed by `internal/components/localcalendar` TestCalendarGolden |
| `energy_helpers_cases.py` | `run.sh energy_helpers`: `testdata/golden/energy_helpers/cases.json`, real `integration` (trapezoidal/left/right Riemann sum, unit cancellation, unavailable/recovery), `derivative` (energy→power with time window, `total_increasing` reset drop, generic unit/min), and `utility_meter` (daily/monthly/cron cycles, offset, multi-tariff `select` switching, `calibrate`/`reset` services, `delta_values`, `net_consumption`, `periodically_resetting`, `always_available`); replayed by `internal/bootstrap` TestEnergyHelpersGolden |
| `sensor_helpers_cases.py` | `run.sh sensor_helpers`: `testdata/golden/sensor_helpers/cases.json`, real `min_max` (all 7 types, device_class inheritance, unavailable, unit mismatch), `threshold` (lower/upper/range with hysteresis), `trend` (linear regression gradient, sample_duration, invert, attribute tracking), `filter` (outlier, lowpass, range, time_simple_moving_average, throttle, time_throttle, unit reset), and `tod` (fixed times, midnight wrap, sunrise/sunset with offsets); replayed by `internal/bootstrap` TestSensorHelpersGolden |
| `virtual_device_helpers_cases.py` | `run.sh virtual_device_helpers`: `testdata/golden/virtual_device_helpers/cases.json`, real `switch_as_x` (light, fan, siren, cover/lock/valve normal & inverted), `generic_thermostat` (heat with tolerances & presets, AC mode), and `generic_hygrostat` (humidifier with tolerances & away_fixed, dehumidifier); replayed by `internal/bootstrap` TestVirtualDeviceHelpersGolden |
| `scripting_helpers_cases.py` | `run.sh scripting_helpers`: `testdata/golden/scripting_helpers/cases.json`, real `rest_command` (templated GET/POST/headers/payload, basic auth, non-2xx, optional response) and `command_line` (sensor with JSON attributes & template args & availability, binary_sensor, switch optimistic & state-command, cover open/stop/close, notify stdin); replayed by `internal/bootstrap` TestScriptingHelpersGolden |
| `recorder_cases.py` | `run.sh recorder [mariadb url]`: the real recorder (`async_setup_component`) starting and stopping on a fresh database per scenario (fresh, reopen, unclean shutdown, stale clean-shutdown check, newer schema, a schema stamped older, and on SQLite a corrupt and an empty file), recording the schema as the server reports it (`sqlite_master` and persistent PRAGMAs, or `SHOW CREATE TABLE`), the bookkeeping rows (`schema_changes`, `statistics_runs`, `recorder_runs`, `migration_changes`; datetimes as shapes), the database files, recorder/setup WARNING+ logs and notifications into `testdata/golden/recorder/{sqlite,mariadb}.json`, and the CREATE statements executed into `internal/recorder/schema_{sqlite,mysql}.sql`; replayed by `internal/recorder` TestGoldenSQLite / TestGoldenMariaDB. The MariaDB part needs a throwaway server, e.g. `podman run -d --rm --name hago-mariadb -p 127.0.0.1:3307:3306 -e MARIADB_ROOT_PASSWORD=golden docker.io/library/mariadb:11.4` and the url `mysql://root:golden@127.0.0.1:3307`; it installs `pymysql` into the venv. `recorder_cases.py open` starts HA once on an existing database for `run.sh recorder-interop [mariadb url]` (internal/recorder TestInterop: hago and HA take turns on one database, both starting first, each recording a state and an event whose shared rows the other reuses; with a url also TestGoldenMariaDB and TestGoldenWriterMariaDB) |
| `recorder_writer_cases.py` | `run.sh recorder [mariadb url]`: scripted operations (states set with fixed times, contexts and unrecorded attributes, removals, events fired, commits, restarts with a new config, entity renames, `recorder.purge`/`purge_entities`/`disable`/`enable` calls with their errors, the nightly tasks; purge cases use times relative to the recording) run through the real recorder per case and config (filters, `exclude.event_types`, `commit_interval: 0`); the rows they caused in events, event_types, event_data, states, states_meta and state_attributes (by context, ids renumbered per table), which of the operations' entity ids and event types are left in states_meta/event_types, and the recorder's WARNING+ logs into `testdata/golden/recorder/writer_{sqlite,mariadb}.json`; replayed by `internal/recorder` TestGoldenWriterSQLite / TestGoldenWriterMariaDB |
| `history_cases.py` | `run.sh recorder [mariadb url]`: states set through the real recorder at times relative to the recording, then `history/history_during_period` and `history/stream` (ended, live with the coalesced state changes, `unsubscribe_events`) through a real ActiveConnection of an admin user, `GET /api/history/period[/<datetime>]` through `HistoryPeriodView` (status and body), and `state_changes_during_period` / `get_last_state_changes`; minimal response, significant changes only, no attributes, start time states, naive times in the instance time zone and the error answers, into `testdata/golden/recorder/history_{sqlite,mariadb}.json`; replayed by `internal/components/history` TestGoldenSQLite / TestGoldenMariaDB |
| `logbook_cases.py` | `run.sh recorder [mariadb url]`: states set and events fired (each with a named, reused context) through the real recorder at times relative to the recording, with automation, script and homeassistant describing their events, then `logbook/get_events`, `logbook/get_action_calls` and `logbook/event_stream` (ended, over 25 hours, live with origin-event attribution, `unsubscribe_events`) through a real ActiveConnection of an admin user, `GET /api/logbook[/<datetime>]` through `LogbookView`, the recorder and logbook include/exclude filters, and the events `logbook.log` fires, into `testdata/golden/recorder/logbook_{sqlite,mariadb}.json`; replayed by `internal/components/logbook` TestGoldenSQLite / TestGoldenMariaDB |
| `statistics_cases.py` | `run.sh statistics [mariadb url]` (also run by `run.sh recorder`): sensor states set at times relative to a base hour through the real recorder with the sensor recorder platform, `StatisticsTask` per 5-minute period and `CompileMissingStatisticsTask` (the periodic compile stopped), then `statistics_during_period` (every period, units, `change`), `get_last[_short_term]_statistics`, `get_latest_short_term_statistics_with_session`, `get_metadata`, the statistics tables, the events fired and the recorder and sensor.recorder log lines, into `testdata/golden/recorder/statistics_{sqlite,mariadb}.json`; replayed by `internal/components/sensor` TestGoldenStatisticsSQLite / TestGoldenStatisticsMariaDB. Its `WS_CASES` compile the same states (and two days of missing periods), then run the recorder's websocket commands through a real ActiveConnection of an admin (`recorder/info`, `list_statistic_ids`, `get_statistics_metadata`, `statistics_during_period`, `statistic_during_period` with fixed, calendar and rolling periods, `validate_statistics`, `update_statistics_issues`, `adjust_sum_statistics`, `change_statistics_unit`, `update_statistics_metadata`, `import_statistics`, `clear_statistics`, with their errors), dumping the tables and the sensor's repairs issues, into `statistics_ws_{sqlite,mariadb}.json`; replayed by `internal/recorder/recorderws` TestGoldenStatisticsWSSQLite / TestGoldenStatisticsWSMariaDB. Its `ENERGY_CASES` (`run.sh energy [mariadb url]` records only these; `HAGO_STATS_ONLY` picks the goldens) set the energy integration up too: the sources' statistics, then the energy websocket commands (`get_prefs`, `save_prefs` with valid and invalid preferences, `info`, `validate`, `solar_forecast`, `fossil_energy_consumption` by hour, day and month), the cost and power sensors' states as their sources change and the energy platform's entity registry entries, into `energy_{sqlite,mariadb}.json`; replayed by `internal/components/energy` TestGoldenEnergySQLite / TestGoldenEnergyMariaDB (all three through `internal/recorder/statstest`) |
| `unrecorded_cases.py` | `run.sh recorder`: the combined unrecorded attributes of the pinned release's entity classes, per domain base class and per `<integration>.<entity domain>`, into `testdata/golden/recorder/unrecorded.json`; checked against the Go entities' `UnrecordedAttributes` by `internal/components/platforms` TestUnrecordedAttributes |

## Template goldens

### How they are produced

HA's own tests in `tests/helpers/template/` run unmodified under pytest with
`-p hago_golden.plugin`. The plugin wraps

- `Template.async_render` and `Template.render` (op `render`),
- `Template.async_render_to_info` (op `render_to_info`),
- `Template.async_render_with_possible_json_value` (op `render_with_possible_json_value`),
- `Template.ensure_valid` (op `ensure_valid`, compile only),

and records every **outermost** call (a render made from inside another
recorded call is not recorded separately). The test helper `render()` goes
through `async_render`. `render_complex` shows up as its individual renders.

To make the output identical on every run the plugin also:

- freezes time for the whole test (fixtures included) at
  `2026-06-15T12:34:56.789012+00:00` with freezegun; tests that freeze or
  move time themselves override this, and each case records the `now` it saw;
- replaces ULID generation with a counter (reset per test) and seeds `random`
  with 0 per test, so context ids, config-entry ids, device ids and registry
  ids are stable but do **not** look like real ones;
- runs with `PYTHONHASHSEED=0`.

Renders from tests that fail or are skipped are dropped.

### Files

`testdata/golden/template/<name>.json`, one per test module:
`test_init.py` -> `init.json`, `extensions/test_math.py` -> `extensions_math.json`.
`_summary.json` holds per-file counts, the tests that did not pass, the tests
skipped by the harness and the tests that passed without rendering anything.

```jsonc
{
  "schema_version": 1,
  "ha_version": "2026.12.0.dev0",
  "source": "tests/helpers/template/extensions/test_math.py",
  "fixtures": { "f1": { /* Fixture */ }, "f2": { } },
  "cases": [ { /* Case */ } ]      // pytest collection order, then call order
}
```

**JSON object key order is significant** wherever an object stands for a
Python dict (variables, state attributes, dict results): Python dicts keep
insertion order and print in it. Decode those with an order-preserving
decoder (`json.Decoder.Token`), not into a Go `map`.

### Case

| Key | Type | Meaning |
| --- | --- | --- |
| `id` | string | `<test>#<n>`, n counts recorded calls in that test from 1. Unique per file. |
| `test` | string | pytest node name without the file part, e.g. `test_logarithm` or `test_isnumber[1-True]`. |
| `op` | string | `render`, `render_to_info`, `render_with_possible_json_value`, `ensure_valid`. |
| `template` | string | Template source **after** `str.strip()` (HA strips on construction). |
| `is_static` | bool | HA's `Template.is_static`: source contains none of `{%`, `{{`, `{#`. Static templates are never compiled. |
| `variables` | Value object or null | Variables passed to the render (kwargs merged with the `variables` argument, the argument wins). Captured before rendering. `{}` and `null` are equivalent. |
| `args` | object | `render`/`render_to_info`: `parse_result`, `limited`, `strict`, `log_fn` (bool: a custom log function was passed). `render_with_possible_json_value`: `parse_result`. `ensure_valid`: `limited`, `strict`. |
| `fixture` | string | Key into the file's `fixtures`. |
| `value` | Value | `render_with_possible_json_value` only: the payload. |
| `error_value` | Value | same op; present only if the caller passed one. |
| `value_json` | Value | same op; present only if the caller pre-parsed the JSON (`{"$t":"sentinel","name":"Undefined"}` means "known not to be JSON"). |
| `render_info` | object | `render_to_info` only, see below. |
| `logs` | array | Optional. Records at WARNING or above emitted on `homeassistant.helpers.template*` during the call, plus calls to a custom `log_fn` (logger `log_fn`): `{level, logger, message}`. |
| `hints` | array of string | Optional. Reasons a replay may be unable to reproduce the case, see below. |
| `outcome` | object | See below. |

`outcome` is exactly one of:

```jsonc
{ "result": <Value>, "result_type": "int", "rendered": "5" }
{ "error": { "class": "TemplateError", "module": "homeassistant.exceptions",
             "message": "UndefinedError: 'x' is undefined",
             "cause": { "class": "UndefinedError", "module": "jinja2.exceptions", "message": "'x' is undefined" } } }
{ "valid": true }                       // ensure_valid only
```

- `result` is what HA returned, typed. `result_type` is the Python type name:
  `str`, `int`, `float`, `bool`, `NoneType`, `list`, `dict`, `tuple`, `set`
  (`bytes` appears for `render_with_possible_json_value` returning its input).
- `rendered` is the string Jinja produced after `strip()`, i.e. the input of
  HA's result parser. Present whenever a string was produced. With
  `parse_result: false` it equals `result`. A Go engine can assert on
  `rendered` first and on `result` once result parsing exists.
- `error.cause` follows Python's `__cause__` chain (at most 4 deep).
  `TemplateError.message` is always `"<CauseClass>: <cause message>"`.
- For `render_to_info` the error is the exception stored on the RenderInfo;
  the call itself did not raise.
- For `render_with_possible_json_value` template errors do not raise: the
  result is `error_value` if given, else `value` unchanged, and an entry in
  `logs`.

`render_info`:

| Key | Type |
| --- | --- |
| `entities`, `domains`, `domains_lifecycle` | sorted arrays of strings |
| `all_states`, `all_states_lifecycle`, `has_time`, `is_static` | bool |
| `rate_limit` | null, or a float Value in seconds (HA: `timedelta`/float) |

`hints` values:

| Hint | Meaning |
| --- | --- |
| `random` | Template uses `random`/`shuffle`; the result depends on Python's Mersenne Twister seeded with 0 (or on a mock). |
| `mock:is_safe_callable` | Test disabled the sandbox's callable check (`is_safe_callable` always true). Results are otherwise real. |
| `mock:translations` | Test replaced the translation cache; translated strings come from the mock. |
| `mock:random.choice`, `mock:json_loads`, `mock:compile` | That function was a `unittest.mock` object during the call. |
| `opaque_values` | Some value could not be represented (tag `object`). |
| `unfrozen_time` | Test is listed in `template_nofreeze.txt`; `now` is null and state timestamps are null. |

### Fixture

Everything the template could observe through `hass` at the moment of the
call. Identical fixtures within a file are shared.

```jsonc
{
  "now": "2026-06-15T12:34:56.789012+00:00",  // dt_util.utcnow(); null if time_frozen is false
  "time_frozen": true,
  "default_time_zone": "US/Pacific",          // dt_util default zone = what now()/as_local use
  "hass": true,                               // false: Template was built with hass=None; no keys below
  "config": {
    "time_zone": "US/Pacific", "latitude": <Value>, "longitude": <Value>,
    "elevation": <Value>, "radius": <Value>, "location_name": "test home",
    "language": "en", "country": null, "currency": "EUR",
    "internal_url": null, "external_url": null,
    "legacy_templates": false,
    "unit_system_name": "metric",
    "unit_system": { "length": "km", "temperature": "°C", ... },
    "components": ["group", "sensor", ...]    // sorted hass.config.components
  },
  "states": [                                 // whole state machine, in hass.states (insertion) order
    { "entity_id": "sensor.x", "state": "12",
      "attributes": <Value object>,
      "last_changed": "<ISO 8601 UTC>", "last_reported": "...", "last_updated": "...",
      "context": { "id": "...", "parent_id": null, "user_id": null } }
  ],
  "registries": {                             // only non-empty ones are present
    "area": {...}, "category": {...}, "device": {...}, "entity": {...},
    "floor": {...}, "issue": {...}, "label": {...},
    "config_entries": [ {...} ]
  },
  "entity_sources": { "light.x": "hue", ... }  // entity_id -> domain, when any
  "custom_templates": { "test.jinja": "..." },  // HassLoader sources, when any
}
```

Each registry is the `data` member of the corresponding `.storage` file
exactly as HA would save it at that moment (`core.area_registry`,
`core.category_registry`, `core.device_registry`, `core.entity_registry`,
`core.floor_registry`, `repairs.issue_registry`, `core.label_registry`), so
the Go storage decoders can load it. `config_entries` is a list of
`ConfigEntry.as_dict()`. Registry JSON is plain JSON, **not** Value-encoded.
Two runtime-only fields are added: `"$active"` on each issue (whether it is
active; storage drops it) and `"$state"` on each config entry (its
`ConfigEntryState` value).

HA's test defaults: time zone `US/Pacific`, latitude 32.87336, longitude
-117.22743, metric units, language `en`.

### Value encoding

Used for `variables`, `value`, `error_value`, `value_json`, `result`, state
`attributes` and the numeric config fields. A JSON object containing the key
`"$t"` is a tagged value; every other JSON value means itself.

| JSON | Python value |
| --- | --- |
| `null`, `true`, `false` | `None`, `True`, `False` |
| string | `str` |
| integer number | `int` (always without fraction or exponent; magnitude <= 2^53) |
| array | `list` |
| object without `$t` | `dict` with `str` keys, in insertion order |
| `{"$t":"float","v":2.0}` | `float`. `v` is a JSON number, or the string `"nan"`, `"inf"`, `"-inf"`. **Every float is tagged**, so `5` is an int and `{"$t":"float","v":5.0}` is `5.0`. |
| `{"$t":"int","v":"123456789012345678901"}` | `int` beyond 2^53, decimal string |
| `{"$t":"dict","v":[[k,v],...]}` | `dict` with a non-string key, or one that has a literal `"$t"` key; pairs in insertion order |
| `{"$t":"tuple","v":[...]}` | `tuple`. Named tuples add `"class"` and `"fields"`. |
| `{"$t":"set","v":[...]}`, `{"$t":"frozenset","v":[...]}` | set; elements sorted by their JSON text (Python iteration order is not recorded) |
| `{"$t":"bytes","v":"<base64>"}` | `bytes` / `bytearray` |
| `{"$t":"datetime","v":"<isoformat()>","tz":T}` | `datetime`. `T`: `null` = naive, IANA name for zoneinfo zones, `"UTC"`, or `"+HH:MM"` for a fixed offset. |
| `{"$t":"date","v":"YYYY-MM-DD"}` | `date` |
| `{"$t":"time","v":"<isoformat()>","tz":T}` | `time` |
| `{"$t":"timedelta","days":d,"seconds":s,"microseconds":u}` | `timedelta`, Python's normalised fields |
| `{"$t":"tzinfo","v":T}` | a tzinfo object |
| `{"$t":"decimal","v":"1.50"}`, `{"$t":"fraction","v":"1/3"}`, `{"$t":"complex","v":"(1+2j)"}`, `{"$t":"uuid","v":"..."}` | `Decimal`, `Fraction`, `complex`, `UUID` |
| `{"$t":"range","start":a,"stop":b,"step":c}` | `range` |
| `{"$t":"enum","kind":K,"class":"Name","name":"MEMBER","v":<Value>}` | enum member. `K`: `StrEnum`, `IntEnum`, `IntFlag`, `Flag`, `Enum`. It matters: `StrEnum`/`IntEnum`/`IntFlag` render as their value, plain `Enum` renders as `Name.MEMBER`. |
| `{"$t":"str","class":"Markup","v":"..."}` | `str` subclass |
| `{"$t":"state", ...state fields...}` | `homeassistant.core.State` (same fields as a fixture state) |
| `{"$t":"template_state","collect":bool,"state":{...}}` | `TemplateState` wrapping that state |
| `{"$t":"template","template":"..."}` | a `Template` object |
| `{"$t":"undefined","class":"Undefined","name":"x"}` | a `jinja2.Undefined` (or subclass) instance |
| `{"$t":"sentinel","name":"Undefined"}` | a sentinel object such as `homeassistant.helpers.typing.Undefined` |
| `{"$t":"object","class":"module.Qualname","repr":"..."}` | anything else (mocks, functions, registry entries). Not replayable; the case carries the hint `opaque_values`. |

Memory addresses are removed from every `repr` and message. freezegun's
class names (`HAFakeDatetime`) are rewritten to `datetime.datetime` /
`datetime.date` in error and log messages, which is what unfrozen HA prints.

### Replaying a case in Go

1. Build a state machine, config and registries from `fixtures[case.fixture]`;
   set the clock to `now` and the default zone to `default_time_zone`.
2. Decode `variables` (order-preserving).
3. Run the operation named by `op` with `args`.
4. Compare with `outcome` (`rendered` and/or typed `result`, or error class
   and message), and for `render_to_info` with `render_info`.
5. Skip or special-case by `hints`.

## Storage goldens

`run.sh storage` starts HA in-process on an empty config directory with the
minimal `configuration.yaml` embedded in `storage_seed.py` (no
`default_config`; HTTP on 127.0.0.1 only), then seeds it:

- owner user `owner` with a password, linked credentials, a person;
- core config (location, metric, `Europe/Amsterdam`, NL, EUR) through the
  `config/core/update` WebSocket command;
- floors `ground_floor`, `first_floor`; labels `critical`, `energy`;
  areas `living_room`, `kitchen`, `bedroom` (the onboarding defaults) and `office`;
- `input_boolean` Guest mode, Vacation and `input_number` Target temperature,
  Brightness limit through `input_*/create` WebSocket commands;
- two template helpers through the config flow REST API, two more from YAML;
- area and label assignments on some entities.

It then stops HA cleanly (final-write flushes every store) and copies
`.storage/`, `configuration.yaml`, `.HA_VERSION` and `seed-manifest.json`
(what was created, final states, loaded components) to
`testdata/golden/storage/pinned/`. Tokens, password hashes and ids are real
and throwaway; they and all timestamps differ on every run, so regenerate
only when the pin changes.

Deviations from a UI-driven install:

- The onboarding HTTP views are bypassed (they need generated translations,
  which a source checkout lacks, and start cloud integrations). The same
  objects are created in-process and `.storage/onboarding` is marked done.
- `marketplace.*` store files are deleted from the copy (multi-megabyte
  downloaded catalogue, hago non-goal).
- No `core.uuid`, `core.analytics` or `frontend.*` files exist because nothing
  asked for them during the run.
