#!/usr/bin/env bash
# Regenerate golden files from the pinned real Home Assistant checkout.
#
#   tools/golden/run.sh template   # testdata/golden/template/*.json
#   tools/golden/run.sh storage    # testdata/golden/storage/pinned/*
#   tools/golden/run.sh entity     # testdata/golden/entity/{cases,target,schema}.json, restore/
#   tools/golden/run.sh schema     # testdata/golden/schema/{cases,services,selector,form}.json
#   tools/golden/run.sh platform [domain]  # testdata/golden/platform/<domain>.json
#   tools/golden/run.sh core       # testdata/golden/core/config.json
#   tools/golden/run.sh config     # testdata/golden/config/cases.json
#   tools/golden/run.sh templates  # testdata/golden/template_integration/cases.json
#   tools/golden/run.sh script     # testdata/golden/script/*.json
#   tools/golden/run.sh automation # testdata/golden/automation/component.json
#   tools/golden/run.sh blueprint  # testdata/golden/blueprint/cases.json
#   tools/golden/run.sh trace      # testdata/golden/trace/cases.json
#   tools/golden/run.sh http       # testdata/golden/http/*.json
#   tools/golden/run.sh auth       # testdata/golden/auth/{cases,transcript}.json
#   tools/golden/run.sh ws         # testdata/golden/ws/transcript.json
#   tools/golden/run.sh onboarding # testdata/golden/onboarding/transcript.json
#   tools/golden/run.sh rest       # testdata/golden/rest/transcript.json
#   tools/golden/run.sh browser    # testdata/golden/browser/transcript.json (needs Chrome)
#   tools/golden/run.sh browser-hago  # the same pages against hago; lists commands it failed
#   tools/golden/run.sh configentries # testdata/golden/configentries/cases.json
#   tools/golden/run.sh flow       # testdata/golden/flow/cases.json
#   tools/golden/run.sh exitcheck [dir]           # stage 3 exit check
#   tools/golden/run.sh mqtt-exitcheck [dir snap broker] # stage 4 exit check
#   tools/golden/run.sh mqtt       # testdata/golden/mqtt/cases.json
#   tools/golden/run.sh esphome    # testdata/golden/esphome/cases.json
#   tools/golden/run.sh zwave_js   # testdata/golden/zwave_js/cases.json
#   tools/golden/run.sh zwave_js_discovery  # testdata/golden/zwave_js/discovery.json
#   tools/golden/run.sh mobile_app # testdata/golden/mobile_app/cases.json
#   tools/golden/run.sh backup     # testdata/golden/backup/{cases.json,ha_plain.tar,ha_encrypted.tar}
#   tools/golden/run.sh backup-interop  # two-way securetar & backup restore interop with real HA
#   tools/golden/run.sh recorder [mariadb url]  # testdata/golden/recorder/{sqlite,mariadb}.json,
#                                  # writer_{sqlite,mariadb}.json, history_{sqlite,mariadb}.json,
#                                  # logbook_{sqlite,mariadb}.json, statistics_{sqlite,mariadb}.json,
#                                  # statistics_ws_{sqlite,mariadb}.json, unrecorded.json
#                                  # and internal/recorder/schema_*.sql; the url names a
#                                  # throwaway MariaDB server (mysql://root:pw@127.0.0.1:3306)
#   tools/golden/run.sh statistics [mariadb url]  # only statistics[_ws]_{sqlite,mariadb}.json and energy_*.json
#   tools/golden/run.sh energy [mariadb url]      # only energy_{sqlite,mariadb}.json
#   tools/golden/run.sh recorder-interop [mariadb url]  # hago and HA take turns on one database
#                                  # (internal/recorder TestInterop; MariaDB goldens too with a url)
#   tools/golden/run.sh all
#
# Environment overrides:
#   HA_CORE   Home Assistant core checkout (default scratch/github.com/home-assistant/core)
#   VENV      virtualenv location           (default scratch/venv)
#   PYTHON    interpreter used to create it (default python3.14)
set -euo pipefail

HERE="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
REPO="$(cd "$HERE/../.." && pwd)"
HA_CORE="${HA_CORE:-$REPO/scratch/github.com/home-assistant/core}"
VENV="${VENV:-$REPO/scratch/venv}"
PYTHON="${PYTHON:-python3.14}"
TMP="$REPO/scratch/tmp-golden"

# Test-only packages, pinned as in the checkout's requirements_test.txt /
# packages/pytest-homeassistant/pyproject.toml.
TEST_REQS=(
	freezegun==1.5.5 pytest==9.2.0 pytest-aiohttp==1.1.1
	pytest-asyncio==1.4.1.post1 pytest-freezer==0.4.9 pytest-socket==0.8.1
	pytest-xdist==3.8.0 pytest-timeout==2.4.0 pytest-unordered==0.8.0
	requests-mock==1.12.1 respx==0.23.1 syrupy==6.1.1 mock-open==1.4.0
	paho-mqtt==2.1.0 bleak-retry-connector==4.7.1 prometheus-client==0.21.0 ical==14.3.1
)

ensure_venv() {
	if [[ ! -d "$HA_CORE/homeassistant" ]]; then
		echo "Home Assistant checkout not found at $HA_CORE" >&2
		exit 1
	fi
	if [[ -x "$VENV/bin/python" && -f "$VENV/.hago-golden-ok" ]]; then
		return
	fi
	echo ">> creating venv at $VENV" >&2
	"$PYTHON" -m venv "$VENV"
	# Not `pip install -e`: that would write egg-info into the checkout.
	# Home Assistant is used straight from the checkout through PYTHONPATH.
	"$VENV/bin/pip" install -q --disable-pip-version-check \
		-r "$HA_CORE/requirements.txt" \
		-c "$HA_CORE/homeassistant/package_constraints.txt" \
		"${TEST_REQS[@]}"
	touch "$VENV/.hago-golden-ok"
}

# Keep the checkout pristine (no __pycache__, no .pytest_cache) and make
# str hashing, hence set iteration order, identical between runs.
common_env() {
	mkdir -p "$TMP"
	export PYTHONPYCACHEPREFIX="$TMP/pycache"
	export PYTHONHASHSEED=0
	export PYTHONPATH="$HERE:$HA_CORE:$HA_CORE/packages/pytest-homeassistant"
}

run_template() {
	local out="$REPO/testdata/golden/template"
	common_env
	rm -rf "$out"
	mkdir -p "$out"
	export HAGO_GOLDEN_OUT="$out"
	export HAGO_GOLDEN_ROOT="tests/helpers/template/"
	export HAGO_GOLDEN_NOFREEZE="$HERE/template_nofreeze.txt"
	export HAGO_GOLDEN_SKIP="$HERE/template_skip.txt"
	echo ">> running Home Assistant template tests under the recorder" >&2
	# hago_golden.plugin must come first: it replaces the id generators before
	# Home Assistant is imported. A non-zero pytest exit is tolerated; tests
	# that did not pass are listed in _summary.json and their renders dropped.
	(cd "$HA_CORE" && "$VENV/bin/python" -m pytest \
		-p hago_golden.plugin -p pytest_homeassistant.bootstrap \
		-p no:cacheprovider -q --show-capture=no --tb=line \
		tests/helpers/template) >"$TMP/template-pytest.log" 2>&1 || true
	tail -n 3 "$TMP/template-pytest.log" >&2
	if [[ ! -f "$out/_summary.json" ]]; then
		echo "no goldens written; see $TMP/template-pytest.log" >&2
		exit 1
	fi
	"$VENV/bin/python" "$HERE/summary.py" "$out/_summary.json"
}

run_storage() {
	local out="$REPO/testdata/golden/storage/pinned"
	common_env
	# The frontend is one of Home Assistant's always-on integrations; without
	# its package `frontend` (and what depends on it) fails to set up.
	if ! "$VENV/bin/python" -c 'import hass_frontend' 2>/dev/null; then
		local pin
		pin="$(sed -n 's/^\(home-assistant-frontend==.*\)$/\1/p' "$HA_CORE/requirements_all.txt")"
		echo ">> installing $pin" >&2
		"$VENV/bin/pip" install -q --disable-pip-version-check \
			-c "$HA_CORE/homeassistant/package_constraints.txt" "$pin"
	fi
	rm -rf "$TMP/storage-config"
	mkdir -p "$TMP/storage-config"
	echo ">> seeding a throwaway Home Assistant instance" >&2
	"$VENV/bin/python" "$HERE/storage_seed.py" "$TMP/storage-config" \
		>"$TMP/storage-seed.log" 2>&1 || {
		tail -n 30 "$TMP/storage-seed.log" >&2
		echo "storage seeding failed; see $TMP/storage-seed.log" >&2
		exit 1
	}
	rm -rf "$out"
	mkdir -p "$out"
	cp -a "$TMP/storage-config/.storage" "$out/.storage"
	# The always-on `marketplace` integration downloads a multi-megabyte
	# catalogue; it is a hago non-goal and not reproducible, so leave it out.
	rm -f "$out"/.storage/marketplace.*
	cp "$TMP/storage-config/configuration.yaml" "$out/configuration.yaml"
	cp "$TMP/storage-config/.HA_VERSION" "$out/.HA_VERSION"
	cp "$TMP/storage-config/seed-manifest.json" "$out/seed-manifest.json"
	echo ">> wrote $out" >&2
	ls "$out/.storage" >&2
}

run_entity() {
	local out="$REPO/testdata/golden/entity"
	common_env
	mkdir -p "$out"
	local script
	for script in entity_cases:cases target_cases:target entity_schema_cases:schema; do
		echo ">> recording ${script%%:*}" >&2
		(cd "$HA_CORE" && "$VENV/bin/python" "$HERE/${script%%:*}.py" "$out/${script##*:}.json") \
			>"$TMP/entity.log" 2>&1 || {
			tail -n 30 "$TMP/entity.log" >&2
			echo "${script%%:*} failed; see $TMP/entity.log" >&2
			exit 1
		}
	done
	echo ">> recording restore_cases" >&2
	rm -rf "$out/restore"
	(cd "$HA_CORE" && "$VENV/bin/python" "$HERE/restore_cases.py" "$out/restore") \
		>"$TMP/entity.log" 2>&1 || {
		tail -n 30 "$TMP/entity.log" >&2
		echo "restore_cases failed; see $TMP/entity.log" >&2
		exit 1
	}
	echo ">> wrote $out" >&2
}

run_schema() {
	local out="$REPO/testdata/golden/schema"
	common_env
	mkdir -p "$out"
	echo ">> recording schema_cases" >&2
	(cd "$HA_CORE" && "$VENV/bin/python" "$HERE/schema_cases.py" "$out/cases.json") \
		>"$TMP/schema.log" 2>&1 || {
		tail -n 30 "$TMP/schema.log" >&2
		echo "schema_cases failed; see $TMP/schema.log" >&2
		exit 1
	}
	echo ">> recording services_cases" >&2
	(cd "$HA_CORE" && "$VENV/bin/python" "$HERE/services_cases.py" "$out/services.json" \
		"$REPO/internal/metadata/data") >"$TMP/schema.log" 2>&1 || {
		tail -n 30 "$TMP/schema.log" >&2
		echo "services_cases failed; see $TMP/schema.log" >&2
		exit 1
	}
	echo ">> recording form_cases" >&2
	(cd "$HA_CORE" && "$VENV/bin/python" "$HERE/form_cases.py" "$out/form.json") \
		>"$TMP/schema.log" 2>&1 || {
		tail -n 30 "$TMP/schema.log" >&2
		echo "form_cases failed; see $TMP/schema.log" >&2
		exit 1
	}
	echo ">> recording selector_cases" >&2
	(cd "$HA_CORE" && "$VENV/bin/python" "$HERE/selector_cases.py" "$out/selector.json") \
		>"$TMP/schema.log" 2>&1 || {
		tail -n 30 "$TMP/schema.log" >&2
		echo "selector_cases failed; see $TMP/schema.log" >&2
		exit 1
	}
	echo ">> wrote $out" >&2
}

# Base platform goldens: every tools/golden/platform_<domain>.py writes
# testdata/golden/platform/<domain>.json. A domain name limits the run.
run_platform() {
	local out="$REPO/testdata/golden/platform"
	common_env
	mkdir -p "$out"
	local script domain
	for script in "$HERE"/platform_*.py; do
		domain="$(basename "$script" .py)"
		domain="${domain#platform_}"
		[[ "$domain" == common ]] && continue
		[[ -n "${1:-}" && "$domain" != "$1" ]] && continue
		echo ">> recording platform $domain" >&2
		(cd "$HA_CORE" && "$VENV/bin/python" "$script" "$out/$domain.json") \
			>"$TMP/platform-$domain.log" 2>&1 || {
			tail -n 30 "$TMP/platform-$domain.log" >&2
			echo "platform $domain failed; see $TMP/platform-$domain.log" >&2
			exit 1
		}
	done
	echo ">> wrote $out" >&2
}

run_config() {
	local out="$REPO/testdata/golden/config"
	common_env
	mkdir -p "$out"
	echo ">> recording config_cases" >&2
	(cd "$HA_CORE" && "$VENV/bin/python" "$HERE/config_cases.py" "$out/cases.json") \
		>"$TMP/config.log" 2>&1 || {
		tail -n 30 "$TMP/config.log" >&2
		echo "config_cases failed; see $TMP/config.log" >&2
		exit 1
	}
	echo ">> wrote $out" >&2
	out="$REPO/testdata/golden/checkconfig"
	mkdir -p "$out"
	echo ">> recording check_config_cases" >&2
	(cd "$HA_CORE" && "$VENV/bin/python" "$HERE/check_config_cases.py" "$out/cases.json") \
		>"$TMP/checkconfig.log" 2>&1 || {
		tail -n 30 "$TMP/checkconfig.log" >&2
		echo "check_config_cases failed; see $TMP/checkconfig.log" >&2
		exit 1
	}
	echo ">> wrote $out" >&2
	out="$REPO/testdata/golden/platforms"
	mkdir -p "$out"
	echo ">> recording platform_cases" >&2
	(cd "$HA_CORE" && "$VENV/bin/python" "$HERE/platform_cases.py" "$out/cases.json") \
		>"$TMP/platforms.log" 2>&1 || {
		tail -n 30 "$TMP/platforms.log" >&2
		echo "platform_cases failed; see $TMP/platforms.log" >&2
		exit 1
	}
	echo ">> wrote $out" >&2
}

run_templates() {
	local out="$REPO/testdata/golden/template_integration"
	common_env
	mkdir -p "$out"
	echo ">> recording template_cases" >&2
	(cd "$HA_CORE" && "$VENV/bin/python" "$HERE/template_cases.py" "$out/cases.json") \
		>"$TMP/templates.log" 2>&1 || {
		tail -n 30 "$TMP/templates.log" >&2
		echo "template_cases failed; see $TMP/templates.log" >&2
		exit 1
	}
	echo ">> wrote $out" >&2
}

run_script() {
	local out="$REPO/testdata/golden/script"
	common_env
	mkdir -p "$out"
	echo ">> recording script_cases" >&2
	(cd "$HA_CORE" && "$VENV/bin/python" "$HERE/script_cases.py" "$out") \
		>"$TMP/script.log" 2>&1 || {
		tail -n 30 "$TMP/script.log" >&2
		echo "script_cases failed; see $TMP/script.log" >&2
		exit 1
	}
	echo ">> recording script_component_cases" >&2
	(cd "$HA_CORE" && "$VENV/bin/python" "$HERE/script_component_cases.py" "$out/component.json") \
		>"$TMP/script_component.log" 2>&1 || {
		tail -n 30 "$TMP/script_component.log" >&2
		echo "script_component_cases failed; see $TMP/script_component.log" >&2
		exit 1
	}
	echo ">> wrote $out" >&2
}

# run_automation: the automation component (automation_cases.py).
run_automation() {
	local out="$REPO/testdata/golden/automation"
	common_env
	mkdir -p "$out"
	echo ">> recording automation_cases" >&2
	(cd "$HA_CORE" && "$VENV/bin/python" "$HERE/automation_cases.py" "$out/component.json") \
		>"$TMP/automation.log" 2>&1 || {
		tail -n 30 "$TMP/automation.log" >&2
		echo "automation_cases failed; see $TMP/automation.log" >&2
		exit 1
	}
	echo ">> wrote $out" >&2
}

# run_mobile_app: mobile_app HTTP, webhook, entity & push goldens (mobile_app_cases.py).
run_mobile_app() {
	local out="$REPO/testdata/golden/mobile_app"
	common_env
	mkdir -p "$out"
	echo ">> recording mobile_app_cases" >&2
	(cd "$HA_CORE" && "$VENV/bin/python" "$HERE/mobile_app_cases.py" \
		"$out/cases.json" "$REPO/testdata/golden/storage/pinned" "$TMP/mobile_app-work") \
		>"$TMP/mobile_app.log" 2>&1 || {
		tail -n 30 "$TMP/mobile_app.log" >&2
		echo "mobile_app_cases failed; see $TMP/mobile_app.log" >&2
		exit 1
	}
	echo ">> wrote $out" >&2
}

# run_backup: backup WS/HTTP/entities + HA .tar archive fixtures (backup_cases.py).
run_backup() {
	local out="$REPO/testdata/golden/backup"
	common_env
	mkdir -p "$out"
	echo ">> recording backup_cases" >&2
	(cd "$HA_CORE" && "$VENV/bin/python" "$HERE/backup_cases.py" \
		"$out/cases.json" "$REPO/testdata/golden/storage/pinned" "$TMP/backup-work") \
		>"$TMP/backup.log" 2>&1 || {
		tail -n 30 "$TMP/backup.log" >&2
		echo "backup_cases failed; see $TMP/backup.log" >&2
		exit 1
	}
	echo ">> wrote $out" >&2
}

# run_backup_interop: two-way securetar & restore interop between hago and real HA.
run_backup_interop() {
	common_env
	(cd "$REPO" && HAGO_BACKUP_INTEROP=1 HA_CORE="$HA_CORE" VENV="$VENV" \
		go test -count=1 -v -run '^TestBackupInterop$' ./internal/bootstrap)
}

# run_scene: the scene integration and reproduce_state (scene_cases.py).
run_scene() {
	local out="$REPO/testdata/golden/scene"
	common_env
	mkdir -p "$out"
	echo ">> recording scene_cases" >&2
	(cd "$HA_CORE" && "$VENV/bin/python" "$HERE/scene_cases.py" "$out/cases.json") \
		>"$TMP/scene.log" 2>&1 || {
		tail -n 30 "$TMP/scene.log" >&2
		echo "scene_cases failed; see $TMP/scene.log" >&2
		exit 1
	}
	echo ">> wrote $out" >&2
}

# run_trace: script and automation traces and the trace/* commands
# (trace_cases.py).
run_trace() {
	local out="$REPO/testdata/golden/trace"
	common_env
	mkdir -p "$out"
	echo ">> recording trace_cases" >&2
	(cd "$HA_CORE" && "$VENV/bin/python" "$HERE/trace_cases.py" "$out/cases.json") \
		>"$TMP/trace.log" 2>&1 || {
		tail -n 30 "$TMP/trace.log" >&2
		echo "trace_cases failed; see $TMP/trace.log" >&2
		exit 1
	}
	echo ">> wrote $out" >&2
}

run_device_automation() {
	local out="$REPO/testdata/golden/device_automation"
	common_env
	mkdir -p "$out"
	echo ">> recording device_automation_cases" >&2
	(cd "$HA_CORE" && "$VENV/bin/python" "$HERE/device_automation_cases.py" "$out/cases.json") \
		>"$TMP/device_automation.log" 2>&1 || {
		tail -n 30 "$TMP/device_automation.log" >&2
		echo "device_automation_cases failed; see $TMP/device_automation.log" >&2
		exit 1
	}
	echo ">> wrote $out" >&2
}

# run_exitcheck [<config dir>]: the stage 3 exit check (exitcheck.py) on
# the fixture config dir, or on <config dir> into $TMP/exitcheck (with the
# upgraded copy hago starts from; see exitcheck.sh).
run_exitcheck() {
	local src="${1:-$REPO/testdata/exitcheck/config}" out
	if [[ -n "${1:-}" ]]; then
		mkdir -p "$TMP/exitcheck"
		out="$TMP/exitcheck/result.json"
	else
		out="$REPO/testdata/golden/exitcheck/result.json"
		mkdir -p "$(dirname "$out")"
	fi
	src="$(cd "$src" && pwd)"
	common_env
	echo ">> recording exitcheck ($src)" >&2
	(cd "$HA_CORE" && "$VENV/bin/python" "$HERE/exitcheck.py" "$src" "$out") >"$TMP/exitcheck.log" 2>&1 || {
		tail -n 30 "$TMP/exitcheck.log" >&2
		echo "exitcheck failed; see $TMP/exitcheck.log" >&2
		exit 1
	}
	# The fixture has no older storage to upgrade: hago starts from it.
	[[ -n "${1:-}" ]] || rm -rf "${out%.json}.config"
	echo ">> wrote $out" >&2
}

run_core() {
	local out="$REPO/testdata/golden/core"
	common_env
	mkdir -p "$out"
	echo ">> recording coreconfig_cases" >&2
	(cd "$HA_CORE" && "$VENV/bin/python" "$HERE/coreconfig_cases.py" "$out/config.json" \
		"$REPO/testdata/golden/storage/pinned/.storage/core.config") \
		>"$TMP/core.log" 2>&1 || {
		tail -n 30 "$TMP/core.log" >&2
		echo "coreconfig_cases failed; see $TMP/core.log" >&2
		exit 1
	}
	echo ">> wrote $out" >&2
}

run_http() {
	local out="$REPO/testdata/golden/http"
	common_env
	mkdir -p "$out"
	local script
	for script in jwt_cases:jwt http_middleware_cases:middleware http_config_cases:yaml; do
		echo ">> recording ${script%%:*}" >&2
		(cd "$HA_CORE" && "$VENV/bin/python" "$HERE/${script%%:*}.py" "$out/${script##*:}.json") \
			>"$TMP/http.log" 2>&1 || {
			tail -n 30 "$TMP/http.log" >&2
			echo "${script%%:*} failed; see $TMP/http.log" >&2
			exit 1
		}
	done
	echo ">> wrote $out" >&2
}

run_auth() {
	local out="$REPO/testdata/golden/auth"
	common_env
	mkdir -p "$out"
	echo ">> recording auth_cases" >&2
	(cd "$HA_CORE" && "$VENV/bin/python" "$HERE/auth_cases.py" "$out/cases.json" \
		"$REPO/testdata/golden/storage/pinned/.storage/auth") >"$TMP/auth.log" 2>&1 || {
		tail -n 30 "$TMP/auth.log" >&2
		echo "auth_cases failed; see $TMP/auth.log" >&2
		exit 1
	}
	echo ">> recording auth_transcript" >&2
	rm -rf "$TMP/auth-config"
	(cd "$HA_CORE" && "$VENV/bin/python" "$HERE/auth_transcript.py" "$out/transcript.json" \
		"$REPO/testdata/golden/storage/pinned" "$TMP/auth-config") >"$TMP/auth.log" 2>&1 || {
		tail -n 30 "$TMP/auth.log" >&2
		echo "auth_transcript failed; see $TMP/auth.log" >&2
		exit 1
	}
	echo ">> wrote $out" >&2
}

run_ws() {
	local out="$REPO/testdata/golden/ws"
	common_env
	mkdir -p "$out"
	echo ">> recording ws_transcript" >&2
	rm -rf "$TMP/ws-config"
	(cd "$HA_CORE" && "$VENV/bin/python" "$HERE/ws_transcript.py" "$out/transcript.json" \
		"$REPO/testdata/golden/storage/pinned" "$TMP/ws-config") >"$TMP/ws.log" 2>&1 || {
		tail -n 30 "$TMP/ws.log" >&2
		echo "ws_transcript failed; see $TMP/ws.log" >&2
		exit 1
	}
	echo ">> wrote $out" >&2
}

run_onboarding() {
	local out="$REPO/testdata/golden/onboarding"
	common_env
	mkdir -p "$out"
	echo ">> recording onboarding_transcript" >&2
	rm -rf "$TMP/onboarding-config"
	(cd "$HA_CORE" && "$VENV/bin/python" "$HERE/onboarding_transcript.py" "$out/transcript.json" \
		"$TMP/onboarding-config") >"$TMP/onboarding.log" 2>&1 || {
		tail -n 30 "$TMP/onboarding.log" >&2
		echo "onboarding_transcript failed; see $TMP/onboarding.log" >&2
		exit 1
	}
	echo ">> wrote $out" >&2
}

run_browser() {
	local out="$REPO/testdata/golden/browser"
	common_env
	mkdir -p "$out"
	echo ">> recording browser_transcript" >&2
	rm -rf "$TMP/browser-config"
	(cd "$HA_CORE" && "$VENV/bin/python" "$HERE/browser_transcript.py" "$out/transcript.json" \
		"$TMP/browser-config") >"$TMP/browser.log" 2>&1 || {
		tail -n 30 "$TMP/browser.log" >&2
		echo "browser_transcript failed; see $TMP/browser.log" >&2
		exit 1
	}
	echo ">> wrote $out" >&2
}

run_browser_hago() {
	common_env
	echo ">> building hago" >&2
	(cd "$REPO" && go build -o "$TMP/hago" ./cmd/hago)
	rm -rf "$TMP/browser-hago-config"
	"$VENV/bin/python" "$HERE/browser_transcript.py" "$TMP/browser-hago.json" "$TMP/browser-hago-config" \
		--hago="$TMP/hago"
}

run_rest() {
	local out="$REPO/testdata/golden/rest"
	common_env
	mkdir -p "$out"
	echo ">> recording rest_transcript" >&2
	rm -rf "$TMP/rest-config"
	(cd "$HA_CORE" && "$VENV/bin/python" "$HERE/rest_transcript.py" "$out/transcript.json" \
		"$REPO/testdata/golden/storage/pinned" "$TMP/rest-config") >"$TMP/rest.log" 2>&1 || {
		tail -n 30 "$TMP/rest.log" >&2
		echo "rest_transcript failed; see $TMP/rest.log" >&2
		exit 1
	}
	echo ">> wrote $out" >&2
}

run_configentries() {
	local out="$REPO/testdata/golden/configentries"
	common_env
	mkdir -p "$out"
	echo ">> recording configentries_cases" >&2
	(cd "$HA_CORE" && "$VENV/bin/python" "$HERE/configentries_cases.py" "$out/cases.json") \
		>"$TMP/configentries.log" 2>&1 || {
		tail -n 30 "$TMP/configentries.log" >&2
		echo "configentries_cases failed; see $TMP/configentries.log" >&2
		exit 1
	}
	echo ">> wrote $out" >&2
}

run_flow() {
	local out="$REPO/testdata/golden/flow"
	common_env
	mkdir -p "$out"
	echo ">> recording flow_cases" >&2
	(cd "$HA_CORE" && "$VENV/bin/python" "$HERE/flow_cases.py" "$out/cases.json") \
		>"$TMP/flow.log" 2>&1 || {
		tail -n 30 "$TMP/flow.log" >&2
		echo "flow_cases failed; see $TMP/flow.log" >&2
		exit 1
	}
	echo ">> wrote $out" >&2
}

run_mqtt() {
	local out="$REPO/testdata/golden/mqtt"
	common_env
	mkdir -p "$out"
	echo ">> recording mqtt_cases" >&2
	(cd "$HA_CORE" && "$VENV/bin/python" "$HERE/mqtt_cases.py" "$out/cases.json") \
		>"$TMP/mqtt.log" 2>&1 || {
		tail -n 30 "$TMP/mqtt.log" >&2
		echo "mqtt_cases failed; see $TMP/mqtt.log" >&2
		exit 1
	}
	echo ">> wrote $out" >&2
}

run_esphome() {
	local out="$REPO/testdata/golden/esphome"
	common_env
	mkdir -p "$out"
	echo ">> recording esphome_cases" >&2
	(cd "$HA_CORE" && "$VENV/bin/python" "$HERE/esphome_cases.py" "$out/cases.json") \
		>"$TMP/esphome.log" 2>&1 || {
		tail -n 30 "$TMP/esphome.log" >&2
		echo "esphome_cases failed; see $TMP/esphome.log" >&2
		exit 1
	}
	echo ">> wrote $out" >&2
}

run_zwave_js() {
	local out="$REPO/testdata/golden/zwave_js"
	common_env
	if ! "$VENV/bin/python" -c 'import zwave_js_server' 2>/dev/null; then
		echo ">> installing zwave-js-server-python==0.75.0" >&2
		"$VENV/bin/pip" install -q --disable-pip-version-check \
			-c "$HA_CORE/homeassistant/package_constraints.txt" \
			zwave-js-server-python==0.75.0
	fi
	mkdir -p "$out"
	echo ">> recording zwave_js_cases" >&2
	(cd "$HA_CORE" && "$VENV/bin/python" "$HERE/zwave_js_cases.py" "$out/cases.json") \
		>"$TMP/zwave_js.log" 2>&1 || {
		tail -n 30 "$TMP/zwave_js.log" >&2
		echo "zwave_js_cases failed; see $TMP/zwave_js.log" >&2
		exit 1
	}
	echo ">> wrote $out/cases.json" >&2
}

run_zwave_js_discovery() {
	local out="$REPO/testdata/golden/zwave_js"
	common_env
	if ! "$VENV/bin/python" -c 'import zwave_js_server' 2>/dev/null; then
		echo ">> installing zwave-js-server-python==0.75.0" >&2
		"$VENV/bin/pip" install -q --disable-pip-version-check \
			-c "$HA_CORE/homeassistant/package_constraints.txt" \
			zwave-js-server-python==0.75.0
	fi
	mkdir -p "$out"
	echo ">> recording zwave_js_discovery_cases" >&2
	(cd "$HA_CORE" && "$VENV/bin/python" "$HERE/zwave_js_discovery_cases.py" "$out/discovery.json") \
		>"$TMP/zwave_js_discovery.log" 2>&1 || {
		tail -n 30 "$TMP/zwave_js_discovery.log" >&2
		echo "zwave_js_discovery_cases failed; see $TMP/zwave_js_discovery.log" >&2
		exit 1
	}
	echo ">> wrote $out" >&2
}

run_blueprint() {
	local out="$REPO/testdata/golden/blueprint"
	common_env
	mkdir -p "$out"
	echo ">> recording blueprint_cases" >&2
	(cd "$HA_CORE" && "$VENV/bin/python" "$HERE/blueprint_cases.py" "$out/cases.json") \
		>"$TMP/blueprint.log" 2>&1 || {
		tail -n 30 "$TMP/blueprint.log" >&2
		echo "blueprint_cases failed; see $TMP/blueprint.log" >&2
		exit 1
	}
	echo ">> wrote $out" >&2
}

# run_recorder [<mariadb server url>]: the recorder's startup and shutdown
# on SQLite and, with a url, on MariaDB (recorder_cases.py).
run_recorder() {
	local out="$REPO/testdata/golden/recorder"
	common_env
	mkdir -p "$out"
	if [[ -n "${1:-}" ]] && ! "$VENV/bin/python" -c 'import pymysql' 2>/dev/null; then
		echo ">> installing pymysql" >&2
		"$VENV/bin/pip" install -q --disable-pip-version-check pymysql==1.1.2
	fi
	echo ">> recording recorder_cases" >&2
	(cd "$HA_CORE" && "$VENV/bin/python" "$HERE/recorder_cases.py" "$out" "$REPO/internal/recorder" ${1:+"$1"}) \
		>"$TMP/recorder.log" 2>&1 || {
		tail -n 30 "$TMP/recorder.log" >&2
		echo "recorder_cases failed; see $TMP/recorder.log" >&2
		exit 1
	}
	echo ">> recording recorder_writer_cases" >&2
	(cd "$HA_CORE" && "$VENV/bin/python" "$HERE/recorder_writer_cases.py" "$out" ${1:+"$1"}) \
		>"$TMP/recorder_writer.log" 2>&1 || {
		tail -n 30 "$TMP/recorder_writer.log" >&2
		echo "recorder_writer_cases failed; see $TMP/recorder_writer.log" >&2
		exit 1
	}
	echo ">> recording history_cases" >&2
	(cd "$HA_CORE" && "$VENV/bin/python" "$HERE/history_cases.py" "$out" ${1:+"$1"}) \
		>"$TMP/history.log" 2>&1 || {
		tail -n 30 "$TMP/history.log" >&2
		echo "history_cases failed; see $TMP/history.log" >&2
		exit 1
	}
	echo ">> recording logbook_cases" >&2
	(cd "$HA_CORE" && "$VENV/bin/python" "$HERE/logbook_cases.py" "$out" ${1:+"$1"}) \
		>"$TMP/logbook.log" 2>&1 || {
		tail -n 30 "$TMP/logbook.log" >&2
		echo "logbook_cases failed; see $TMP/logbook.log" >&2
		exit 1
	}
	record_statistics "$out" "${1:-}"
	echo ">> recording unrecorded_cases" >&2
	(cd "$HA_CORE" && "$VENV/bin/python" "$HERE/unrecorded_cases.py" "$REPO/internal/metadata/domains.txt" "$out/unrecorded.json") \
		>"$TMP/unrecorded.log" 2>&1 || {
		tail -n 30 "$TMP/unrecorded.log" >&2
		echo "unrecorded_cases failed; see $TMP/unrecorded.log" >&2
		exit 1
	}
	echo ">> wrote $out" >&2
}

# record_statistics <out> [<mariadb server url>]: the statistics compiler
# and queries (statistics_cases.py).
record_statistics() {
	echo ">> recording statistics_cases" >&2
	(cd "$HA_CORE" && "$VENV/bin/python" "$HERE/statistics_cases.py" "$1" ${2:+"$2"}) \
		>"$TMP/statistics.log" 2>&1 || {
		tail -n 30 "$TMP/statistics.log" >&2
		echo "statistics_cases failed; see $TMP/statistics.log" >&2
		exit 1
	}
}

# run_statistics [<mariadb server url>]: only the statistics goldens.
run_statistics() {
	local out="$REPO/testdata/golden/recorder"
	common_env
	mkdir -p "$out"
	if [[ -n "${1:-}" ]] && ! "$VENV/bin/python" -c 'import pymysql' 2>/dev/null; then
		echo ">> installing pymysql" >&2
		"$VENV/bin/pip" install -q --disable-pip-version-check pymysql==1.1.2
	fi
	record_statistics "$out" "${1:-}"
	echo ">> wrote $out/statistics_*.json and energy_*.json" >&2
}

# run_energy [<mariadb server url>]: only the energy goldens.
run_energy() {
	HAGO_STATS_ONLY=energy run_statistics "${1:-}"
}

# run_recorder_interop [<mariadb server url>]: the recorder cross-open
# check, and with a url the MariaDB golden replay.
run_recorder_interop() {
	common_env
	if [[ -n "${1:-}" ]] && ! "$VENV/bin/python" -c 'import pymysql' 2>/dev/null; then
		echo ">> installing pymysql" >&2
		"$VENV/bin/pip" install -q --disable-pip-version-check pymysql==1.1.2
	fi
	(cd "$REPO" && HAGO_RECORDER_INTEROP=1 HAGO_MARIADB_URL="${1:-}" HA_CORE="$HA_CORE" VENV="$VENV" \
		go test -count=1 -v -run 'TestInterop|TestGoldenMariaDB|TestGoldenWriterMariaDB|TestGoldenStatisticsMariaDB|TestGoldenStatisticsWSMariaDB|TestGoldenEnergyMariaDB|TestStage6ExitCheck' ./internal/recorder ./internal/recorder/recorderws ./internal/components/energy ./internal/components/history ./internal/components/logbook ./internal/components/sensor ./internal/bootstrap)
}

run_mqtt_exitcheck() {
	local src="${1:-$REPO/testdata/mqtt_exitcheck/config}"
	local snap="${2:-$REPO/testdata/mqtt_exitcheck/snapshot.jsonl}"
	local broker="${3:-${HAGO_MQTT_BROKER:-127.0.0.1:1883}}"
	local prefix="" out
	if [[ -n "${1:-}" ]]; then
		mkdir -p "$TMP/mqtt-exitcheck"
		out="$TMP/mqtt-exitcheck/result.json"
	else
		out="$REPO/testdata/golden/mqtt_exitcheck/result.json"
		mkdir -p "$(dirname "$out")"
		prefix="hagorecord/$$-${RANDOM}/"
	fi
	src="$(cd "$src" && pwd)"
	snap="$(cd "$(dirname "$snap")" && pwd)/$(basename "$snap")"
	common_env
	echo ">> recording mqtt_exitcheck ($src)" >&2
	local args=("$src" "$out" --snapshot "$snap" --broker "$broker")
	if [[ -n "$prefix" ]]; then
		args+=(--prefix "$prefix")
	fi
	(cd "$HA_CORE" && "$VENV/bin/python" "$HERE/mqtt_exitcheck.py" "${args[@]}") >"$TMP/mqtt-exitcheck.log" 2>&1 || {
		tail -n 30 "$TMP/mqtt-exitcheck.log" >&2
		echo "mqtt_exitcheck failed; see $TMP/mqtt-exitcheck.log" >&2
		exit 1
	}
	[[ -n "${1:-}" ]] || rm -rf "${out%.json}.config"
	echo ">> wrote $out" >&2
}

run_prometheus() {
	local out="$REPO/testdata/golden/prometheus/cases.json"
	common_env
	echo ">> recording prometheus goldens" >&2
	(cd "$HA_CORE" && "$VENV/bin/python" "$HERE/prometheus_cases.py" "$out") >"$TMP/prometheus.log" 2>&1 || {
		tail -n 30 "$TMP/prometheus.log" >&2
		echo "prometheus failed; see $TMP/prometheus.log" >&2
		exit 1
	}
	echo ">> wrote $out" >&2
}

run_calendar() {
	local out="$REPO/testdata/golden/calendar/cases.json"
	common_env
	echo ">> recording calendar goldens" >&2
	(cd "$HA_CORE" && "$VENV/bin/python" "$HERE/calendar_cases.py" "$out") >"$TMP/calendar.log" 2>&1 || {
		tail -n 30 "$TMP/calendar.log" >&2
		echo "calendar failed; see $TMP/calendar.log" >&2
		exit 1
	}
	echo ">> wrote $out" >&2
}

run_energy_helpers() {
	local out="$REPO/testdata/golden/energy_helpers/cases.json"
	common_env
	echo ">> recording energy_helpers goldens" >&2
	(cd "$HA_CORE" && "$VENV/bin/python" "$HERE/energy_helpers_cases.py" "$out") >"$TMP/energy_helpers.log" 2>&1 || {
		tail -n 30 "$TMP/energy_helpers.log" >&2
		echo "energy_helpers failed; see $TMP/energy_helpers.log" >&2
		exit 1
	}
	echo ">> wrote $out" >&2
}

run_sensor_helpers() {
	local out="$REPO/testdata/golden/sensor_helpers/cases.json"
	common_env
	echo ">> recording sensor_helpers goldens" >&2
	(cd "$HA_CORE" && "$VENV/bin/python" "$HERE/sensor_helpers_cases.py" "$out") >"$TMP/sensor_helpers.log" 2>&1 || {
		tail -n 30 "$TMP/sensor_helpers.log" >&2
		echo "sensor_helpers failed; see $TMP/sensor_helpers.log" >&2
		exit 1
	}
	echo ">> wrote $out" >&2
}

run_virtual_device_helpers() {
	local out="$REPO/testdata/golden/virtual_device_helpers/cases.json"
	common_env
	echo ">> recording virtual_device_helpers goldens" >&2
	(cd "$HA_CORE" && "$VENV/bin/python" "$HERE/virtual_device_helpers_cases.py" "$out") >"$TMP/virtual_device_helpers.log" 2>&1 || {
		tail -n 30 "$TMP/virtual_device_helpers.log" >&2
		echo "virtual_device_helpers failed; see $TMP/virtual_device_helpers.log" >&2
		exit 1
	}
	echo ">> wrote $out" >&2
}

run_scripting_helpers() {
	local out="$REPO/testdata/golden/scripting_helpers/cases.json"
	common_env
	echo ">> recording scripting_helpers goldens" >&2
	(cd "$HA_CORE" && "$VENV/bin/python" "$HERE/scripting_helpers_cases.py" "$out") >"$TMP/scripting_helpers.log" 2>&1 || {
		tail -n 30 "$TMP/scripting_helpers.log" >&2
		echo "scripting_helpers failed; see $TMP/scripting_helpers.log" >&2
		exit 1
	}
	echo ">> wrote $out" >&2
}

run_homekit_controller() {
	local out="$REPO/testdata/golden/homekit_controller"
	common_env
	mkdir -p "$out"
	echo ">> recording homekit_controller_cases" >&2
	(cd "$HA_CORE" && "$VENV/bin/python" "$HERE/homekit_controller_cases.py" "$out/platforms.json") \
		>"$TMP/homekit_controller.log" 2>&1 || {
		tail -n 30 "$TMP/homekit_controller.log" >&2
		echo "homekit_controller_cases failed; see $TMP/homekit_controller.log" >&2
		return 1
	}
}

case "${1:-}" in
template) ensure_venv && run_template ;;
storage) ensure_venv && run_storage ;;
entity) ensure_venv && run_entity ;;
schema) ensure_venv && run_schema ;;
platform) ensure_venv && run_platform "${2:-}" ;;
core) ensure_venv && run_core ;;
config) ensure_venv && run_config ;;
templates) ensure_venv && run_templates ;;
script) ensure_venv && run_script ;;
automation) ensure_venv && run_automation ;;
blueprint) ensure_venv && run_blueprint ;;
scene) ensure_venv && run_scene ;;
trace) ensure_venv && run_trace ;;
device_automation) ensure_venv && run_device_automation ;;
http) ensure_venv && run_http ;;
auth) ensure_venv && run_auth ;;
ws) ensure_venv && run_ws ;;
onboarding) ensure_venv && run_onboarding ;;
rest) ensure_venv && run_rest ;;
browser) ensure_venv && run_browser ;;
browser-hago) ensure_venv && run_browser_hago ;;
exitcheck) ensure_venv && run_exitcheck "${2:-}" ;;
mqtt-exitcheck) ensure_venv && run_mqtt_exitcheck "${2:-}" "${3:-}" "${4:-}" ;;
configentries) ensure_venv && run_configentries ;;
flow) ensure_venv && run_flow ;;
mqtt) ensure_venv && run_mqtt ;;
esphome) ensure_venv && run_esphome ;;
zwave_js) ensure_venv && run_zwave_js ;;
zwave_js_discovery) ensure_venv && run_zwave_js_discovery ;;
mobile_app) ensure_venv && run_mobile_app ;;
backup) ensure_venv && run_backup ;;
backup-interop) ensure_venv && run_backup_interop ;;
recorder) ensure_venv && run_recorder "${2:-}" ;;
recorder-interop) ensure_venv && run_recorder_interop "${2:-}" ;;
statistics) ensure_venv && run_statistics "${2:-}" ;;
energy) ensure_venv && run_energy "${2:-}" ;;
prometheus) ensure_venv && run_prometheus ;;
calendar) ensure_venv && run_calendar ;;
energy_helpers) ensure_venv && run_energy_helpers ;;
sensor_helpers) ensure_venv && run_sensor_helpers ;;
virtual_device_helpers) ensure_venv && run_virtual_device_helpers ;;
scripting_helpers) ensure_venv && run_scripting_helpers ;;
homekit_controller) ensure_venv && run_homekit_controller ;;
all) ensure_venv && run_template && run_storage && run_entity && run_schema && run_platform && run_core && run_config && run_templates && run_http && run_auth && run_ws && run_onboarding && run_rest && run_browser && run_exitcheck && run_configentries && run_flow && run_mqtt && run_esphome && run_zwave_js && run_zwave_js_discovery && run_mobile_app && run_backup && run_script && run_automation && run_blueprint && run_scene && run_trace && run_device_automation && run_recorder && run_prometheus && run_calendar && run_energy_helpers && run_sensor_helpers && run_virtual_device_helpers && run_scripting_helpers && run_homekit_controller ;;
*)
	echo "usage: $0 {template|storage|entity|schema|platform [domain]|core|config|templates|http|auth|ws|onboarding|rest|browser|browser-hago|exitcheck [dir]|mqtt-exitcheck [dir snap broker]|configentries|flow|mqtt|esphome|zwave_js|zwave_js_discovery|mobile_app|backup|backup-interop|recorder [mariadb url]|recorder-interop [mariadb url]|statistics [mariadb url]|energy [mariadb url]|script|automation|blueprint|scene|trace|device_automation|all}" >&2
	exit 2
	;;
esac
