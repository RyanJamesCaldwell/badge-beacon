import asyncio
import importlib.util
from pathlib import Path
import struct
import sys
import types
import unittest
from unittest import mock


ROOT = Path(__file__).resolve().parents[1]


def load_beacon():
    machine = types.ModuleType("machine")
    machine.Pin = type("Pin", (), {"board": types.SimpleNamespace(CL0=0, CL1=1, CL2=2, CL3=3)})
    machine.PWM = object
    badgeware = types.ModuleType("badgeware")
    for name in ("Image", "PixelFont", "SpriteSheet", "display", "io", "screen", "shapes"):
        setattr(badgeware, name, types.SimpleNamespace())
    badgeware.brushes = types.SimpleNamespace(color=lambda *values: values)
    spec = importlib.util.spec_from_file_location("beacon_test", ROOT / "badge/beacon/__init__.py")
    module = importlib.util.module_from_spec(spec)
    with mock.patch.dict(sys.modules, {"machine": machine, "badgeware": badgeware}):
        spec.loader.exec_module(module)
    return module


def dns_name(host):
    return b"".join(bytes((len(label),)) + label.encode("ascii") for label in host.split(".")) + b"\0"


def dns_response(host, address, answer_name=b"\xc0\x0c"):
    header = struct.pack("!HHHHHH", 0x5055, 0x8400, 1, 1, 0, 0)
    question = dns_name(host) + struct.pack("!HH", 1, 1)
    record = answer_name + struct.pack("!HHIH", 1, 0x8001, 120, 4) + bytes(address)
    return header + question + record


class Clock:
    now = 0

    def ticks_ms(self):
        return self.now

    @staticmethod
    def ticks_diff(a, b):
        return a - b

    @staticmethod
    def ticks_add(a, b):
        return a + b


class BadgeTransportTests(unittest.TestCase):
    def setUp(self):
        self.beacon = load_beacon()
        self.clock = Clock()
        self.beacon.time = self.clock

    def test_prefers_disk_root_and_discards_cached_modules(self):
        paths = ["", "/", "/lib", "/system"]
        cached = {"secrets": object(), "ezwifi": object()}
        with mock.patch.object(sys, "path", paths), mock.patch.dict(sys.modules, cached):
            self.beacon._prefer_system_secrets()
            self.assertEqual(sys.path[:2], ["/system", "/"])
            self.assertNotIn("secrets", sys.modules)
            self.assertNotIn("ezwifi", sys.modules)

    def test_host_lists_require_valid_local_addresses(self):
        hosts = ["studio-mac.local", "198.51.100.24"]
        self.assertEqual(self.beacon._config_hosts({"hosts": hosts}), hosts)
        for invalid in ([], ["bad\r\nHost: injected"], ["300.1.1.1"], ["example.com"]):
            with self.subTest(hosts=invalid), self.assertRaises(ValueError):
                self.beacon._config_hosts({"hosts": invalid})

    def test_mdns_reads_compressed_ipv4_and_ignores_other_names(self):
        packet = dns_response("Studio-Mac.local", (198, 51, 100, 24))
        self.assertEqual(self.beacon._mdns_address(packet, "studio-mac.local"), "198.51.100.24")
        self.assertIsNone(self.beacon._mdns_address(packet, "other.local"))
        self.assertIsNone(self.beacon._mdns_address(b"\0\0" + packet[2:], "studio-mac.local"))
        self.assertIsNone(self.beacon._mdns_address(
            dns_response("studio.local", (127, 0, 0, 1)), "studio.local"
        ))
        with self.assertRaises(ValueError):
            self.beacon._mdns_address(dns_response("studio.local", (1, 2, 3, 4), b"\xc0\xff"), "studio.local")

    def test_wifi_snapshot_wins_until_usb_fallback_is_fresh(self):
        self.clock.now = 1000
        self.beacon._set_snapshot({"state": "working"}, "wifi")
        self.clock.now = 1200
        self.beacon._set_snapshot({"state": "idle"}, "usb")
        self.assertEqual(self.beacon._snapshot["state"], "working")
        self.assertEqual(self.beacon._active_transport(1200), "wifi")
        self.clock.now = 2900
        self.beacon._set_snapshot({"state": "idle"}, "usb")
        self.assertEqual(self.beacon._snapshot["state"], "idle")
        self.assertEqual(self.beacon._active_transport(2900), "usb")
        self.assertIsNone(self.beacon._active_transport(4800))

    def test_handover_clears_pending_decision_and_requires_fresh_detail(self):
        self.clock.now = 1000
        self.beacon._usb_at = 1000
        self.beacon._pending = {"id": "previous", "decision": "allow"}
        self.beacon._set_snapshot({"state": "needs-approval", "request_id": "previous"}, "wifi")
        self.assertIsNone(self.beacon._pending)
        self.assertIsNone(self.beacon._usb_at)
        self.assertEqual(self.beacon._active_transport(1000), "wifi")
        self.beacon._set_snapshot({"state": "needs-approval", "request_id": "new"}, "wifi")
        self.assertIsNone(self.beacon._pending)

    def test_queue_head_is_not_a_detail_approval_screen(self):
        self.clock.now = 1000
        self.beacon._usb_at = 1000
        self.beacon._snapshot = {"state": "needs-approval", "request_id": "new"}
        self.beacon._shown = {"state": "needs-approval", "request_id": "old"}
        self.beacon._shown_link = "usb"
        self.beacon.io = types.SimpleNamespace(BUTTON_A=1, BUTTON_C=3, pressed={1})
        with (
            mock.patch.object(self.beacon, "_serial_update"),
            mock.patch.object(self.beacon, "_assets"),
            mock.patch.object(self.beacon, "_browser"),
            mock.patch.object(self.beacon, "_update_lights"),
        ):
            self.beacon.update()
            self.beacon.update()
        self.assertIsNone(self.beacon._pending)

    def test_exit_cancels_wifi_tasks_and_turns_off_pins(self):
        tasks = [mock.Mock(), mock.Mock()]
        self.beacon._wifi_tasks = tasks[:]

        class Pin:
            OUT = 1
            writes = []

            def __init__(self, pin, mode, value):
                self.writes.append((pin, value))

        with mock.patch.object(self.beacon, "Pin", Pin):
            self.beacon.on_exit()
        for task in tasks:
            task.cancel.assert_called_once_with()
        self.assertEqual(self.beacon._wifi_tasks, [])
        self.assertEqual(Pin.writes, [(0, 0), (1, 0), (2, 0), (3, 0)])

    def test_exit_turns_off_pins_even_if_task_cancellation_fails(self):
        task = mock.Mock()
        task.cancel.side_effect = RuntimeError("cancel failed")
        self.beacon._wifi_tasks = [task]

        class Pin:
            OUT = 1
            writes = []

            def __init__(self, pin, mode, value):
                self.writes.append((pin, value))

        with mock.patch.object(self.beacon, "Pin", Pin), self.assertRaises(RuntimeError):
            self.beacon.on_exit()
        self.assertEqual(Pin.writes, [(0, 0), (1, 0), (2, 0), (3, 0)])


class BadgeDiscoveryTests(unittest.IsolatedAsyncioTestCase):
    async def asyncSetUp(self):
        self.beacon = load_beacon()
        self.beacon.time = Clock()
        self.beacon._hosts = ["studio-mac.local", "198.51.100.24"]
        self.events = []

    async def test_resolved_local_name_is_tried_before_ipv4(self):
        async def resolve(host):
            self.events.append(("resolve", host))
            return "198.51.100.9"

        async def exchange(host, address, method, path, body):
            self.events.append(("http", host, address))
            return {"state": "idle"}

        async def wait_for_ms(awaitable, timeout):
            return await asyncio.wait_for(awaitable, timeout / 1000)

        with (
            mock.patch.object(self.beacon, "_resolve_local", resolve),
            mock.patch.object(self.beacon, "_http_exchange", exchange),
            mock.patch.object(asyncio, "wait_for_ms", wait_for_ms, create=True),
        ):
            endpoint = await self.beacon._find_daemon()
        self.assertEqual(endpoint, ("studio-mac.local", "198.51.100.9"))
        self.assertEqual(self.events, [
            ("resolve", "studio-mac.local"),
            ("http", "studio-mac.local", "198.51.100.9"),
        ])

    async def test_unresolved_local_name_falls_back_to_ipv4(self):
        async def resolve(host):
            self.events.append(("resolve", host))
            return None

        async def exchange(host, address, method, path, body):
            self.events.append(("http", host, address))
            return {"state": "idle"}

        async def wait_for_ms(awaitable, timeout):
            return await asyncio.wait_for(awaitable, timeout / 1000)

        with (
            mock.patch.object(self.beacon, "_resolve_local", resolve),
            mock.patch.object(self.beacon, "_http_exchange", exchange),
            mock.patch.object(asyncio, "wait_for_ms", wait_for_ms, create=True),
        ):
            endpoint = await self.beacon._find_daemon()
        self.assertEqual(endpoint, ("198.51.100.24", "198.51.100.24"))
        self.assertEqual(self.events, [
            ("resolve", "studio-mac.local"),
            ("http", "198.51.100.24", "198.51.100.24"),
        ])

    async def test_unreachable_local_result_falls_back_to_ipv4(self):
        async def resolve(host):
            self.events.append(("resolve", host))
            return "198.51.100.9"

        async def exchange(host, address, method, path, body):
            self.events.append(("http", host, address))
            if host.endswith(".local"):
                raise OSError("unreachable")
            return {"state": "idle"}

        async def wait_for_ms(awaitable, timeout):
            return await asyncio.wait_for(awaitable, timeout / 1000)

        with (
            mock.patch.object(self.beacon, "_resolve_local", resolve),
            mock.patch.object(self.beacon, "_http_exchange", exchange),
            mock.patch.object(asyncio, "wait_for_ms", wait_for_ms, create=True),
        ):
            endpoint = await self.beacon._find_daemon()
        self.assertEqual(endpoint, ("198.51.100.24", "198.51.100.24"))
        self.assertEqual(self.events, [
            ("resolve", "studio-mac.local"),
            ("http", "studio-mac.local", "198.51.100.9"),
            ("http", "198.51.100.24", "198.51.100.24"),
        ])

    async def test_http_exchange_uses_bearer_and_encoded_body_length(self):
        response = b'{"status":"ok"}'

        class Reader:
            lines = iter([b"HTTP/1.1 200 OK\r\n", b"Content-Length: 15\r\n", b"\r\n"])

            async def readline(self):
                return next(self.lines)

            async def readexactly(self, length):
                if length != len(response):
                    raise AssertionError("incorrect response length")
                return response

        class Writer:
            def write(self, data):
                self.data = data

            async def drain(self):
                pass

            def close(self):
                self.closed = True

            async def wait_closed(self):
                pass

        writer = Writer()

        async def open_connection(address, port):
            self.assertEqual((address, port), ("198.51.100.9", 8787))
            return Reader(), writer

        self.beacon._token = "x" * 48
        body = '{"label":"é"}'
        with mock.patch.object(asyncio, "open_connection", open_connection):
            result = await self.beacon._http_exchange("studio.local", "198.51.100.9", "POST", "/seen", body)
        headers, sent_body = writer.data.split(b"\r\n\r\n", 1)
        self.assertIn(b"Authorization: Bearer " + b"x" * 48, headers)
        self.assertIn(b"Content-Length: " + str(len(body.encode())).encode(), headers)
        self.assertEqual(sent_body, body.encode())
        self.assertEqual(result, {"status": "ok"})
        self.assertTrue(writer.closed)

    async def test_mdns_timeout_yields_instead_of_blocking_animation(self):
        clock = self.beacon.time
        yielded = []

        class Datagram:
            def setblocking(self, value):
                self.nonblocking = not value

            def sendto(self, packet, destination):
                self.destination = destination

            def close(self):
                self.closed = True

        class Poll:
            def register(self, sock, flags):
                self.sock = sock

            def poll(self, timeout):
                self_timeout = timeout
                if self_timeout != 0:
                    raise AssertionError("DNS polling must not block")
                return []

        sock = Datagram()

        async def sleep_ms(delay):
            yielded.append(delay)
            clock.now += delay
            await asyncio.sleep(0)

        with (
            mock.patch.object(self.beacon.socket, "socket", return_value=sock),
            mock.patch.object(self.beacon.select, "poll", return_value=Poll()),
            mock.patch.object(asyncio, "sleep_ms", sleep_ms, create=True),
        ):
            result = await self.beacon._resolve_local("studio-mac.local")
        self.assertIsNone(result)
        self.assertTrue(sock.nonblocking)
        self.assertTrue(sock.closed)
        self.assertEqual(sock.destination, ("224.0.0.251", 5353))
        self.assertGreater(len(yielded), 1)
        self.assertEqual(clock.now, 300)

    async def test_mdns_ignores_wrong_source_before_accepting_answer(self):
        packet = dns_response("studio.local", (198, 51, 100, 9))
        clock = self.beacon.time

        class Datagram:
            responses = [(packet, ("198.51.100.9", 9999)), (packet, ("198.51.100.9", 5353))]

            def setblocking(self, value):
                pass

            def sendto(self, data, destination):
                self.query = data

            def recvfrom(self, size):
                return self.responses.pop(0)

            def close(self):
                self.closed = True

        class Poll:
            def register(self, sock, flags):
                pass

            def poll(self, timeout):
                return [True]

        sock = Datagram()

        async def sleep_ms(delay):
            clock.now += delay
            await asyncio.sleep(0)

        with (
            mock.patch.object(self.beacon.socket, "socket", return_value=sock),
            mock.patch.object(self.beacon.select, "poll", return_value=Poll()),
            mock.patch.object(asyncio, "sleep_ms", sleep_ms, create=True),
        ):
            result = await self.beacon._resolve_local("studio.local")
        self.assertEqual(result, "198.51.100.9")
        self.assertEqual(clock.now, 20)
        self.assertEqual(sock.query[:2], b"\x50\x55")
        self.assertEqual(sock.query[-4:], b"\x00\x01\x80\x01")
        self.assertTrue(sock.closed)

    async def test_daemon_failures_back_off_and_wifi_loss_clears_link(self):
        class StopLoop(Exception):
            pass

        delays = []

        async def no_daemon():
            return None

        async def sleep_ms(delay):
            delays.append(delay)
            if len(delays) == 7:
                raise StopLoop()
            await asyncio.sleep(0)

        self.beacon._wifi = types.SimpleNamespace(isconnected=lambda: True)
        with (
            mock.patch.object(self.beacon, "_find_daemon", no_daemon),
            mock.patch.object(asyncio, "sleep_ms", sleep_ms, create=True),
        ):
            with self.assertRaises(StopLoop):
                await self.beacon._network_update()
        self.assertEqual(delays, [500, 1000, 2000, 4000, 8000, 15000, 15000])

        self.beacon._wifi_at = 1000
        self.beacon._wifi = types.SimpleNamespace(isconnected=lambda: False)

        async def stop_after_disconnect(delay):
            raise StopLoop()

        with mock.patch.object(asyncio, "sleep_ms", stop_after_disconnect, create=True):
            with self.assertRaises(StopLoop):
                await self.beacon._network_update()
        self.assertIsNone(self.beacon._wifi_at)


if __name__ == "__main__":
    unittest.main()
