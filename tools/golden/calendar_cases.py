"""Record differential golden cases from real Home Assistant's calendar + local_calendar."""

import asyncio
import dataclasses
import datetime as dt
import json
import pathlib
import sys
import tempfile
from contextlib import ExitStack, contextmanager
from unittest.mock import patch
from zoneinfo import ZoneInfo

from homeassistant import bootstrap, config_entries, loader
from homeassistant.components import calendar as cal_comp
from homeassistant.components.calendar import entity as cal_entity
from homeassistant.components.calendar.helper import api_event_dict_factory
from homeassistant.components.local_calendar import const as lc_const
from homeassistant.core import HomeAssistant
from homeassistant.util import dt as dt_util

TZ_NAME = "America/Los_Angeles"
TZ = ZoneInfo(TZ_NAME)
FROZEN_NOW = dt.datetime(2026, 6, 15, 10, 0, 0, tzinfo=TZ)


@contextmanager
def _frozen_time():
    with ExitStack() as stack:
        stack.enter_context(patch.object(dt_util, "now", return_value=FROZEN_NOW))
        stack.enter_context(
            patch.object(dt_util, "utcnow", return_value=FROZEN_NOW.astimezone(dt.UTC))
        )
        stack.enter_context(
            patch.object(
                cal_entity,
                "async_track_point_in_time",
                side_effect=lambda hass, action, point: (lambda: None),
            )
        )
        yield

IMPORTED_ICS = (
    "BEGIN:VCALENDAR\r\n"
    "VERSION:2.0\r\n"
    "PRODID:-//test//imported 1.0//EN\r\n"
    "BEGIN:VEVENT\r\n"
    "UID:imp-confirmed\r\n"
    "DTSTART:20260615T093000\r\n"
    "DURATION:PT1H30M\r\n"
    "SUMMARY:Standup\\, Team\\; Daily\r\n"
    "DESCRIPTION:Line one\\nLine two with a very long folded\r\n"
    "  continuation text\r\n"
    "LOCATION:Room A\\, Floor 2\r\n"
    "STATUS:CONFIRMED\r\n"
    "END:VEVENT\r\n"
    "BEGIN:VEVENT\r\n"
    "UID:imp-tentative\r\n"
    "DTSTART;VALUE=DATE:20260616\r\n"
    "DTEND;VALUE=DATE:20260617\r\n"
    "SUMMARY:Tentative Offsite\r\n"
    "STATUS:TENTATIVE\r\n"
    "END:VEVENT\r\n"
    "BEGIN:VEVENT\r\n"
    "UID:imp-cancelled\r\n"
    "DTSTART:20260615T120000\r\n"
    "DTEND:20260615T130000\r\n"
    "SUMMARY:Cancelled Lunch\r\n"
    "STATUS:CANCELLED\r\n"
    "END:VEVENT\r\n"
    "BEGIN:VEVENT\r\n"
    "UID:imp-recur\r\n"
    "DTSTART:20260617T140000\r\n"
    "DTEND:20260617T150000\r\n"
    "SUMMARY:Sync\r\n"
    "RRULE:FREQ=DAILY;COUNT=4\r\n"
    "EXDATE:20260618T140000\r\n"
    "END:VEVENT\r\n"
    "BEGIN:VEVENT\r\n"
    "UID:imp-recur\r\n"
    "RECURRENCE-ID:20260619T140000\r\n"
    "DTSTART:20260619T160000\r\n"
    "DTEND:20260619T170000\r\n"
    "SUMMARY:Sync Moved\r\n"
    "END:VEVENT\r\n"
    "END:VCALENDAR\r\n"
)


def _snapshot_state(hass: HomeAssistant, entity_id: str) -> dict:
    st = hass.states.get(entity_id)
    if st is None:
        return {"missing": True}
    return {"state": st.state, "attributes": dict(st.attributes)}


def _strip_uid(ev: dict) -> dict:
    """Copy an API event dict, normalizing random UIDs to stable labels if needed."""
    return dict(ev)


async def _new_hass(cfg_dir: pathlib.Path) -> HomeAssistant:
    hass = HomeAssistant(str(cfg_dir))
    await hass.config.async_set_time_zone(TZ_NAME)
    loader.async_setup(hass)
    hass.config_entries = config_entries.ConfigEntries(hass, {})
    await bootstrap.async_load_base_functionality(hass)
    # Register minimal http/frontend stubs needed by calendar.async_setup.
    class _FakeHTTP:
        def register_view(self, view):
            pass

    hass.http = _FakeHTTP()  # type: ignore[assignment]
    hass.config.components.update({"http", "frontend", "file_upload", "websocket_api"})
    return hass


async def _setup_local_calendar(
    hass: HomeAssistant, entry_id: str, name: str, storage_key: str
) -> str:
    with patch("homeassistant.components.frontend.async_register_built_in_panel"):
        if cal_comp.DATA_COMPONENT not in hass.data:
            assert await cal_comp.async_setup(hass, {})
    entry = config_entries.ConfigEntry(
        version=1,
        minor_version=1,
        domain=lc_const.DOMAIN,
        title=name,
        data={
            lc_const.CONF_CALENDAR_NAME: name,
            lc_const.CONF_STORAGE_KEY: storage_key,
        },
        source="user",
        entry_id=entry_id,
        discovery_keys={},
        options={},
        subentries_data=(),
        unique_id=None,
    )
    hass.config_entries._entries[entry.entry_id] = entry
    assert await hass.config_entries.async_setup(entry.entry_id)
    await hass.async_block_till_done()
    return f"calendar.{storage_key}"


async def _call_get_events(hass: HomeAssistant, entity_id: str, data: dict) -> dict:
    try:
        res = await hass.services.async_call(
            "calendar",
            "get_events",
            {"entity_id": entity_id, **data},
            blocking=True,
            return_response=True,
        )
        return {"ok": True, "response": res}
    except Exception as err:
        return {"ok": False, "error": str(err)}


async def _call_create_event(hass: HomeAssistant, entity_id: str, data: dict) -> dict:
    try:
        await hass.services.async_call(
            "calendar",
            "create_event",
            {"entity_id": entity_id, **data},
            blocking=True,
        )
        await hass.async_block_till_done()
        return {"ok": True}
    except Exception as err:
        return {"ok": False, "error": str(err)}


async def _run_basic_case() -> dict:
    with tempfile.TemporaryDirectory() as td:
        cfg_dir = pathlib.Path(td)
        (cfg_dir / ".storage").mkdir()
        with _frozen_time():
            hass = await _new_hass(cfg_dir)
            eid = await _setup_local_calendar(hass, "lc1", "Personal", "personal")

            steps = []
            steps.append({"op": "initial_state", "state": _snapshot_state(hass, eid)})

            # 1. Create currently active timed event.
            r = await _call_create_event(
                hass,
                eid,
                {
                    "summary": "Morning Standup",
                    "description": "Daily sync",
                    "location": "Room 1",
                    "start_date_time": "2026-06-15 09:30:00",
                    "end_date_time": "2026-06-15 11:00:00",
                },
            )
            steps.append(
                {
                    "op": "create_active_timed",
                    "result": r,
                    "state": _snapshot_state(hass, eid),
                }
            )

            # 2. Create all-day event tomorrow.
            r = await _call_create_event(
                hass,
                eid,
                {
                    "summary": "Company Holiday",
                    "start_date": "2026-06-16",
                    "end_date": "2026-06-17",
                },
            )
            steps.append({"op": "create_all_day", "result": r})

            # 3. Create event using in.days and in.weeks.
            r = await _call_create_event(
                hass,
                eid,
                {"summary": "In 3 Days", "in": {"days": 3}},
            )
            steps.append({"op": "create_in_days", "result": r})

            r = await _call_create_event(
                hass,
                eid,
                {"summary": "In 1 Week", "in": {"weeks": 1}},
            )
            steps.append({"op": "create_in_weeks", "result": r})

            # 4. Query get_events with start_date_time + end_date_time.
            r = await _call_get_events(
                hass,
                eid,
                {
                    "start_date_time": "2026-06-15 00:00:00",
                    "end_date_time": "2026-06-25 00:00:00",
                },
            )
            steps.append({"op": "get_events_range", "result": r})

            # 5. Query get_events with default start (now) + duration.
            r = await _call_get_events(
                hass,
                eid,
                {"duration": {"hours": 36}},
            )
            steps.append({"op": "get_events_duration", "result": r})

            # 6. Validation error cases.
            bad_creates = [
                ("missing_time", {"summary": "Bad"}),
                (
                    "both_date_and_dt",
                    {
                        "summary": "Bad",
                        "start_date": "2026-06-16",
                        "end_date": "2026-06-17",
                        "start_date_time": "2026-06-16 10:00:00",
                        "end_date_time": "2026-06-16 11:00:00",
                    },
                ),
                (
                    "zero_duration_date",
                    {
                        "summary": "Bad",
                        "start_date": "2026-06-16",
                        "end_date": "2026-06-16",
                    },
                ),
                (
                    "end_before_start_dt",
                    {
                        "summary": "Bad",
                        "start_date_time": "2026-06-16 11:00:00",
                        "end_date_time": "2026-06-16 10:00:00",
                    },
                ),
            ]
            for label, payload in bad_creates:
                r = await _call_create_event(hass, eid, payload)
                steps.append({"op": f"bad_create_{label}", "ok": r["ok"]})

            bad_gets = [
                ("missing_end_and_dur", {}),
                (
                    "both_end_and_dur",
                    {
                        "end_date_time": "2026-06-16 10:00:00",
                        "duration": {"hours": 1},
                    },
                ),
                (
                    "end_before_start",
                    {
                        "start_date_time": "2026-06-16 12:00:00",
                        "end_date_time": "2026-06-16 10:00:00",
                    },
                ),
            ]
            for label, payload in bad_gets:
                r = await _call_get_events(hass, eid, payload)
                steps.append({"op": f"bad_get_{label}", "ok": r["ok"]})

            await hass.async_stop()
            return {"name": "basic_events_and_states", "steps": steps}


async def _run_recurring_case() -> dict:
    with tempfile.TemporaryDirectory() as td:
        cfg_dir = pathlib.Path(td)
        (cfg_dir / ".storage").mkdir()
        with _frozen_time():
            hass = await _new_hass(cfg_dir)
            eid = await _setup_local_calendar(hass, "lc2", "Recurring", "recurring")
            entity = hass.data[cal_comp.DATA_COMPONENT].get_entity(eid)
            assert entity is not None

            steps = []

            # Daily recurring (4 times).
            await entity.async_create_event(
                summary="Daily Check",
                dtstart=dt.datetime(2026, 6, 15, 14, 0, 0, tzinfo=TZ),
                dtend=dt.datetime(2026, 6, 15, 14, 30, 0, tzinfo=TZ),
                rrule="FREQ=DAILY;COUNT=4",
            )
            # Weekly MO,WE,FR (5 times).
            await entity.async_create_event(
                summary="MWF Workout",
                dtstart=dt.datetime(2026, 6, 15, 7, 0, 0, tzinfo=TZ),
                dtend=dt.datetime(2026, 6, 15, 8, 0, 0, tzinfo=TZ),
                rrule="FREQ=WEEKLY;BYDAY=MO,WE,FR;COUNT=5",
            )
            # Monthly on the 15th (3 times).
            await entity.async_create_event(
                summary="Payday",
                dtstart=dt.date(2026, 6, 15),
                dtend=dt.date(2026, 6, 16),
                rrule="FREQ=MONTHLY;COUNT=3",
            )

            r = await _call_get_events(
                hass,
                eid,
                {
                    "start_date_time": "2026-06-15 00:00:00",
                    "end_date_time": "2026-09-01 00:00:00",
                },
            )
            steps.append({"op": "after_create_recurring", "result": r})

            # Find UID and recurrence_id of Daily Check's 2nd and 3rd instances.
            raw_events = await entity.async_get_events(
                hass,
                dt.datetime(2026, 6, 15, 0, 0, 0, tzinfo=TZ),
                dt.datetime(2026, 6, 20, 0, 0, 0, tzinfo=TZ),
            )
            daily_events = [e for e in raw_events if e.summary == "Daily Check"]
            daily_uid = daily_events[0].uid
            second_rec = daily_events[1].recurrence_id
            third_rec = daily_events[2].recurrence_id

            # Edit single instance (2nd occurrence).
            await entity.async_update_event(
                daily_uid,
                {
                    "summary": "Daily Check Special",
                    "dtstart": dt.datetime(2026, 6, 16, 15, 0, 0, tzinfo=TZ),
                    "dtend": dt.datetime(2026, 6, 16, 15, 45, 0, tzinfo=TZ),
                },
                recurrence_id=second_rec,
            )
            r = await _call_get_events(
                hass,
                eid,
                {
                    "start_date_time": "2026-06-15 00:00:00",
                    "end_date_time": "2026-06-20 00:00:00",
                },
            )
            steps.append({"op": "after_edit_single", "result": r})

            # Delete THISANDFUTURE from 3rd occurrence.
            await entity.async_delete_event(
                daily_uid,
                recurrence_id=third_rec,
                recurrence_range="THISANDFUTURE",
            )
            r = await _call_get_events(
                hass,
                eid,
                {
                    "start_date_time": "2026-06-15 00:00:00",
                    "end_date_time": "2026-06-20 00:00:00",
                },
            )
            steps.append({"op": "after_delete_this_and_future", "result": r})

            # Delete single instance from MWF Workout (2nd occurrence: Wed June 17).
            mwf_events = [e for e in raw_events if e.summary == "MWF Workout"]
            await entity.async_delete_event(
                mwf_events[0].uid,
                recurrence_id=mwf_events[1].recurrence_id,
            )
            r = await _call_get_events(
                hass,
                eid,
                {
                    "start_date_time": "2026-06-15 00:00:00",
                    "end_date_time": "2026-06-26 00:00:00",
                },
            )
            steps.append({"op": "after_delete_single_mwf", "result": r})

            # Edit THISANDFUTURE on Payday (2nd occurrence: July 15 -> July 16).
            payday_events = [
                e
                for e in await entity.async_get_events(
                    hass,
                    dt.datetime(2026, 6, 15, 0, 0, 0, tzinfo=TZ),
                    dt.datetime(2026, 9, 1, 0, 0, 0, tzinfo=TZ),
                )
                if e.summary == "Payday"
            ]
            await entity.async_update_event(
                payday_events[0].uid,
                {
                    "summary": "Payday Shifted",
                    "dtstart": dt.date(2026, 7, 16),
                    "dtend": dt.date(2026, 7, 17),
                    "rrule": "FREQ=MONTHLY;UNTIL=20260831",
                },
                recurrence_id=payday_events[1].recurrence_id,
                recurrence_range="THISANDFUTURE",
            )
            r = await _call_get_events(
                hass,
                eid,
                {
                    "start_date_time": "2026-06-15 00:00:00",
                    "end_date_time": "2026-09-01 00:00:00",
                },
            )
            steps.append({"op": "after_edit_this_and_future", "result": r})

            await hass.async_stop()
            return {"name": "recurring_rrule_and_edits", "steps": steps}


async def _run_imported_ics_case() -> dict:
    with tempfile.TemporaryDirectory() as td:
        cfg_dir = pathlib.Path(td)
        storage = cfg_dir / ".storage"
        storage.mkdir()
        (storage / "local_calendar.imported.ics").write_text(IMPORTED_ICS, encoding="utf-8")

        with _frozen_time():
            hass = await _new_hass(cfg_dir)
            eid = await _setup_local_calendar(hass, "lc3", "Imported", "imported")
            entity = hass.data[cal_comp.DATA_COMPONENT].get_entity(eid)
            assert entity is not None

            st = _snapshot_state(hass, eid)
            svc = await _call_get_events(
                hass,
                eid,
                {
                    "start_date_time": "2026-06-15 00:00:00",
                    "end_date_time": "2026-06-22 00:00:00",
                },
            )
            raw_events = await entity.async_get_events(
                hass,
                dt.datetime(2026, 6, 15, 0, 0, 0, tzinfo=TZ),
                dt.datetime(2026, 6, 22, 0, 0, 0, tzinfo=TZ),
            )
            api_events = [
                dataclasses.asdict(ev, dict_factory=api_event_dict_factory)
                for ev in raw_events
            ]

            await hass.async_stop()
            return {
                "name": "ics_import_and_status",
                "ics": IMPORTED_ICS,
                "state": st,
                "service_get_events": svc,
                "api_events": api_events,
            }


async def main() -> None:
    out_path = pathlib.Path(sys.argv[1])
    out_path.parent.mkdir(parents=True, exist_ok=True)
    cases = [
        await _run_basic_case(),
        await _run_recurring_case(),
        await _run_imported_ics_case(),
    ]
    payload = {
        "timezone": TZ_NAME,
        "frozen_now": FROZEN_NOW.isoformat(),
        "cases": cases,
    }
    out_path.write_text(json.dumps(payload, indent=2) + "\n", encoding="utf-8")


if __name__ == "__main__":
    asyncio.run(main())
