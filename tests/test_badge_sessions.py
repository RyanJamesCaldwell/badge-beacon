import io
import json
import types
import unittest
from unittest import mock

from test_badge_transport import Clock, load_beacon


class BadgeSessionTests(unittest.TestCase):
    def setUp(self):
        self.app = load_beacon()
        self.app.time = Clock()
        self.app.time.now = 1000
        self.app._usb_at = 1000
        self.app.io = types.SimpleNamespace(
            BUTTON_A=1, BUTTON_B=2, BUTTON_C=3, BUTTON_UP=4,
            BUTTON_DOWN=5, pressed=set(),
        )
        self.patches = [mock.patch.object(self.app, name) for name in (
            "_serial_update", "_assets", "_browser", "_session_detail",
            "_render", "_background", "_header", "_text", "_update_lights",
        )]
        for patch in self.patches:
            patch.start()
            self.addCleanup(patch.stop)

    def snapshot(self, rows=None, state="needs-approval", request_id="first", page=None, pages=1, query=None):
        if rows is None:
            rows = [self.row("first-key", request_id="first")]
        return {
            "state": state, "agent": "codex", "request_id": request_id,
            "project": "beacon", "label": "abcd", "query": self.app._query_id if query is None else query,
            "catalog": {"view": self.app._view, "page": self.app._page if page is None else page,
                        "pages": pages, "total": len(rows), "groups": [], "sessions": rows},
        }

    @staticmethod
    def row(key, request_id="", project="beacon"):
        return {"key": key, "agent": "codex", "project": project, "label": key[-4:],
                "state": "working", "mode": "unknown", "pending": bool(request_id), "request_id": request_id}

    def receive(self, **kwargs):
        self.assertTrue(self.app._set_snapshot(self.snapshot(**kwargs), "usb"))

    def press(self, *buttons):
        self.app.io.pressed = set(buttons)
        self.app.update()

    def open_detail(self):
        self.receive()
        self.press(2)
        self.assertTrue(self.app._detail_open)
        self.assertEqual(self.app._detail_id, "first")
        self.assertFalse(self.app._detail_loaded)

    def test_list_navigation_buttons_never_create_a_decision(self):
        self.receive()
        self.press(1)
        self.assertIsNone(self.app._pending)
        self.press()
        self.press(3)
        self.assertEqual(self.app._view, "sessions")
        self.assertIsNone(self.app._pending)
        self.assertFalse(self.app._detail_open)

    def test_detail_requires_matching_query_response_render_and_fresh_press(self):
        self.open_detail()
        generation = self.app._query_id
        self.press(1)
        self.assertIsNone(self.app._pending)
        self.receive(query=generation - 1)
        self.assertFalse(self.app._detail_loaded)
        self.receive(request_id="other")
        self.assertFalse(self.app._detail_loaded)
        self.receive()
        self.assertTrue(self.app._detail_loaded)
        self.press(1)  # Held across the fetch and render is not a new decision.
        self.assertIsNone(self.app._pending)
        self.press()
        self.press(1)
        self.assertEqual(self.app._pending, {"id": "first", "decision": "allow"})

    def test_press_in_the_first_render_frame_is_not_a_decision(self):
        self.open_detail()
        self.receive()
        self.press(3)
        self.assertIsNone(self.app._pending)
        self.press()
        self.press(3)
        self.assertEqual(self.app._pending, {"id": "first", "decision": "deny"})

    def test_conflicting_buttons_require_both_to_be_released(self):
        self.open_detail()
        self.receive()
        self.press()
        self.press(1, 3)
        self.assertIsNone(self.app._pending)
        self.assertFalse(self.app._decision_released)
        self.press(3)  # Releasing only A does not arm C.
        self.assertIsNone(self.app._pending)
        self.press(1, 3)
        self.assertIsNone(self.app._pending)
        self.press(1)  # Releasing only C does not arm A.
        self.assertIsNone(self.app._pending)
        self.press()
        self.press(3)
        self.assertEqual(self.app._pending, {"id": "first", "decision": "deny"})

    def test_held_button_then_conflicting_press_cannot_allow(self):
        self.open_detail()
        self.press(1)  # Held while the detail is still loading.
        self.receive()
        self.press(1)
        self.press(1, 3)
        self.assertIsNone(self.app._pending)
        self.press(3)
        self.assertIsNone(self.app._pending)
        self.press()
        self.press(1)
        self.assertEqual(self.app._pending, {"id": "first", "decision": "allow"})

    def test_selection_survives_row_reordering_by_key(self):
        rows = [self.row("one", "first"), self.row("two", "second")]
        self.receive(rows=rows)
        self.press(5)
        self.assertEqual(self.app._selected_key, "two")
        self.receive(rows=list(reversed(rows)))
        self.press()
        self.press(2)
        self.assertEqual(self.app._detail_id, "second")

    def test_paging_invalidates_loaded_detail_and_fetches_new_page(self):
        rows = [self.row("one", "first"), self.row("two", "second")]
        self.receive(rows=rows, pages=2)
        self.press(5)
        self.press()
        old_generation = self.app._query_id
        self.press(5)
        self.assertEqual(self.app._page, 1)
        self.assertGreater(self.app._query_id, old_generation)
        self.assertFalse(self.app._detail_loaded)
        self.receive(rows=[self.row("three", "third")], page=1, pages=2)
        self.press()
        self.press(2)
        self.assertEqual(self.app._detail_id, "third")

    def test_removed_sessions_can_clamp_the_last_page(self):
        self.app._page = 3
        self.receive(rows=[self.row("remaining")], page=0, pages=1)
        self.assertEqual(self.app._page, 0)
        self.assertEqual(self.app._selected_key, "remaining")
        self.assertIsNotNone(self.app._catalog())

    def test_read_only_session_detail_cannot_approve_another_queue_head(self):
        self.receive(rows=[self.row("idle")])
        self.press(2)
        self.assertTrue(self.app._detail_open)
        self.assertIsNone(self.app._detail_id)
        self.press()
        self.press(1)
        self.assertIsNone(self.app._pending)
        self.press()
        self.press(3)
        self.assertIsNone(self.app._pending)

    def test_read_only_session_detail_refreshes_current_state(self):
        row = self.row("live-session")
        self.receive(rows=[row], state="working")
        self.press(2)
        self.assertEqual(self.app._detail_row["state"], "working")
        row = dict(row, state="idle", stale=True)
        self.receive(rows=[row], state="idle")
        self.assertTrue(self.app._detail_open)
        self.assertEqual(self.app._detail_row["state"], "idle")
        self.assertTrue(self.app._detail_row["stale"])
        self.assertIsNone(self.app._detail_id)

    def test_read_only_session_detail_returns_to_list_when_row_disappears(self):
        self.receive(rows=[self.row("closed-session")], state="working")
        self.press(2)
        self.receive(rows=[], state="idle", request_id="")
        self.assertFalse(self.app._detail_open)
        self.assertIsNone(self.app._detail_row)
        self.assertIn("closed", self.app._notice)
        self.assertIsNone(self.app._pending)

    def test_new_pending_request_does_not_promote_read_only_detail(self):
        self.receive(rows=[self.row("same-session")], state="working")
        self.press(2)
        self.receive(rows=[self.row("same-session", "new-request")], request_id="new-request")
        self.assertTrue(self.app._detail_open)
        self.assertEqual(self.app._detail_row["pending"], 1)
        self.assertIsNone(self.app._detail_id)
        self.assertFalse(self.app._detail_loaded)
        self.press()
        self.press(1)
        self.assertIsNone(self.app._pending)
        self.press()
        self.press(3)
        self.assertIsNone(self.app._pending)
        self.press()
        self.press(2)  # Back to the list.
        self.press()
        self.press(2)  # Explicitly open the now-pending request.
        self.assertEqual(self.app._detail_id, "new-request")
        self.assertFalse(self.app._detail_loaded)

    def test_expired_selected_request_cannot_resolve_a_new_head(self):
        self.open_detail()
        self.receive(state="expired")
        self.press()
        self.press(1)
        self.assertIsNone(self.app._pending)
        self.app._render.assert_called_with(self.app._snapshot, 1000, "usb")

    def test_back_and_transport_loss_disarm_detail(self):
        self.open_detail()
        self.receive()
        self.press()
        self.press(2)
        self.assertFalse(self.app._detail_open)
        self.assertFalse(self.app._detail_loaded)
        self.assertIsNone(self.app._pending)
        self.receive()
        self.press()
        self.press(2)
        self.receive()
        self.press()
        self.app.time.now = 4000
        with mock.patch.object(self.app, "_offline"):
            self.press(1)
        self.assertIsNone(self.app._pending)
        self.assertFalse(self.app._detail_loaded)

    def test_confirmed_or_rejected_decision_returns_to_approvals(self):
        self.open_detail()
        self.app._finish_decision(True, "allow")
        self.assertEqual(self.app._view, "approvals")
        self.assertFalse(self.app._detail_open)
        self.assertEqual(self.app._notice, "Allowed")
        self.app._finish_decision(False)
        self.assertIn("check CLI", self.app._notice)
        self.assertIsNone(self.app._pending)

    def test_usb_only_configuration_does_not_require_hosts_or_wifi(self):
        data = io.StringIO('{"wifi_enabled":false}')
        with mock.patch("builtins.open", return_value=data), mock.patch.object(self.app, "_config_hosts") as hosts:
            self.app._start_network()
        hosts.assert_not_called()
        self.assertEqual(self.app._wifi_status, "disabled")
        self.assertIsNone(self.app._wifi)
        self.assertIsNone(self.app._loop)

    def test_state_query_escapes_id_and_tracks_navigation_generation(self):
        self.app._detail_id = "id&query=bad"
        self.app._query_id = 12
        path = self.app._state_path(self.app._query())
        self.assertIn("&query=12&", path)
        self.assertIn("request_id=id%26query%3Dbad", path)


class BadgeSerialInputTests(unittest.TestCase):
    def setUp(self):
        self.app = load_beacon()
        self.app.time = Clock()
        self.app.time.now = 1000

    def feed(self, data):
        stream = io.StringIO(data)

        class Poll:
            def poll(self, timeout):
                return stream.tell() < len(data)

        self.app._serial_poll = Poll()
        with mock.patch.object(self.app.sys, "stdin", stream), mock.patch.object(self.app, "_send_serial"):
            while stream.tell() < len(data):
                self.app._serial_update(1000)

    def test_non_object_json_frames_do_not_crash_the_app(self):
        with mock.patch.object(self.app, "_set_snapshot") as receive:
            self.feed('@beacon []\n@beacon null\n@beacon 1\n@beacon {"type":"state","state":{"state":"idle"}}\n')
        receive.assert_called_once_with({"state": "idle"}, "usb")

    def test_oversized_frame_is_discarded_until_newline(self):
        with mock.patch.object(self.app, "_set_snapshot") as receive:
            self.feed('@beacon ' + 'é' * 3000 + '@beacon {"type":"state","state":{"state":"idle"}}\n'
                      '@beacon {"type":"state","state":{"state":"idle"}}\n')
        receive.assert_called_once_with({"state": "idle"}, "usb")

    def test_usb_poll_includes_current_view_page_request_and_generation(self):
        self.app._view, self.app._page, self.app._query_id = "sessions", 2, 15
        self.app._detail_id = "selected"
        self.app._serial_poll = types.SimpleNamespace(poll=lambda timeout: False)
        with mock.patch.object(self.app, "_send_serial") as send:
            self.app._serial_update(1000)
        send.assert_any_call({"type": "poll", "view": "sessions", "page": 2, "query": 15, "request_id": "selected"})

    def test_only_boolean_true_confirms_a_decision(self):
        self.app._pending = {"id": "selected", "decision": "allow"}
        self.feed('@beacon {"type":"ack","id":"selected","ok":"false"}\n')
        self.assertIsNone(self.app._pending)
        self.assertIn("check CLI", self.app._notice)


# Printable ASCII advance widths measured from the supported firmware's fonts.
# These numbers are layout fixtures; font bitmaps remain on the user's badge.
FONT_WIDTHS = (
    "34677884667646467777777777445657877777777777777777777777777666574777777775777777777777777776567",
    "458:8<95559857588888888888556769:999999998899;:99999:99;999585685888887884684<888878788<8885458",
    "66:?=C?688;;6;6<==========668;8=@====<<==;<=<==========A==<8<8;=8===>=;==77<7A>=>===:==A==<858=",
    "35798;95667656568888888888456668;88787788668798888888899887666775887887885585:88887868898877478",
)
FONT_HEIGHTS = (11, 16, 28, 13)


def text_size(text, font):
    widths = FONT_WIDTHS[font]
    return sum(ord(widths[ord(char) - 32 if 32 <= ord(char) < 127 else 31]) - 48 for char in text), FONT_HEIGHTS[font]


class BadgeRenderingTests(unittest.TestCase):
    def setUp(self):
        self.app = load_beacon()
        self.app.time = Clock()
        self.app._fonts = [0, 1, 2, 3]
        self.drawn = []
        self.rectangles = []
        self.app.screen = types.SimpleNamespace(
            font=0, brush=None, clear=lambda: None,
            draw=lambda shape: self.rectangles.append(shape),
            measure_text=lambda text: text_size(text, self.app.screen.font),
            text=lambda text, x, y: self.drawn.append((text, x, y, self.app.screen.font)),
        )
        self.app.shapes = types.SimpleNamespace(
            rectangle=lambda *args: args, rounded_rectangle=lambda *args: args,
            circle=lambda *args: args, line=lambda *args: args,
        )

    def assert_text_fits(self):
        for text, x, y, font in self.drawn:
            width, height = text_size(text, font)
            self.assertGreaterEqual(x, 0)
            self.assertGreaterEqual(y, 0)
            self.assertLessEqual(x + width, 160, text)
            self.assertLessEqual(y + height, 116, text)

    def test_four_rows_two_cli_groups_fit_and_keep_session_labels(self):
        groups = [{"agent": "codex", "name": "OpenAI Codex", "sessions": 2, "pending": 2},
                  {"agent": "copilot", "name": "GitHub Copilot", "sessions": 2, "pending": 0}]
        rows = []
        for i in range(4):
            rows.append({"key": str(i), "agent": "codex" if i < 2 else "copilot",
                         "project": "a-project-name-that-is-much-too-long", "label": "id" + str(i).zfill(4),
                         "state": "working", "mode": "unknown", "pending": 1 if i < 2 else 0, "stale": i == 3})
        self.app._selected_key = "0"
        self.app._snapshot = {"state": "needs-approval", "catalog": {
            "view": "approvals", "page": 0, "pages": 1, "total": 4, "groups": groups, "sessions": rows}}
        self.app._browser(1000, "usb")
        for label in ("#id0000", "#id0001", "#id0002", "#id0003"):
            self.assertTrue(any(label in text for text, _, _, _ in self.drawn), label)
        self.assert_text_fits()
        headings = [call for call in self.drawn if call[0].startswith(("OpenAI", "GitHub"))]
        self.assertEqual(len(headings), 2)
        for _, _, heading_y, font in headings:
            for rect in self.rectangles:
                if len(rect) == 5 and rect[:1] == (5,):
                    self.assertFalse(rect[1] < heading_y + FONT_HEIGHTS[font] and rect[1] + rect[3] > heading_y,
                                     "selected row paints over a group heading")

    def test_request_explanations_and_controls_fit_real_font_metrics(self):
        self.app._detail_loaded = True
        self.app._approval({"agent": "copilot", "tool": "a-very-long-tool-name", "summary": "a long command " * 20,
                            "project": "a-long-project-name", "label": "abcdef"}, 1000, "wifi")
        self.assert_text_fits()
        labels = [text for text, _, _, _ in self.drawn]
        self.assertIn("CHECK FULL CLI REQUEST", labels)
        self.assertIn("A ALLOW   C DENY", labels)
        self.assertIn("B BACK", labels)

    def test_expired_request_never_claims_tool_was_blocked(self):
        self.app._expired({"state": "expired"}, 1000, "usb")
        labels = [text for text, _, _, _ in self.drawn]
        self.assertIn("CLOSED", labels)
        self.assertIn("CHECK CLI", labels)
        self.assertNotIn("TOOL BLOCKED", labels)
        self.assert_text_fits()

    def test_read_only_detail_announces_new_approval_without_decision_buttons(self):
        self.app._detail_row = {"agent": "codex", "project": "beacon", "label": "abcd",
                                "state": "working", "pending": 1, "mode": "unknown"}
        self.app._session_detail(1000, "usb")
        labels = [text for text, _, _, _ in self.drawn]
        self.assertIn("1 approval waiting", labels)
        self.assertIn("B BACK TO LIST", labels)
        self.assertFalse(any("ALLOW" in text or "DENY" in text for text in labels))
        self.assert_text_fits()

    def test_list_samples_preserve_live_navigation_and_pending_input(self):
        original_snapshot = {"state": "working", "summary": "live state"}
        original_pending = {"id": "live-request", "decision": "deny"}
        self.app._snapshot = original_snapshot
        self.app._pending = original_pending
        self.app._view, self.app._page, self.app._selected_key = "sessions", 2, "live-key"
        self.app.display = types.SimpleNamespace(update=lambda: None)
        for state in ("approvals", "sessions"):
            self.app.show_sample(state)
            self.assertIs(self.app._snapshot, original_snapshot)
            self.assertIs(self.app._pending, original_pending)
            self.assertEqual((self.app._view, self.app._page, self.app._selected_key), ("sessions", 2, "live-key"))


if __name__ == "__main__":
    unittest.main()
