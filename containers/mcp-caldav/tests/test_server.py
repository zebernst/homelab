"""Runs the tools over MCP against a real CalDAV server, Radicale."""

import asyncio
import os
import socket
import subprocess
import sys
import time

import caldav
import httpx2 as httpx
import pytest
from fastmcp import Client
from fastmcp.exceptions import ToolError

import series
from server import server


def free_port() -> int:
    with socket.socket() as probe:
        probe.bind(("127.0.0.1", 0))
        return probe.getsockname()[1]


@pytest.fixture(scope="session")
def account(tmp_path_factory):
    port = free_port()
    folder = tmp_path_factory.mktemp("radicale")
    process = subprocess.Popen(
        [
            *(sys.executable, "-m", "radicale", "--auth-type", "none"),
            *("--server-hosts", f"127.0.0.1:{port}"),
            *("--storage-filesystem-folder", str(folder)),
        ]
    )
    os.environ |= {
        "CALDAV_URL": f"http://127.0.0.1:{port}/",
        "CALDAV_USERNAME": "test",
        "CALDAV_PASSWORD": "test",
        "NO_PROXY": "127.0.0.1",
        "no_proxy": "127.0.0.1",
    }
    for _ in range(100):
        try:
            socket.create_connection(("127.0.0.1", port), 1).close()
            break
        except OSError:
            time.sleep(0.1)
    yield caldav.DAVClient(url=os.environ["CALDAV_URL"], username="test", password="test")
    process.terminate()
    process.wait()


@pytest.fixture
def home(account):
    """A new, empty calendar for each test."""
    calendar = account.principal().make_calendar(name="Home")
    yield calendar
    calendar.delete()


def call(tool, **arguments):
    async def run():
        async with Client(server) as client:
            return await client.call_tool(tool, arguments)

    content = asyncio.run(run()).structured_content
    return content["result"] if set(content) == {"result"} else content


def key(home):
    return home.url.path.rstrip("/").rsplit("/", 1)[-1]


def events(start="2027-01-01", end="2027-03-31", **more):
    return call("find_events", start=start, end=end, **more)["events"]


def dates():
    return [f"{e['weekday'][:3]} {e['start'][5:16]}" for e in events()]


@pytest.fixture
def gym(home):
    """Every Tuesday at 18:00, six times, with an alert."""
    made = call(
        "create_event",
        calendar=key(home),
        title="Gym",
        start="2027-01-05T18:00",
        end="2027-01-05T19:00",
        repeat="FREQ=WEEKLY;BYDAY=TU;COUNT=6",
        alerts=[30],
    )
    return {"calendar": key(home), "id": made["id"]}


ALL = [
    "Tue 01-05T18:00",
    "Tue 01-12T18:00",
    "Tue 01-19T18:00",
    "Tue 01-26T18:00",
    "Tue 02-02T18:00",
    "Tue 02-09T18:00",
]
FIRST, SECOND, THIRD, FOURTH = (
    {"current_title": "Gym", "current_start": f"2027-01-{day}T18:00"}
    for day in ("05", "12", "19", "26")
)


@pytest.mark.parametrize(("token", "status"), [("test", 200), ("wrong", 401)])
def test_needs_the_token(token, status):
    async def send():
        app = server.http_app(stateless_http=True, json_response=True)
        web = httpx.AsyncClient(transport=httpx.ASGITransport(app), base_url="http://calendar:3002")
        headers = {
            "Authorization": f"Bearer {token}",
            "Accept": "application/json, text/event-stream",
        }
        body = {"jsonrpc": "2.0", "id": 1, "method": "tools/list"}
        async with app.lifespan(app), web:
            return await web.post("/mcp", json=body, headers=headers)

    assert asyncio.run(send()).status_code == status


def test_creates_one_event_for_a_series(home, gym):
    assert dates() == ALL
    assert len(home.get_events()) == 1
    assert {tuple(e["alerts"]) for e in events()} == {(30,)}
    assert call("list_calendars") == [{"id": key(home), "name": "Home"}]


def test_moves_one_date(home, gym):
    call("change_event", **gym, **SECOND, start="2027-01-13T17:00")
    assert dates() == [ALL[0], "Wed 01-13T17:00", *ALL[2:]]
    moved = events()[1]
    assert moved["end"][5:16] == "01-13T18:00"
    # and again, now that it has its own entry
    moved = {"current_title": "Gym", "current_start": moved["start"]}
    call("change_event", **gym, **moved, start="2027-01-14T17:00", title="Gym late")
    assert dates()[1] == "Thu 01-14T17:00"
    assert [e["title"] for e in events()] == ["Gym", "Gym late", *["Gym"] * 4]
    assert len(home.get_events()) == 1


def test_moves_later_dates(home, gym):
    call("change_event", **gym, **SECOND, start="2027-01-13T18:00")
    call("delete_event", **gym, current_title="Gym", current_start="2027-02-02T18:00")
    new = call("change_event", **gym, **THIRD, which="later", start="2027-01-20T19:30")
    assert dates() == [
        "Tue 01-05T18:00",
        "Wed 01-13T18:00",
        "Wed 01-20T19:30",
        "Wed 01-27T19:30",
        "Wed 02-10T19:30",
    ]
    assert new["id"] != gym["id"]
    assert new["repeats"] == "FREQ=WEEKLY;COUNT=4;BYDAY=WE"
    assert {tuple(e["alerts"]) for e in events()} == {(30,)}
    new_date = {"current_title": "Gym", "current_start": new["next_dates"][0]}
    call("delete_event", calendar=gym["calendar"], id=new["id"], **new_date, which="all")
    assert dates() == ["Tue 01-05T18:00", "Wed 01-13T18:00"]


def test_later_keeps_a_changed_date_after_it(home, gym):
    call("change_event", **gym, **FOURTH, start="2027-01-27T12:00")
    call("change_event", **gym, **SECOND, which="later", title="Swimming")
    assert dates() == [*ALL[:3], "Wed 01-27T12:00", *ALL[4:]]
    assert [e["title"] for e in events()] == ["Gym", *["Swimming"] * 5]


def test_moves_the_whole_series(home, gym):
    call("change_event", **gym, **SECOND, start="2027-01-13T18:00")
    call("delete_event", **gym, **THIRD)
    call("change_event", **gym, **FOURTH, which="all", start="2027-01-26T19:00")
    # The skipped date stays skipped, and the moved one stays where it was
    assert dates() == [
        "Tue 01-05T19:00",
        "Wed 01-13T18:00",
        "Tue 01-26T19:00",
        "Tue 02-02T19:00",
        "Tue 02-09T19:00",
    ]
    assert {tuple(e["alerts"]) for e in events()} == {(30,)}


def test_later_from_the_first_date_is_the_whole_series(home, gym):
    call("change_event", **gym, **FIRST, which="later", alerts=[10, 60])
    assert len(home.get_events()) == 1
    assert {tuple(e["alerts"]) for e in events()} == {(10, 60)}


def test_deletes_dates(home, gym):
    call("delete_event", **gym, **SECOND)
    assert dates() == [ALL[0], *ALL[2:]]
    call("delete_event", **gym, **FOURTH, which="later")
    assert dates() == [ALL[0], ALL[2]]
    call("delete_event", **gym, **FIRST, which="all")
    assert home.get_events() == []


def test_deletes_nothing_under_a_wrong_name(home, gym):
    for wrong in ({"current_title": "Dentist"}, {"current_start": "2027-01-13T18:00"}):
        with pytest.raises(ToolError, match="no date with"):
            call("delete_event", **gym, **(FIRST | wrong), which="all")
    assert dates() == ALL


def test_deleting_the_last_date_removes_the_event(home, gym):
    call("delete_event", **gym, **SECOND, which="later")
    call("delete_event", **gym, **FIRST)
    assert home.get_events() == []


def test_keeps_the_time_when_the_clocks_change(home):
    made = call(
        "create_event",
        calendar=key(home),
        title="Call",
        start="2027-03-01T09:00",
        end="2027-03-01T10:00",
        repeat="FREQ=WEEKLY;BYDAY=MO;UNTIL=20270405",
    )
    call(
        "change_event",
        calendar=key(home),
        id=made["id"],
        current_title="Call",
        current_start="2027-03-08T09:00",
        which="later",
        start="2027-03-08T10:00",
    )
    found = events("2027-03-01", "2027-04-30")
    assert [e["start"] for e in found] == [
        "2027-03-01T09:00:00-06:00",
        "2027-03-08T10:00:00-06:00",
        "2027-03-15T10:00:00-05:00",
        "2027-03-22T10:00:00-05:00",
        "2027-03-29T10:00:00-05:00",
        "2027-04-05T10:00:00-05:00",
    ]


def test_all_day_and_monthly(home):
    made = call(
        "create_event",
        calendar=key(home),
        title="Maintenance day",
        start="2027-01-09",
        end="2027-01-09",
        repeat="FREQ=MONTHLY;BYDAY=2SA",
    )
    assert dates() == ["Sat 01-09", "Sat 02-13", "Sat 03-13"]
    event = {"calendar": key(home), "id": made["id"], "current_title": "Maintenance day"}
    before, after = {"current_start": "2027-02-13"}, {"current_start": "2027-02-14"}
    with pytest.raises(ToolError, match="Give the new `repeat`"):
        call("change_event", **event, **before, which="later", start="2027-02-14")
    call("change_event", **event, **before, start="2027-02-14")
    assert dates() == ["Sat 01-09", "Sun 02-14", "Sat 03-13"]
    repeat = "FREQ=MONTHLY;BYDAY=2SU"
    call("change_event", **event, **after, which="later", start="2027-02-14", repeat=repeat)
    assert dates() == ["Sat 01-09", "Sun 02-14", "Sun 03-14"]


def test_changes_a_single_event(home):
    made = call(
        "create_event",
        calendar=key(home),
        title="Dentist",
        start="2027-01-07T09:00",
        end="2027-01-07T10:00",
        location="Clinic",
    )
    event = {"calendar": key(home), "id": made["id"], "current_title": "Dentist"}
    before, after = {"current_start": "2027-01-07T09:00"}, {"current_start": "2027-01-08T11:00"}
    change = {"start": "2027-01-08T11:00", "location": "", "notes": "Bring the card"}
    call("change_event", **event, **before, **change)
    (found,) = events(text="card")
    assert (found["start"][:16], found["end"][:16]) == ("2027-01-08T11:00", "2027-01-08T12:00")
    assert "location" not in found
    call("change_event", **event, **after, repeat="FREQ=YEARLY")
    assert events("2028-01-01", "2028-01-31")[0]["title"] == "Dentist"


def test_finds_free_time(home, gym):
    (day,) = call("find_free_time", start="2027-01-05", end="2027-01-05", minutes=60)
    assert [(f["start"][11:16], f["end"][11:16]) for f in day["free"]] == [
        ("08:00", "18:00"),
        ("19:00", "22:00"),
    ]


@pytest.mark.parametrize(
    ("change", "problem"),
    [
        ({**SECOND, "current_start": "2027-01-13T18:00", "title": "x"}, "no date with"),
        ({**SECOND, "current_title": "Swimming", "title": "x"}, "no date with"),
        ({**SECOND, "end": "2027-01-12T17:00"}, "ends before"),
        ({**SECOND, "repeat": "FREQ=DAILY"}, "own repeat"),
        ({**SECOND, "which": "all", "repeat": "FREQ=SOMETIMES"}, "repeat"),
        ({**SECOND, "start": "tomorrow"}, "isn't a day"),
    ],
)
def test_refuses(home, gym, change, problem):
    with pytest.raises(ToolError, match=problem):
        call("change_event", **gym, **change)
    assert dates() == ALL


def test_leaves_events_with_guests_alone(home):
    home.add_event(
        "BEGIN:VCALENDAR\r\nVERSION:2.0\r\nPRODID:x\r\nBEGIN:VEVENT\r\nUID:meeting\r\n"
        "DTSTAMP:20270101T000000Z\r\nDTSTART:20270107T150000Z\r\nDTEND:20270107T160000Z\r\n"
        "SUMMARY:Meeting\r\nORGANIZER:mailto:a@example.com\r\n"
        "ATTENDEE:mailto:b@example.com\r\nEND:VEVENT\r\nEND:VCALENDAR\r\n"
    )
    assert events()[0]["has_guests"]
    meeting = {"current_title": "Meeting", "current_start": "2027-01-07T09:00"}
    for tool, more in (("change_event", {"title": "x"}), ("delete_event", {})):
        with pytest.raises(ToolError, match="has guests"):
            call(tool, calendar=key(home), id="meeting", **meeting, **more)


def test_doesnt_overwrite_a_change_from_elsewhere(home, gym, monkeypatch):
    changed = series.change

    def change_elsewhere_first(*arguments):
        other = home.get_event_by_uid(gym["id"])
        with other.edit_icalendar_instance() as file:
            file.walk("VEVENT")[0]["SUMMARY"] = "From the phone"
        other.save()
        return changed(*arguments)

    monkeypatch.setattr(series, "change", change_elsewhere_first)
    with pytest.raises(ToolError, match="changed elsewhere"):
        call("change_event", **gym, **SECOND, title="Mine")
    assert events()[0]["title"] == "From the phone"
