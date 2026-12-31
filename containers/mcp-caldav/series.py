"""Changes to one calendar file, which holds an event and, if it repeats, its whole series.

A series is one main event with a rule, a list of skipped dates (EXDATE), and a separate
event for each date that differs from the rule, marked with the original date
(RECURRENCE-ID). A change to the series has to keep all of these in step.
"""

import re
import uuid
from copy import deepcopy
from datetime import UTC, date, datetime, time, timedelta
from enum import StrEnum
from zoneinfo import ZoneInfo

import recurring_ical_events
from dateutil.rrule import rrulestr
from fastmcp.exceptions import ToolError
from icalendar import Alarm, Calendar, Event, vRecur

WEEKDAYS = ["MO", "TU", "WE", "TH", "FR", "SA", "SU"]
# The parts of a rule that name days, which a move to another day would contradict
DAY_PARTS = ("BYDAY", "BYMONTHDAY", "BYYEARDAY", "BYWEEKNO", "BYMONTH", "BYSETPOS")
TIME_PARTS = ("BYHOUR", "BYMINUTE", "BYSECOND")

Moment = date | datetime


class Refused(ToolError):
    """Why a change can't be made, worded for the agent."""


class Scope(StrEnum):
    this = "this"
    later = "later"
    all = "all"


def is_day(moment: Moment) -> bool:
    return not isinstance(moment, datetime)


def main_event(file: Calendar) -> Event | None:
    return next((e for e in file.walk("VEVENT") if "RECURRENCE-ID" not in e), None)


def exceptions(file: Calendar) -> list[Event]:
    return [e for e in file.walk("VEVENT") if "RECURRENCE-ID" in e]


def repeats(file: Calendar) -> bool:
    main = main_event(file)
    return main is None or "RRULE" in main or "RDATE" in main


def end_of(event: Event) -> Moment:
    if "DTEND" in event:
        return event["DTEND"].dt
    start = event["DTSTART"].dt
    if "DURATION" in event:
        return start + event["DURATION"].dt
    return start + timedelta(days=1) if is_day(start) else start


def occurrences(file: Calendar, start: Moment, end: Moment) -> list[Event]:
    return recurring_ical_events.of(file).between(start, end)


def guests(file: Calendar) -> bool:
    return any("ATTENDEE" in event for event in file.walk("VEVENT"))


def same(a: Moment, b: Moment) -> bool:
    """Whether two moments are equal, also when only one of them has a time zone."""
    if is_day(a) or is_day(b):
        return is_day(a) == is_day(b) and a == b
    if (a.tzinfo is None) != (b.tzinfo is None):
        return a.replace(tzinfo=None) == b.replace(tzinfo=None)
    return a == b


def set_time(event: Event, name: str, moment: Moment) -> None:
    event.pop(name, None)
    event.add(name, moment)


def listed(event: Event, name: str) -> list[Moment]:
    """The dates in EXDATE or RDATE, which can be one property or several."""
    value = event.get(name, [])
    values = value if isinstance(value, list) else [value]
    dates = [item.dt for group in values for item in group.dts]
    if any(isinstance(item, tuple) for item in dates):
        raise Refused("This series lists periods, which this tool can't change.")
    return dates


def set_listed(event: Event, name: str, moments: list[Moment]) -> None:
    event.pop(name, None)
    for moment in moments:
        event.add(name, moment)


def touch(file: Calendar) -> None:
    """Marks every event as changed, so that other calendar programs take the new version."""
    now = datetime.now(UTC).replace(microsecond=0)
    for event in file.walk("VEVENT"):
        set_time(event, "DTSTAMP", now)
        set_time(event, "LAST-MODIFIED", now)
        sequence = int(event.pop("SEQUENCE", 0))
        event.add("SEQUENCE", sequence + 1)


def rule_dates(event: Event):
    """The dates that the rule gives, in order and without a time zone."""
    start = event["DTSTART"].dt
    if is_day(start):
        naive = datetime.combine(start, time())
    else:
        naive = start.replace(tzinfo=None)
    rule = event["RRULE"]
    if isinstance(rule, list):
        raise Refused("This series has several rules, which this tool can't change.")
    rule = deepcopy(rule)
    if "UNTIL" in rule:
        until = rule["UNTIL"][0]
        if is_day(until):
            until = datetime.combine(until, time.max.replace(microsecond=0))
        elif until.tzinfo and not is_day(start) and start.tzinfo:
            until = until.astimezone(start.tzinfo)
        rule["UNTIL"] = [until.replace(tzinfo=None)]
    return rrulestr(rule.to_ical().decode(), dtstart=naive)


def like(naive: datetime, start: Moment) -> Moment:
    """A date from `rule_dates` in the form of the series' start."""
    return naive.date() if is_day(start) else naive.replace(tzinfo=start.tzinfo)


def plain(moment: Moment) -> datetime:
    return datetime.combine(moment, time()) if is_day(moment) else moment.replace(tzinfo=None)


def parse_rule(text: str, start: Moment, zone: ZoneInfo) -> vRecur:
    text = text.strip().removeprefix("RRULE:")
    if not re.fullmatch(r"[A-Za-z0-9=;,+-]+", text):
        raise Refused("The repeat must be a rule such as FREQ=MONTHLY;BYDAY=2SA.")
    try:
        rule = vRecur.from_ical(text)
        frequency = rule["FREQ"][0]
    except (ValueError, KeyError, IndexError) as problem:
        raise Refused("The repeat must be a rule such as FREQ=MONTHLY;BYDAY=2SA.") from problem
    if frequency not in ("DAILY", "WEEKLY", "MONTHLY", "YEARLY"):
        raise Refused("An event can repeat daily, weekly, monthly or yearly.")
    if "UNTIL" in rule:
        set_until(rule, rule["UNTIL"][0], start, zone)
    return rule


def set_until(rule: vRecur, until: Moment, start: Moment, zone: ZoneInfo) -> None:
    """UNTIL has to have the form of the start: a day, or a time in UTC."""
    if is_day(start):
        until = until if is_day(until) else until.date()
    else:
        if is_day(until):
            until = datetime.combine(until, time(23, 59, 59))
        if start.tzinfo is None:
            until = until.replace(tzinfo=None)
        elif until.tzinfo is None:
            until = until.replace(tzinfo=start.tzinfo or zone)
        if until.tzinfo:
            until = until.astimezone(UTC)
    rule["UNTIL"] = [until]


def first_date(event: Event) -> Moment:
    try:
        first = next(iter(rule_dates(event)), None)
    except (ValueError, TypeError) as problem:
        raise Refused(f"The repeat isn't valid: {problem}") from problem
    if first is None:
        raise Refused("With this repeat, the event would have no dates.")
    return like(first, event["DTSTART"].dt)


def set_alerts(event: Event, minutes: list[int]) -> None:
    """Replaces the alerts that a calendar shows. Alerts that send an email stay."""
    event.subcomponents = [
        part
        for part in event.subcomponents
        if part.name != "VALARM" or str(part.get("ACTION")).upper() == "EMAIL"
    ]
    for before in minutes:
        alarm = Alarm()
        alarm.add("ACTION", "DISPLAY")
        alarm.add("DESCRIPTION", str(event.get("SUMMARY", "Event")))
        alarm.add("TRIGGER", timedelta(minutes=-before))
        event.add_component(alarm)


def set_details(event: Event, details: dict) -> None:
    """Sets the title and so on. An empty text removes the field."""
    for name in ("SUMMARY", "LOCATION", "DESCRIPTION"):
        if (value := details.get(name)) is not None:
            event.pop(name, None)
            if value:
                event.add(name, value)
    if (free := details.get("FREE")) is not None:
        event.pop("TRANSP", None)
        event.add("TRANSP", "TRANSPARENT" if free else "OPAQUE")
    if (alerts := details.get("ALERTS")) is not None:
        set_alerts(event, alerts)


def new_file(start: Moment, end: Moment, details: dict, repeat: str | None, zone: ZoneInfo):
    if end < start or (is_day(start) and end == start):
        raise Refused("The event ends before it starts.")
    event = Event()
    event.add("UID", str(uuid.uuid4()))
    event.add("DTSTART", start)
    event.add("DTEND", end)
    set_details(event, details)
    if repeat:
        event.add("RRULE", parse_rule(repeat, start, zone))
        if not same(first := first_date(event), start):
            raise Refused(f"The start doesn't fit the repeat. The first fitting one is {first}.")
    file = Calendar()
    file.add("PRODID", "-//mcp-caldav//mcp-caldav//EN")
    file.add("VERSION", "2.0")
    file.add_component(event)
    touch(file)
    file.add_missing_timezones()
    return file


def find(file: Calendar, occurrence: Moment) -> tuple[Event | None, Event]:
    """The exception for a date, if there is one, and the event as it is on that date."""
    for event in exceptions(file):
        if same(event["RECURRENCE-ID"].dt, occurrence):
            return event, event
    day = occurrence if is_day(occurrence) else occurrence.date()
    around = occurrences(file, day - timedelta(days=2), day + timedelta(days=3))
    for event in around:
        if same(event["RECURRENCE-ID"].dt, occurrence):
            return None, event
    raise Refused("The series has no such date. Find the event again to get its dates.")


def change(
    file: Calendar,
    which: Scope,
    occurrence: Moment | None,
    start: Moment | None,
    end: Moment | None,
    details: dict,
    repeat: str | None,
    zone: ZoneInfo,
) -> list[Calendar]:
    """Returns the files to save: the changed one and, if it was split, the new second half."""
    file = deepcopy(file)
    sample = file.walk("VEVENT")[0]["DTSTART"].dt
    if not is_day(sample) and sample.tzinfo is None:
        # An event without a time zone keeps having none
        start, end = (m if m is None or is_day(m) else m.replace(tzinfo=None) for m in (start, end))
    if not repeats(file):
        main = main_event(file)
        change_time(main, main, start, end)
        set_details(main, details)
        if repeat:
            main.add("RRULE", parse_rule(repeat, main["DTSTART"].dt, zone))
            if not same(first := first_date(main), main["DTSTART"].dt):
                raise Refused(f"The start doesn't fit the repeat. The first one is {first}.")
        return finish(file)

    if occurrence is None:
        raise Refused("This event repeats, so name the date (`occurrence`) that you mean.")
    exception, current = find(file, occurrence)

    if which is Scope.this:
        if repeat is not None:
            raise Refused("One date can't have its own repeat. Use `later` or `all`.")
        if exception is None:
            exception = one_date(main_event(file), current)
            file.add_component(exception)
        change_time(exception, exception, start, end)
        set_details(exception, details)
        return finish(file)

    main = need_main(file)
    if which is Scope.later and not is_first(main, occurrence):
        file, rest = split(file, occurrence, zone)
        change_series(rest, current, start, end, details, repeat, zone)
        return [*finish(file), *finish(rest)]
    change_series(file, current, start, end, details, repeat, zone)
    return finish(file)


def delete(
    file: Calendar, which: Scope, occurrence: Moment | None, zone: ZoneInfo
) -> Calendar | None:
    """Returns the file to save, or nothing if the whole file has to go."""
    file = deepcopy(file)
    if not repeats(file) or which is Scope.all:
        return None
    if occurrence is None:
        raise Refused("This event repeats, so name the date (`occurrence`) that you mean.")
    exception, _ = find(file, occurrence)
    main = main_event(file)
    if which is Scope.this:
        if exception is not None:
            file.subcomponents.remove(exception)
        if main is None:
            return finish(file)[0] if exceptions(file) else None
        set_listed(main, "EXDATE", [*listed(main, "EXDATE"), original(main, occurrence)])
    else:
        main = need_main(file)
        if is_first(main, occurrence):
            return None
        file, _ = split(file, occurrence, zone)
    return finish(file)[0] if has_dates(file) else None


def finish(file: Calendar) -> list[Calendar]:
    touch(file)
    file.add_missing_timezones()
    return [file]


def need_main(file: Calendar) -> Event:
    main = main_event(file)
    if main is None or "RRULE" not in main:
        raise Refused("This series has no rule, so only single dates can be changed.")
    return main


def has_dates(file: Calendar) -> bool:
    return next(iter(recurring_ical_events.of(file).all()), None) is not None


def is_first(main: Event, occurrence: Moment) -> bool:
    return same(main["DTSTART"].dt, original(main, occurrence))


def original(main: Event, occurrence: Moment) -> Moment:
    """The date in the time zone of the series, as EXDATE and RECURRENCE-ID should have it."""
    start = main["DTSTART"].dt
    if is_day(start):
        return occurrence
    if start.tzinfo is None or occurrence.tzinfo is None:
        return occurrence.replace(tzinfo=start.tzinfo)
    return occurrence.astimezone(start.tzinfo)


def one_date(main: Event, current: Event) -> Event:
    event = deepcopy(main)
    for name in ("RRULE", "RDATE", "EXDATE", "EXRULE", "DURATION"):
        event.pop(name, None)
    set_time(event, "DTSTART", current["DTSTART"].dt)
    set_time(event, "DTEND", end_of(current))
    event.add("RECURRENCE-ID", original(main, current["RECURRENCE-ID"].dt))
    return event


def change_time(event: Event, current: Event, start: Moment | None, end: Moment | None) -> None:
    """Without a new end, the event stays as long as it was."""
    if start is None and end is None:
        return
    old_start, old_end = current["DTSTART"].dt, end_of(current)
    start = old_start if start is None else start
    if end is None:
        if is_day(start) != is_day(old_start):
            raise Refused("Give an end too when an event becomes all-day or gets a time.")
        end = start + (old_end - old_start)
    if is_day(start) != is_day(end):
        raise Refused("The start and the end must both be days, or both have a time.")
    if end < start or (is_day(start) and end == start):
        raise Refused("The event ends before it starts.")
    event.pop("DURATION", None)
    set_time(event, "DTSTART", start)
    set_time(event, "DTEND", end)


def split(file: Calendar, occurrence: Moment, zone: ZoneInfo) -> tuple[Calendar, Calendar]:
    """Ends the series before a date, and makes a second one that starts there."""
    rest = deepcopy(file)
    main, second = main_event(file), main_event(rest)
    start = main["DTSTART"].dt
    cut = original(main, occurrence)
    before = [day for day in rule_dates_before(main, cut)]

    rule = main["RRULE"]
    count = rule.pop("COUNT", None)
    last = cut - timedelta(days=1) if is_day(cut) else cut - timedelta(seconds=1)
    set_until(rule, last, start, zone)
    if count:
        second["RRULE"]["COUNT"] = [count[0] - len(before)]

    uid = str(uuid.uuid4())
    for event in rest.walk("VEVENT"):
        event.pop("UID")
        event.add("UID", uid)
    length = end_of(second) - start
    second.pop("DURATION", None)
    set_time(second, "DTSTART", cut)
    set_time(second, "DTEND", cut + length)

    for part, keep in ((file, lambda day: day < cut), (rest, lambda day: day >= cut)):
        event = main_event(part)
        for name in ("EXDATE", "RDATE"):
            if name in event:
                days = [original(event, day) for day in listed(event, name)]
                set_listed(event, name, [day for day in days if keep(day)])
        for exception in exceptions(part):
            if not keep(original(event, exception["RECURRENCE-ID"].dt)):
                part.subcomponents.remove(exception)
    return file, rest


def rule_dates_before(main: Event, cut: Moment) -> list[datetime]:
    days = []
    for day in rule_dates(main):
        if day >= plain(cut):
            break
        days.append(day)
    return days


def change_series(
    file: Calendar,
    current: Event,
    start: Moment | None,
    end: Moment | None,
    details: dict,
    repeat: str | None,
    zone: ZoneInfo,
) -> None:
    main = main_event(file)
    for event in file.walk("VEVENT"):
        set_details(event, details)

    old = main["DTSTART"].dt
    length = end_of(main) - old
    # The move is measured on the date that the agent named, and applied to all of them
    shift = timedelta()
    if start is not None:
        if is_day(start) != is_day(old):
            raise Refused("A series can't change between all-day and timed. Make a new one.")
        shift = plain(original(main, start)) - plain(original(main, current["RECURRENCE-ID"].dt))
    if end is not None:
        begin = current["DTSTART"].dt if start is None else start
        if is_day(end) != is_day(begin):
            raise Refused("The start and the end must both be days, or both have a time.")
        length = end - begin
        if length < timedelta() or (is_day(begin) and not length):
            raise Refused("The event ends before it starts.")

    if shift:
        move(file, main, shift, repeat)
    if repeat is not None:
        main.pop("RRULE")
        main.add("RRULE", parse_rule(repeat, main["DTSTART"].dt, zone))
        set_time(main, "DTSTART", first_date(main))
        drop_strays(file, main)
    main.pop("DURATION", None)
    set_time(main, "DTEND", add(main["DTSTART"].dt, length))


def add(moment: Moment, length: timedelta) -> Moment:
    if is_day(moment) or moment.tzinfo is None:
        return moment + length
    return (moment.astimezone(UTC) + length).astimezone(moment.tzinfo)


def move(file: Calendar, main: Event, shift: timedelta, repeat: str | None) -> None:
    """Moves the rule and everything that refers to its dates by the same time on the clock."""
    old = main["DTSTART"].dt
    rule = main["RRULE"]
    set_time(main, "DTSTART", old + shift)
    days = (plain(old + shift).date() - plain(old).date()).days
    if repeat is None:
        if any(part in rule for part in TIME_PARTS):
            raise Refused("This rule names times. Give the new `repeat` too.")
        if days and any(part in rule for part in DAY_PARTS):
            weekday = [str(day) for day in rule.get("BYDAY", [])]
            only_weekday = not any(part in rule for part in DAY_PARTS if part != "BYDAY")
            simple = rule["FREQ"][0] == "WEEKLY" and weekday == [WEEKDAYS[plain(old).weekday()]]
            if not (simple and only_weekday):
                raise Refused("The rule names its days. Give the new `repeat` too.")
            rule["BYDAY"] = [WEEKDAYS[(plain(old).weekday() + days) % 7]]
        if "UNTIL" in rule:
            until = rule["UNTIL"][0]
            if not is_day(until) and until.tzinfo and not is_day(old) and old.tzinfo:
                until = until.astimezone(old.tzinfo)
            set_until(rule, until + shift, old, old.tzinfo if not is_day(old) else None)
    for name in ("EXDATE", "RDATE"):
        if name in main:
            set_listed(main, name, [original(main, day) + shift for day in listed(main, name)])
    for event in exceptions(file):
        moved = original(main, event["RECURRENCE-ID"].dt) + shift
        set_time(event, "RECURRENCE-ID", moved)


def drop_strays(file: Calendar, main: Event) -> None:
    """Removes skipped and changed dates that the new rule doesn't have any more."""
    rule = rule_dates(main)

    def fits(moment: Moment) -> bool:
        day = plain(original(main, moment))
        return rule.after(day - timedelta(seconds=1)) == day

    if "EXDATE" in main:
        set_listed(main, "EXDATE", [day for day in listed(main, "EXDATE") if fits(day)])
    for event in exceptions(file):
        if not fits(event["RECURRENCE-ID"].dt):
            file.subcomponents.remove(event)
