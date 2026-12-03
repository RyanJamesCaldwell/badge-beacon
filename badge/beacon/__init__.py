import gc
import json
import math
import select
import socket
import sys
import time

from machine import Pin, PWM
from badgeware import Image, PixelFont, SpriteSheet, brushes, display, io, screen, shapes

BG = brushes.color(5, 9, 20)
PANEL = brushes.color(13, 20, 35)
PANEL2 = brushes.color(19, 30, 47)
WHITE = brushes.color(240, 249, 246)
MUTED = brushes.color(129, 158, 169)
LIME = brushes.color(211, 250, 55)
CYAN = brushes.color(38, 231, 234)
CYAN_DIM = brushes.color(15, 80, 94)
CYAN_DARK = brushes.color(8, 41, 52)
MAGENTA = brushes.color(255, 54, 153)
MAGENTA_DIM = brushes.color(90, 20, 56)
RED = brushes.color(255, 80, 104)
ORANGE = brushes.color(255, 167, 65)
BLACK = brushes.color(5, 12, 18)

SPRITES = {"default": 11, "code": 4, "notify": 11, "dance": 6, "heart": 14, "dead": 7}
STATES = ("idle", "working", "needs-approval", "approved", "denied", "done", "failed", "expired")
PINS = (Pin.board.CL0, Pin.board.CL1, Pin.board.CL2, Pin.board.CL3)
PREFIX = "@beacon "
LINK_TIMEOUT_MS = 1800
ROW_STATES = {"working": "RUN", "needs-approval": "ASK", "approved": "ALLOW",
              "denied": "DENY", "expired": "CLOSED", "failed": "ERROR"}

_fonts = None
_mona_name = None
_mona = None
_lights = []
_last_light = 0
_snapshot = {"state": "idle", "agent": "", "summary": ""}
_snapshot_key = None
_changed_at = 0
_pending = None
_wifi = None
_loop = None
_wifi_tasks = []
_hosts = []
_port = 8787
_token = ""
_wifi_at = None
_usb_at = None
_wifi_status = "searching"
_last_serial_poll = 0
_serial_poll = None
_serial_buffer = ""
_serial_size = 0
_serial_discard = False
_last_network_error = None
_shown = None
_shown_link = None
_wifi_seen_key = None
_wifi_seen_at = 0
# The badge owns navigation. The daemon receives a stateless query only.
_view = "approvals"
_page = 0
_query_id = 0
_selected_key = None
_page_edge = 0
_detail_open = False
_detail_id = None
_detail_row = None
_detail_loaded = False
_decision_released = False
_last_buttons = set()
_last_link = None
_notice = ""
_notice_at = 0


def _assets():
    global _fonts
    if _fonts is None:
        screen.antialias = Image.OFF
        _fonts = (
            PixelFont.load("/system/assets/fonts/ark.ppf"),
            PixelFont.load("/system/assets/fonts/absolute.ppf"),
            PixelFont.load("/system/assets/fonts/ignore.ppf"),
            PixelFont.load("/system/assets/fonts/nope.ppf"),
        )


def _rect(x, y, w, h, color, radius=0):
    screen.brush = color
    if radius:
        screen.draw(shapes.rounded_rectangle(x, y, w, h, radius))
    else:
        screen.draw(shapes.rectangle(x, y, w, h))


def _circle(x, y, r, color):
    screen.brush = color
    screen.draw(shapes.circle(x, y, r))


def _line(x1, y1, x2, y2, width, color):
    screen.brush = color
    screen.draw(shapes.line(x1, y1, x2, y2, width))


def _text(text, x, y, font, color):
    screen.font = _fonts[font]
    screen.brush = color
    screen.text(text, x, y)


def _mona_draw(name, x, y, w, h, ticks):
    global _mona_name, _mona
    if _mona_name != name:
        _mona = None
        gc.collect()
        _mona = SpriteSheet("/system/assets/mona-sprites/mona-" + name + ".png", SPRITES[name], 1).animation()
        _mona_name = name
    screen.scale_blit(_mona.frame(ticks // 150), x, y, w, h)


def _background(ticks, accent):
    screen.brush = BG
    screen.clear()
    _rect(0, 0, 160, 16, PANEL)
    _rect(0, 16, 160, 1, accent)
    _rect(0, 116, 160, 4, PANEL2)
    _rect((ticks // 24) % 160, 117, 18, 2, accent)


def _link_indicator(link, y):
    if link == "wifi":
        label, color = "Wi-Fi", LIME
    elif link == "usb":
        label, color = "USB", CYAN
    else:
        label, color = "SCAN", MUTED
    screen.font = _fonts[0]
    x = 153 - screen.measure_text(label)[0]
    _circle(x - 6, y + 5, 2, color)
    _text(label, x, y, 0, color)
    return x - 6


def _fit_header(text, width):
    screen.font = _fonts[0]
    while text and screen.measure_text(text)[0] > width:
        text = text[:-1]
    return text


def _header(left, linked):
    right = _link_indicator(linked, 3)
    _text(_fit_header(left, right - 11), 7, 3, 0, WHITE)


def _orbit(ticks, sprite):
    _circle(119, 68, 40, CYAN_DARK)
    _circle(119, 68, 34, CYAN_DIM)
    _circle(119, 68, 31, BG)
    _circle(119, 68, 26, PANEL2)
    for i in range(8):
        angle = ticks / 900 + i * math.pi / 4
        x1 = 119 + math.sin(angle) * 35
        y1 = 68 + math.cos(angle) * 35
        x2 = 119 + math.sin(angle) * 39
        y2 = 68 + math.cos(angle) * 39
        _line(x1, y1, x2, y2, 2, LIME if i == 0 else CYAN)
    _mona_draw(sprite, 91, 52, 56, 34, ticks)


def _idle(ticks, linked):
    _background(ticks, CYAN)
    _header("AGENT / BEACON", linked)
    _orbit(ticks, "default")
    _text("BEACON", 7, 28, 2, WHITE)
    _text("READY", 8, 61, 1, LIME)
    if linked == "usb" and _wifi_status in ("failed", "unavailable"):
        _text("WI-FI FAIL", 8, 82, 0, ORANGE)
        _text("CHECK SETUP" if _wifi_status == "unavailable" else "RETRYING", 8, 93, 0, MUTED)
    else:
        _text("STAND BY", 8, 82, 0, MUTED)
        _text("FOR AGENT", 8, 93, 0, MUTED)
    _rect(8, 108, 48, 3, CYAN)


def _offline(ticks, status):
    failed = status in ("failed", "unavailable")
    _background(ticks, ORANGE if failed else CYAN)
    _header("AGENT / BEACON", None)
    _orbit(ticks, "default")
    _text("BEACON", 7, 28, 2, WHITE)
    _text("NO LINK" if failed else "SEARCH", 8, 61, 1, ORANGE if failed else CYAN)
    if status == "disabled":
        _text("USB ONLY", 8, 82, 0, MUTED)
        _text("CONNECT MAC", 8, 93, 0, MUTED)
    elif failed:
        _text("WI-FI FAIL", 8, 82, 0, MUTED)
        _text("CHECK SETUP" if status == "unavailable" else "RETRYING", 8, 93, 0, MUTED)
    elif status == "connected":
        _text("FINDING MAC", 8, 82, 0, MUTED)
        _text("OR USB", 8, 93, 0, MUTED)
    else:
        _text("FOR WI-FI", 8, 82, 0, MUTED)
        _text("OR USB", 8, 93, 0, MUTED)
    _rect(8, 108, 18 + (ticks // 35) % 31, 3, ORANGE if failed else CYAN)


def _working(snap, ticks, linked):
    _background(ticks, CYAN)
    _header((snap.get("agent") or "AGENT").upper() + " / RUN", linked)
    _orbit(ticks, "code")
    _text("WORKING", 8, 27, 1, CYAN)
    _text("THINK", 7, 45, 2, WHITE)
    for i in range(5):
        height = 4 + ((ticks // 90 + i * 7) % 12)
        _rect(9 + i * 11, 99 - height, 7, height, LIME if i == 0 else CYAN)
    _text("IN MOTION", 8, 102, 0, MUTED)


def _wrapped(text, width):
    screen.font = _fonts[3]
    words = text.split()
    lines = []
    current = ""
    for word in words:
        candidate = (current + " " + word).strip()
        if screen.measure_text(candidate)[0] <= width:
            current = candidate
            continue
        if current:
            lines.append(current)
            current = ""
        while word and screen.measure_text(word)[0] > width:
            cut = len(word)
            while cut > 1 and screen.measure_text(word[:cut])[0] > width:
                cut -= 1
            lines.append(word[:cut])
            word = word[cut:]
        current = word
    if current:
        lines.append(current)
    if len(lines) > 2:
        lines = lines[:2]
        while lines[1] and screen.measure_text(lines[1] + "...")[0] > width:
            lines[1] = lines[1][:-1]
        lines[1] += "..."
    return lines


def _approval(snap, ticks, linked):
    _background(ticks, MAGENTA)
    _header("APPROVAL", linked)
    agent = {"codex": "OpenAI Codex", "copilot": "GitHub Copilot"}.get(snap.get("agent"), "Agent")
    _text(_fit(agent + " / " + (snap.get("tool") or "TOOL"), 146, 0), 7, 21, 0, CYAN)
    context = _context_label(snap.get("project") or "Unknown project", snap.get("label") or "?", 146, 0)
    _text(context, 7, 34, 0, WHITE)
    _rect(6, 47, 148, 30, PANEL2, 3)
    summary = snap.get("summary") or "Tool needs permission"
    for i, line in enumerate(_wrapped(summary, 140)):
        _text(line, 10, 49 + i * 13, 3, WHITE)
    _text("CHECK FULL CLI REQUEST", 7, 80, 0, ORANGE)
    if _pending:
        _text("SENDING DECISION...", 7, 94, 0, CYAN)
    elif _detail_loaded:
        _text("A ALLOW   C DENY", 7, 94, 0, LIME)
    else:
        _text("REFRESHING REQUEST", 7, 94, 0, MUTED)
    _text("B BACK", 7, 105, 0, MUTED)


def _fit(text, width, font=0):
    screen.font = _fonts[font]
    while text and screen.measure_text(text)[0] > width:
        text = text[:-1]
    return text


def _context_label(project, label, width, font=0):
    suffix = " #" + str(label)[:8]
    screen.font = _fonts[font]
    return _fit(project, width - screen.measure_text(suffix)[0], font) + suffix


def _expired(snap, ticks, linked):
    _background(ticks, ORANGE)
    _header("REQUEST CLOSED", linked)
    _text("CLOSED", 8, 33, 1, ORANGE)
    _text("CHECK CLI", 8, 56, 1, WHITE)
    _text("Request closed", 8, 81, 3, MUTED)
    _text("B BACK", 8, 105, 0, CYAN)


def _catalog():
    catalog = _snapshot.get("catalog")
    if not isinstance(catalog, dict) or catalog.get("view") != _view or catalog.get("page") != _page:
        return None
    rows = catalog.get("sessions")
    groups = catalog.get("groups")
    if not isinstance(rows, list) or len(rows) > 4 or not all(isinstance(row, dict) for row in rows):
        return None
    if not isinstance(groups, list) or not all(isinstance(group, dict) for group in groups):
        return None
    return catalog


def _browser(ticks, linked):
    _background(ticks, CYAN)
    catalog = _catalog()
    title = "APPROVALS" if _view == "approvals" else "SESSIONS"
    if catalog:
        title += " " + str(catalog.get("total", 0))
    _header(title, linked)
    if not catalog:
        _text("REFRESHING", 8, 43, 1, CYAN)
        _text("Check Mac connection", 8, 68, 0, MUTED)
    else:
        rows = catalog["sessions"]
        y = 18
        groups = catalog["groups"]
        if not groups:
            groups = [{"agent": "codex", "name": "OpenAI Codex", "sessions": 0, "pending": 0},
                      {"agent": "copilot", "name": "GitHub Copilot", "sessions": 0, "pending": 0}]
        for group in groups:
            heading = group.get("name") or group.get("agent", "Agent")
            heading += " " + str(group.get("sessions", 0)) + "/" + str(group.get("pending", 0))
            _text(_fit(heading, 146, 0), 7, y, 0, CYAN)
            y += 12
            for row in rows:
                if row.get("agent") != group.get("agent"):
                    continue
                selected = row.get("key") == _selected_key
                if selected:
                    _rect(5, y - 1, 150, 13, PANEL2, 3)
                pending = row.get("pending", 0)
                if pending:
                    state = "?" + str(pending)
                elif row.get("stale"):
                    state = "STALE"
                else:
                    state = ROW_STATES.get(row.get("state"), str(row.get("state", "idle")).upper())
                if not pending and row.get("mode") == "unknown":
                    state += " ?"
                screen.font = _fonts[0]
                right = screen.measure_text(state)[0]
                prefix = ">" if selected else " "
                text = prefix + _context_label(row.get("project") or "Unknown", row.get("label") or "?", 141 - right - 9, 0)
                _text(text, 7, y, 0, WHITE if selected else MUTED)
                _text(state, 153 - right, y, 0, MAGENTA if pending else MUTED)
                y += 13
        if not rows:
            _text("No approvals waiting" if _view == "approvals" else "No recent sessions", 8, 65, 0, MUTED)
        _text("UP/DN  " + str(_page + 1) + "/" + str(max(1, catalog.get("pages", 1))) + "  SESS/ASK", 7, 94, 0, MUTED)
    footer = "B OPEN  C " + ("SESSIONS" if _view == "approvals" else "APPROVALS")
    _text(footer, 7, 105, 0, CYAN)
    if _notice and time.ticks_diff(ticks, _notice_at) < 1800:
        _rect(5, 84, 150, 12, PANEL2, 2)
        _text(_fit(_notice, 142, 3), 9, 85, 3, LIME)


def _session_detail(ticks, linked):
    row = _detail_row or {}
    _background(ticks, CYAN)
    _header("SESSION", linked)
    agent = {"codex": "OpenAI Codex", "copilot": "GitHub Copilot"}.get(row.get("agent"), "Agent")
    _text(_fit(agent, 146), 7, 25, 0, CYAN)
    _text(_fit(row.get("project") or "Unknown project", 146), 7, 42, 0, WHITE)
    _text("SESSION #" + str(row.get("label") or "?"), 7, 59, 0, MUTED)
    pending = row.get("pending", 0)
    if pending:
        state = str(pending) + (" approval waiting" if pending == 1 else " approvals waiting")
    else:
        state = "stale activity" if row.get("stale") else str(row.get("state", "idle"))
    _text(_fit(state, 146), 7, 76, 0, MUTED)
    _text(_fit("MODE " + str(row.get("mode", "unknown")), 146, 3), 7, 91, 3, MUTED)
    _text("B BACK TO LIST" if pending else "B BACK", 7, 105, 0, CYAN)


def _disarm(advance=False):
    global _query_id, _detail_loaded, _decision_released, _pending, _shown, _shown_link
    _detail_loaded = False
    _decision_released = False
    _pending = None
    _shown = None
    _shown_link = None
    if advance:
        _query_id += 1


def _return_list(notice="", approvals=False):
    global _detail_open, _detail_id, _detail_row, _view, _page, _selected_key, _notice, _notice_at
    _detail_open, _detail_id, _detail_row = False, None, None
    if approvals:
        _view, _page, _selected_key = "approvals", 0, None
    _notice, _notice_at = notice, time.ticks_ms()
    _disarm(True)


def _finish_decision(ok, decision=""):
    _return_list(("Allowed" if decision == "allow" else "Denied") if ok else "Request closed; check CLI", True)


def _sync_selection():
    global _selected_key, _page_edge
    catalog = _catalog()
    if not catalog:
        return
    rows = catalog["sessions"]
    keys = [row.get("key") for row in rows]
    if _selected_key not in keys:
        _selected_key = keys[-1] if keys and _page_edge < 0 else (keys[0] if keys else None)
    _page_edge = 0


def _refresh_session_detail():
    global _detail_row
    if not _detail_open or _detail_id:
        return
    catalog = _catalog()
    if not catalog:
        return
    key = (_detail_row or {}).get("key")
    for row in catalog["sessions"]:
        if row.get("key") == key:
            # A pending request can appear while this read-only detail is
            # open. Refresh its context, but require a new explicit open to
            # select an approval ID and arm its buttons.
            _detail_row = row.copy()
            return
    _return_list("Session moved or closed")


def _move_selection(direction):
    global _selected_key, _page, _page_edge
    catalog = _catalog()
    if not catalog or not catalog["sessions"]:
        return
    rows = catalog["sessions"]
    keys = [row.get("key") for row in rows]
    index = keys.index(_selected_key) if _selected_key in keys else 0
    target = index + direction
    if 0 <= target < len(keys):
        _selected_key = keys[target]
        return
    page = _page + direction
    if 0 <= page < max(1, catalog.get("pages", 1)):
        _page, _page_edge, _selected_key = page, direction, None
        _disarm(True)


def _button(name, values):
    value = getattr(io, name, None)
    return value is not None and value in values


def _open_selected():
    global _detail_open, _detail_id, _detail_row
    catalog = _catalog()
    if not catalog:
        return
    for row in catalog["sessions"]:
        if row.get("key") == _selected_key:
            request_id = row.get("request_id") if row.get("pending", 0) else None
            if request_id and (not isinstance(request_id, str) or len(request_id) > 128):
                return
            _detail_open, _detail_id, _detail_row = True, request_id, row.copy()
            _disarm(True)
            return


def _handle_buttons(linked, values):
    global _last_buttons, _view, _page, _selected_key, _pending, _decision_released
    new = values - _last_buttons
    _last_buttons = values
    if not linked:
        return
    if not _detail_open:
        if _button("BUTTON_C", new):
            _view = "sessions" if _view == "approvals" else "approvals"
            _page, _selected_key = 0, None
            _disarm(True)
        elif _button("BUTTON_B", new):
            _open_selected()
        elif _button("BUTTON_UP", new):
            _move_selection(-1)
        elif _button("BUTTON_DOWN", new):
            _move_selection(1)
        return
    if _button("BUTTON_B", new):
        _return_list()
        return
    if not _detail_id:
        return
    # A conflicting choice is never a decision, even when one button was held
    # before the other was pressed. Both must be released to arm another choice.
    if _button("BUTTON_A", values) and _button("BUTTON_C", values):
        _decision_released = False
        return
    snap = _snapshot
    eligible = (_detail_loaded and _decision_released and _pending is None
                and snap.get("state") == "needs-approval"
                and snap.get("request_id") == _detail_id
                and snap.get("query", 0) == _query_id
                and _shown and _shown.get("request_id") == _detail_id
                and _shown.get("query") == _query_id
                and _shown.get("state") == "needs-approval" and _shown_link == linked)
    if eligible:
        decision = "allow" if _button("BUTTON_A", new) else ("deny" if _button("BUTTON_C", new) else None)
        if decision:
            _pending = {"id": _detail_id, "decision": decision}
            _decision_released = False


def _query():
    return {"view": _view, "page": _page, "query": _query_id, "request_id": _detail_id or ""}


def _escape_query(text):
    allowed = b"abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789-_.~"
    return "".join(chr(value) if value in allowed else "%%%02X" % value for value in str(text).encode())


def _state_path(query):
    return "/state?view=" + query["view"] + "&page=" + str(query["page"]) + "&query=" + str(query["query"]) + "&request_id=" + _escape_query(query["request_id"])


def _check(x, y, color):
    _line(x, y + 8, x + 7, y + 15, 4, color)
    _line(x + 7, y + 15, x + 20, y, 4, color)


def _verdict(snap, ticks, linked, allow):
    accent = LIME if allow else MAGENTA
    _background(ticks, accent)
    _header("DECISION / SENT", linked)
    _rect(7, 24, 146, 61, PANEL, 7)
    if allow:
        _text("APPROVED", 10, 27, 2, LIME)
        _text("GO, AGENT", 11, 62, 0, WHITE)
        _circle(136, 69, 13, LIME)
        _check(126, 62, BLACK)
    else:
        _text("DENIED", 10, 27, 2, MAGENTA)
        _text("TOOL BLOCKED", 11, 62, 0, WHITE)
        _circle(136, 69, 13, MAGENTA)
        _line(130, 63, 142, 75, 4, WHITE)
        _line(142, 63, 130, 75, 4, WHITE)
    _text((snap.get("agent") or "AGENT").upper(), 9, 96, 1, MUTED)
    _rect(9, 111, 20 + (ticks // 25) % 120, 3, accent)


def _done(ticks, linked):
    _background(ticks, LIME)
    _header("MISSION DONE", linked)
    for i in range(15):
        x = (i * 43 + (ticks // 25) * (1 + i % 2)) % 157
        y = 22 + ((i * 23 + ticks // (32 + i % 3 * 8)) % 80)
        _rect(x, y, 3, 3 + i % 3, LIME if i % 2 else CYAN)
    _text("DONE!", 8, 28, 2, WHITE)
    _text("NICE WORK", 9, 62, 1, LIME)
    _circle(23, 94, 12, LIME)
    _check(13, 87, BLACK)
    _mona_draw("dance", 91, 52, 60, 38, ticks)
    _text("ALL CLEAR", 44, 91, 0, WHITE)


def _failed(ticks, linked):
    _background(ticks, RED)
    _header("AGENT / ERROR", linked)
    _rect(7, 24, 146, 80, PANEL, 7)
    _text("FAILED", 10, 29, 2, RED)
    _text("NEEDS A LOOK", 11, 64, 0, WHITE)
    _mona_draw("dead", 105, 63, 42, 27, ticks)
    _rect(11, 91, 69, 3, ORANGE)


def _render(snap, ticks, linked):
    _assets()
    state = snap.get("state", "idle")
    if state == "searching":
        _offline(ticks, "searching")
    elif state == "finding-mac":
        _offline(ticks, "connected")
    elif state == "no-link":
        _offline(ticks, "failed")
    elif state == "setup-needed":
        _offline(ticks, "unavailable")
    elif state == "working":
        _working(snap, ticks, linked)
    elif state == "needs-approval":
        _approval(snap, ticks, linked)
    elif state == "approved":
        _verdict(snap, ticks, linked, True)
    elif state == "denied":
        _verdict(snap, ticks, linked, False)
    elif state == "expired":
        _expired(snap, ticks, linked)
    elif state == "done":
        _done(ticks, linked)
    elif state == "failed":
        _failed(ticks, linked)
    else:
        _idle(ticks, linked)


def _set_snapshot(snap, source):
    global _snapshot, _snapshot_key, _changed_at, _wifi_at, _usb_at, _detail_loaded, _page, _selected_key
    if not isinstance(snap, dict) or snap.get("state") not in STATES:
        print("beacon: invalid " + source + " state")
        return False
    now = time.ticks_ms()
    previous_source = _active_transport(now)
    if source == "wifi":
        _wifi_at = now
        if previous_source != "wifi":
            _usb_at = None
    else:
        if _wifi_at is not None and time.ticks_diff(now, _wifi_at) < LINK_TIMEOUT_MS:
            return True
        _usb_at = now
    if previous_source is not None and previous_source != source:
        _disarm(True)
    if snap.get("query", 0) != _query_id:
        return True  # A response from a previous UI generation cannot arm a decision.
    catalog = snap.get("catalog")
    if isinstance(catalog, dict):
        if catalog.get("view") != _view:
            return True
        response_page = catalog.get("page")
        if not isinstance(response_page, int) or response_page < 0:
            return False
        if response_page != _page:
            # The server clamps a page when sessions disappear. Accept its
            # page without ever changing the explicitly selected request ID.
            _page, _selected_key = response_page, None
    if _detail_id and snap.get("request_id") != _detail_id:
        return True
    key = (snap.get("state"), snap.get("request_id"), snap.get("updated_at"))
    if key != _snapshot_key:
        _snapshot_key, _changed_at = key, now
    _snapshot = snap
    _detail_loaded = bool(_detail_open and _detail_id and snap.get("request_id") == _detail_id)
    _sync_selection()
    _refresh_session_detail()
    if _pending and (snap.get("state") != "needs-approval" or snap.get("request_id") != _pending["id"]):
        _finish_decision(False)
    return True


def _send_serial(message):
    sys.stdout.write(PREFIX + json.dumps(message) + "\n")


def _active_transport(now):
    if _wifi_at is not None and time.ticks_diff(now, _wifi_at) < LINK_TIMEOUT_MS:
        return "wifi"
    if _usb_at is not None and time.ticks_diff(now, _usb_at) < LINK_TIMEOUT_MS:
        return "usb"
    return None


def _serial_update(now):
    global _serial_buffer, _serial_size, _serial_discard, _last_serial_poll
    if _serial_poll is None:
        return
    for _ in range(384):
        if not _serial_poll.poll(0):
            break
        char = sys.stdin.read(1)
        if not char:
            break
        if char == "\n":
            line = _serial_buffer.strip()
            _serial_buffer, _serial_size = "", 0
            if _serial_discard:
                _serial_discard = False
                continue
            if line.startswith(PREFIX):
                try:
                    message = json.loads(line[len(PREFIX):])
                    if not isinstance(message, dict):
                        raise ValueError("USB message must be an object")
                    if message.get("type") == "state":
                        _set_snapshot(message.get("state"), "usb")
                    elif message.get("type") == "ack" and _pending and message.get("id") == _pending["id"]:
                        decision = _pending["decision"]
                        _finish_decision(message.get("ok") is True, decision)
                except (ValueError, TypeError) as exc:
                    print("beacon: invalid USB message", type(exc).__name__)
        elif not _serial_discard:
            _serial_size += len(char.encode())
            if _serial_size <= 4096:
                _serial_buffer += char
            else:
                _serial_buffer, _serial_size, _serial_discard = "", 0, True
                print("beacon: USB message too long")
    if _active_transport(now) != "wifi":
        if time.ticks_diff(now, _last_serial_poll) >= 500:
            _last_serial_poll = now
            query = _query()
            query["type"] = "poll"
            _send_serial(query)
            if _shown and _shown_link == "usb" and _active_transport(now) == "usb":
                _send_serial({"type": "seen", "state": _shown["state"], "id": _shown.get("request_id", "")})
            if _pending and _active_transport(now) == "usb":
                _send_serial({"type": "decision", "id": _pending["id"], "decision": _pending["decision"]})


async def _wifi_connect():
    import asyncio
    global _wifi_status
    delay = 1000
    while True:
        if _wifi.isconnected():
            _wifi_status = "connected"
            delay = 1000
            await asyncio.sleep_ms(1000)
            continue
        _wifi_status = "searching"
        try:
            connected = await _wifi.connect(timeout=8, retries=1)
            if not connected and not _wifi.isconnected():
                print("beacon: Wi-Fi connection failed; retrying")
        except Exception as exc:
            print("beacon: Wi-Fi connection error", type(exc).__name__)
        if not _wifi.isconnected():
            _wifi_status = "failed"
            await asyncio.sleep_ms(delay)
            delay = min(delay * 2, 15000)
        else:
            _wifi_status = "connected"


async def _yield_once():
    import asyncio
    await asyncio.sleep_ms(0)


def _ipv4_literal(host):
    parts = host.split(".")
    if len(parts) != 4:
        return False
    for part in parts:
        if not part or len(part) > 3 or any(char < "0" or char > "9" for char in part):
            return False
        if (len(part) > 1 and part[0] == "0") or int(part) > 255:
            return False
    return True


def _local_hostname(host):
    if not host.lower().endswith(".local") or len(host) > 253:
        return False
    try:
        host.encode("ascii")
    except UnicodeError:
        return False
    for label in host.split("."):
        if not label or len(label) > 63 or label[0] == "-" or label[-1] == "-":
            return False
        for char in label.lower():
            if not ("a" <= char <= "z" or "0" <= char <= "9" or char == "-"):
                return False
    return True


def _config_hosts(config):
    hosts = config["hosts"]
    if not isinstance(hosts, list) or not hosts:
        raise ValueError("missing daemon hosts")
    for host in hosts:
        if not isinstance(host, str) or not (_ipv4_literal(host) or _local_hostname(host)):
            raise ValueError("invalid daemon host")
    return hosts


def _dns_name(packet, offset):
    labels = []
    end = None
    steps = 0
    while True:
        if offset >= len(packet) or steps >= 128:
            raise ValueError("invalid DNS name")
        steps += 1
        length = packet[offset]
        offset += 1
        if length == 0:
            return ".".join(labels).lower(), end if end is not None else offset
        if length & 0xC0 == 0xC0:
            if offset >= len(packet):
                raise ValueError("truncated DNS pointer")
            pointer = ((length & 0x3F) << 8) | packet[offset]
            if pointer >= offset - 1:
                raise ValueError("invalid DNS pointer")
            if end is None:
                end = offset + 1
            offset = pointer
        elif length & 0xC0 or offset + length > len(packet):
            raise ValueError("invalid DNS label")
        else:
            labels.append(packet[offset:offset + length].decode("ascii"))
            offset += length


def _mdns_address(packet, host):
    if (
        len(packet) < 12
        or packet[:2] != b"\x50\x55"
        or not packet[2] & 0x80
        or packet[2] & 0x7A
        or packet[3] & 0x0F
    ):
        return None
    questions = (packet[4] << 8) | packet[5]
    records = ((packet[6] << 8) | packet[7]) + ((packet[8] << 8) | packet[9]) + (
        (packet[10] << 8) | packet[11]
    )
    if questions != 1 or records > 128:
        return None
    offset = 12
    for _ in range(questions):
        name, offset = _dns_name(packet, offset)
        if offset + 4 > len(packet):
            raise ValueError("truncated DNS question")
        kind = (packet[offset] << 8) | packet[offset + 1]
        question_class = ((packet[offset + 2] << 8) | packet[offset + 3]) & 0x7FFF
        if name != host.lower() or kind != 1 or question_class != 1:
            return None
        offset += 4
    for _ in range(records):
        name, offset = _dns_name(packet, offset)
        if offset + 10 > len(packet):
            raise ValueError("truncated DNS record")
        kind = (packet[offset] << 8) | packet[offset + 1]
        record_class = ((packet[offset + 2] << 8) | packet[offset + 3]) & 0x7FFF
        length = (packet[offset + 8] << 8) | packet[offset + 9]
        offset += 10
        if offset + length > len(packet):
            raise ValueError("truncated DNS data")
        if name == host.lower() and kind == 1 and record_class == 1 and length == 4:
            address = packet[offset:offset + length]
            if address[0] not in (0, 127) and address[0] < 224:
                return ".".join(str(byte) for byte in address)
        offset += length
    return None


async def _resolve_local(host):
    import asyncio
    labels = host.split(".")
    question = b"".join(bytes((len(label),)) + label.encode("ascii") for label in labels) + b"\x00"
    query = b"\x50\x55\x00\x00\x00\x01\x00\x00\x00\x00\x00\x00" + question + b"\x00\x01\x80\x01"
    sock = socket.socket(socket.AF_INET, socket.SOCK_DGRAM)
    try:
        sock.setblocking(False)
        sock.sendto(query, ("224.0.0.251", 5353))
        poll = select.poll()
        poll.register(sock, select.POLLIN)
        deadline = time.ticks_add(time.ticks_ms(), 300)
        while time.ticks_diff(deadline, time.ticks_ms()) > 0:
            if poll.poll(0):
                packet, sender = sock.recvfrom(1024)
                if sender[1] != 5353:
                    await asyncio.sleep_ms(20)
                    continue
                try:
                    address = _mdns_address(packet, host)
                except (ValueError, UnicodeError):
                    address = None
                if address:
                    return address
            await asyncio.sleep_ms(20)
    finally:
        sock.close()
    return None


async def _http_exchange(host, address, method, path, body):
    import asyncio
    reader, writer = await asyncio.open_connection(address, _port)
    try:
        body = (body or "").encode()
        request = (
            method + " " + path + " HTTP/1.1\r\nHost: " + host +
            "\r\nAuthorization: Bearer " + _token +
            "\r\nConnection: close\r\nContent-Type: application/json\r\nContent-Length: " +
            str(len(body)) + "\r\n\r\n"
        )
        writer.write(request.encode() + body)
        await writer.drain()
        status = await reader.readline()
        parts = status.split()
        if len(parts) < 2:
            raise ValueError("invalid HTTP status")
        code = int(parts[1])
        length = None
        while True:
            line = await reader.readline()
            if line in (b"", b"\r\n", b"\n"):
                break
            if line.lower().startswith(b"content-length:"):
                length = int(line.split(b":", 1)[1].strip())
        if length is None or length < 0 or length > 4096:
            raise ValueError("invalid HTTP content length")
        payload = await reader.readexactly(length)
        if code != 200:
            raise ValueError("HTTP " + str(code))
        return json.loads(payload)
    finally:
        writer.close()
        await writer.wait_closed()


def _network_error(exc):
    global _last_network_error
    now = time.ticks_ms()
    if _last_network_error is None or time.ticks_diff(now, _last_network_error) > 10000:
        print("beacon: daemon connection error", type(exc).__name__)
        _last_network_error = now


async def _find_daemon():
    import asyncio
    for host in _hosts:
        try:
            address = host if _ipv4_literal(host) else await _resolve_local(host)
            if not address:
                continue
            state = await asyncio.wait_for_ms(_http_exchange(host, address, "GET", _state_path(_query()), ""), 1200)
            if not _set_snapshot(state, "wifi"):
                raise ValueError("invalid daemon state")
            return host, address
        except Exception as exc:
            _network_error(exc)
    return None


async def _network_update():
    import asyncio
    global _pending, _wifi_at, _wifi_seen_key, _wifi_seen_at
    endpoint = None
    delay = 500
    while True:
        if not _wifi.isconnected():
            _wifi_at = None
            _wifi_seen_key = None
            endpoint = None
            delay = 500
            await asyncio.sleep_ms(300)
            continue
        if endpoint is None:
            endpoint = await _find_daemon()
            if endpoint is None:
                await asyncio.sleep_ms(delay)
                delay = min(delay * 2, 15000)
                continue
            _wifi_seen_key = None
            delay = 500
        try:
            host, address = endpoint
            state = await asyncio.wait_for_ms(_http_exchange(host, address, "GET", _state_path(_query()), ""), 1200)
            if not _set_snapshot(state, "wifi"):
                raise ValueError("invalid daemon state")
            if _pending:
                pending = _pending
                body = json.dumps({"id": pending["id"], "decision": pending["decision"]})
                await asyncio.wait_for_ms(_http_exchange(host, address, "POST", "/decision", body), 1200)
                if _pending is pending:
                    _finish_decision(True, pending["decision"])
            now = time.ticks_ms()
            if _shown and _shown_link == "wifi":
                seen_key = (_shown["state"], _shown.get("request_id"))
                if seen_key != _wifi_seen_key or time.ticks_diff(now, _wifi_seen_at) > 3000:
                    await asyncio.wait_for_ms(
                        _http_exchange(host, address, "POST", "/seen", json.dumps(_shown)), 1200
                    )
                    _wifi_seen_key, _wifi_seen_at = seen_key, now
        except Exception as exc:
            _network_error(exc)
            _wifi_at = None
            _wifi_seen_key = None
            _disarm(True)
            endpoint = None
        await asyncio.sleep_ms(350)


def _update_lights(state, ticks):
    global _last_light
    if time.ticks_diff(ticks, _last_light) < 45:
        return
    _last_light = ticks
    wave = (math.sin(ticks / 450) + 1) / 2
    for i, light in enumerate(_lights):
        if state == "needs-approval":
            duty = 60000 if (ticks // 150 + i % 2) % 2 == 0 else 3000
        elif state in ("approved", "done"):
            duty = 8000 + int(45000 * ((math.sin(ticks / 150 - i) + 1) / 2))
        elif state in ("denied", "failed"):
            duty = 24000 if (ticks // 350) % 2 == 0 else 0
        elif state == "working":
            duty = 5000 + int(wave * 23000)
        else:
            duty = 1500 + int(wave * 5000)
        light.duty_u16(duty)


def _prefer_system_secrets():
    for path in ("/", "/system"):
        while path in sys.path:
            sys.path.remove(path)
        sys.path.insert(0, path)
    for name in ("secrets", "ezwifi"):
        if name in sys.modules:
            del sys.modules[name]


def _start_network():
    global _wifi, _loop, _hosts, _port, _token, _wifi_status
    with open("/system/apps/beacon/config.json") as config_file:
        config = json.load(config_file)
    if config.get("wifi_enabled") is False:
        _wifi_status = "disabled"
        return
    hosts = _config_hosts(config)
    port = int(config["port"])
    token = config["token"]
    if not 1 <= port <= 65535 or not isinstance(token, str) or len(token) < 32:
        raise ValueError("invalid daemon pairing configuration")
    _hosts, _port, _token = hosts, port, token
    _prefer_system_secrets()
    import asyncio
    import ezwifi
    _wifi = ezwifi.EzWiFi(verbose=False)
    _loop = asyncio.get_event_loop()
    _wifi_tasks.append(_loop.create_task(_wifi_connect()))
    _wifi_tasks.append(_loop.create_task(_network_update()))


def init():
    global _serial_poll, _changed_at, _wifi_status
    _assets()
    _changed_at = time.ticks_ms()
    for pin in PINS:
        light = PWM(Pin(pin, Pin.OUT))
        light.freq(1000)
        light.duty_u16(0)
        _lights.append(light)
    _serial_poll = select.poll()
    _serial_poll.register(sys.stdin, select.POLLIN)
    try:
        _start_network()
    except (OSError, ValueError, TypeError, KeyError, ImportError) as exc:
        _wifi_status = "unavailable"
        print("beacon: Wi-Fi configuration unavailable", type(exc).__name__)


def on_exit():
    try:
        for task in _wifi_tasks:
            task.cancel()
    finally:
        _wifi_tasks.clear()
        try:
            for light in _lights:
                light.duty_u16(0)
                light.deinit()
        finally:
            _lights.clear()
            for pin in PINS:
                Pin(pin, Pin.OUT, value=0)


def update():
    global _shown, _shown_link, _last_link, _decision_released
    try:
        now = time.ticks_ms()
        if _loop is not None:
            _loop.run_until_complete(_yield_once())
        _serial_update(now)
        linked = _active_transport(now)
        if _last_link is not None and linked != _last_link:
            _disarm(True)
        _last_link = linked
        values = set(getattr(io, "pressed", ()))
        _handle_buttons(linked, values)
        if not linked:
            _assets()
            _offline(now, _wifi_status)
            _shown, _shown_link = None, None
            return None
        if not _detail_open:
            _assets()
            _browser(now, linked)
            _shown = {"state": "idle", "request_id": "", "query": _query_id}
        elif not _detail_id:
            _assets()
            _session_detail(now, linked)
            _shown = {"state": "idle", "request_id": "", "query": _query_id}
        elif not _detail_loaded:
            _assets()
            _background(now, CYAN)
            _header("REQUEST", linked)
            _text("LOADING...", 8, 43, 1, CYAN)
            _text("B BACK", 8, 105, 0, MUTED)
            _shown = {"state": "idle", "request_id": "", "query": _query_id}
        else:
            state = _snapshot.get("state", "expired")
            _render(_snapshot, now, linked)
            _shown = {"state": state, "request_id": _detail_id, "query": _query_id}
            if not _button("BUTTON_A", values) and not _button("BUTTON_C", values):
                _decision_released = True
            if state in ("approved", "denied") and _pending is None:
                _finish_decision(True, "allow" if state == "approved" else "deny")
        _shown_link = linked
        _update_lights(_snapshot.get("state", "idle"), now)
        return None
    except BaseException:
        on_exit()
        raise


def show_sample(state):
    global _wifi_status, _view, _page, _selected_key, _snapshot, _notice, _detail_loaded, _pending
    if state not in STATES and state not in ("idle-usb", "searching", "finding-mac", "no-link", "setup-needed", "approvals", "sessions"):
        raise ValueError("unknown sample state")
    sample = {
        "state": "idle" if state == "idle-usb" else state,
        "agent": "copilot",
        "tool": "bash",
        "summary": "printf 'badge-demo-ok\\n' > .beacon-demo-result" if state == "needs-approval" else "git status",
        "request_id": "sample",
        "project": "badge-beacon",
        "label": "c3a1",
        "truncated": state == "needs-approval",
    }
    previous = (_wifi_status, _view, _page, _selected_key, _snapshot, _notice, _detail_loaded, _pending)
    try:
        _detail_loaded, _pending = True, None
        if state == "idle-usb":
            _wifi_status = "failed"
        if state in ("approvals", "sessions"):
            rows = [
                {"key": "c1", "agent": "codex", "project": "badge-beacon", "label": "c3a1", "state": "needs-approval", "mode": "interactive", "pending": 1, "request_id": "r1"},
                {"key": "c2", "agent": "codex", "project": "website", "label": "d4b2", "state": "working", "mode": "unknown", "pending": 0},
                {"key": "g1", "agent": "copilot", "project": "badge-beacon", "label": "e5c3", "state": "needs-approval", "mode": "interactive", "pending": 1, "request_id": "r2"},
                {"key": "g2", "agent": "copilot", "project": "demo", "label": "f6d4", "state": "idle", "mode": "unknown", "pending": 0, "stale": True},
            ]
            if state == "approvals":
                rows = [row for row in rows if row["pending"]]
            _view, _page, _selected_key, _notice = state, 0, rows[0]["key"], ""
            _snapshot = {"state": "needs-approval", "catalog": {"view": state, "page": 0, "pages": 1,
                "total": len(rows), "sessions": rows, "groups": [
                    {"agent": "codex", "name": "OpenAI Codex", "sessions": 2, "pending": 1},
                    {"agent": "copilot", "name": "GitHub Copilot", "sessions": 2, "pending": 1}]}}
            _assets()
            _browser(1260, "wifi")
        else:
            _render(sample, 1260, "usb" if state == "idle-usb" else "wifi")
        display.update()
    finally:
        (_wifi_status, _view, _page, _selected_key, _snapshot, _notice, _detail_loaded, _pending) = previous


if __name__ == "__main__":
    from badgeware import run
    try:
        init()
        run(update)
    finally:
        on_exit()
