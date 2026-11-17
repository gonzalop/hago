import json
from datetime import datetime, timedelta, date, timezone, UTC
from zoneinfo import ZoneInfo
out = {"strftime": [], "strptime": [], "repr": [], "delta": []}
pac = ZoneInfo("US/Pacific"); ams = ZoneInfo("Europe/Amsterdam")
dts = [datetime(2026, 6, 15, 12, 34, 56, 789012, tzinfo=UTC), datetime(2026, 1, 5, 7, 8, 9), datetime(2021, 11, 7, 1, 30, tzinfo=pac), datetime(2021, 11, 7, 1, 30, tzinfo=pac, fold=1),
       datetime(2021, 3, 28, 2, 30, tzinfo=ams), datetime(2024, 2, 29, 0, 0, tzinfo=timezone(timedelta(hours=5, minutes=30))), datetime(1999, 12, 31, 23, 59, 59, tzinfo=timezone(timedelta(hours=-3)))]
fmts = ["%Y-%m-%d %H:%M:%S", "%a %A %b %B %c", "%d %e %j %U %W %w %u %V %G %g", "%I:%M %p %l %k", "%x %X %D %T %R %F", "%z %:z %Z", "%f %y %C", "%-d/%-m %-H:%-M %_d %^a %#p %10Y %%", "%s"]
for d in dts:
    out["repr"].append({"iso": d.isoformat(), "repr": repr(d), "str": str(d), "off": d.utcoffset().total_seconds() if d.tzinfo else None, "ts": d.timestamp() if d.tzinfo else None,
                        "tzname": d.tzname(), "y": d.year, "m": d.month, "d": d.day, "H": d.hour, "M": d.minute, "S": d.second, "us": d.microsecond, "fold": d.fold, "tzkey": getattr(d.tzinfo, "key", None), "tzoff": (d.tzinfo.utcoffset(None).total_seconds() if isinstance(d.tzinfo, timezone) else None), "utc": d.tzinfo is UTC})
    for f in fmts:
        if f == "%s" and d.tzinfo is None: continue
        out["strftime"].append({"iso": d.isoformat(), "fold": d.fold, "tzkey": getattr(d.tzinfo, "key", None), "fmt": f, "out": d.strftime(f), "utc": d.tzinfo is UTC, "tzoff": (d.tzinfo.utcoffset(None).total_seconds() if isinstance(d.tzinfo, timezone) else None)})
for s, f in [("2026-06-15 12:34:56", "%Y-%m-%d %H:%M:%S"), ("15/06/26 1:02 PM", "%d/%m/%y %I:%M %p"), ("2026-06-15T12:34:56.5+02:00", "%Y-%m-%dT%H:%M:%S.%f%z"), ("Mon Jun 15 2026", "%a %b %d %Y"), ("june 5, 1999", "%B %d, %Y"),
             ("2026-06-15 12:34", "%Y-%m-%d %H:%M:%S"), ("2026-06-15 12:34:56 extra", "%Y-%m-%d %H:%M:%S"), ("12:00 am", "%I:%M %p"), ("2026 100", "%Y %j"), ("2026-02-30", "%Y-%m-%d"), ("20260615", "%Y%m%d"), ("1/2/2026", "%m/%d/%Y"),
             ("2026-06-15 12:34:56Z", "%Y-%m-%d %H:%M:%S%z"), ("2026-06-15   12:34", "%Y-%m-%d %H:%M"), ("x", "%Q"), ("2026-06-15 12:34:56 UTC", "%Y-%m-%d %H:%M:%S %Z")]:
    try:
        r = datetime.strptime(s, f); out["strptime"].append({"s": s, "f": f, "repr": repr(r)})
    except ValueError as e:
        out["strptime"].append({"s": s, "f": f, "err": str(e)})
for td in [timedelta(0), timedelta(days=1, seconds=7384, microseconds=5), timedelta(seconds=-1), timedelta(days=-3, hours=5), timedelta(minutes=90), timedelta(microseconds=1), timedelta(weeks=3)]:
    out["delta"].append({"us": td // timedelta(microseconds=1), "repr": repr(td), "str": str(td), "days": td.days, "seconds": td.seconds, "micro": td.microseconds, "total": td.total_seconds(), "half": repr(td / 2), "times": repr(td * 1.5)})
a = datetime(2021, 11, 7, 0, 30, tzinfo=pac)
out["arith"] = {"plus_2h": repr(a + timedelta(hours=2)), "diff_same_tz": repr(datetime(2021, 11, 7, 3, 0, tzinfo=pac) - a), "diff_utc": repr(datetime(2021, 11, 7, 11, 0, tzinfo=UTC) - a), "astz": repr(a.astimezone(UTC)), "date": repr(a.date()), "eq_cross": datetime(2021, 11, 7, 7, 30, tzinfo=UTC) == a}
print(json.dumps(out))
