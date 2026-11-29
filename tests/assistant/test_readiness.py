# Copyright 2026 Metrum AI
# SPDX-License-Identifier: Apache-2.0
import json
import threading
import unittest
from http.server import BaseHTTPRequestHandler, HTTPServer
from unittest.mock import patch

from readiness import ReadinessFailure, wait_for_assistant


class FixtureReadinessTest(unittest.TestCase):
    def probe(self, replies, timeout=60):
        paths = []
        class Handler(BaseHTTPRequestHandler):
            def do_GET(self):
                paths.append((self.path, self.headers.get("Authorization")))
                status, body = replies.pop(0)
                self.send_response(status)
                self.end_headers()
                self.wfile.write(json.dumps(body).encode())
            def log_message(self, *args):
                pass
        server = HTTPServer(("127.0.0.1",0),Handler)
        thread = threading.Thread(target=server.serve_forever,kwargs={"poll_interval":0.01})
        thread.start()
        try:
            wait_for_assistant(f"http://127.0.0.1:{server.server_port}/custom/", "a","b",timeout)
        finally:
            server.shutdown()
            thread.join()
            server.server_close()
        return paths

    def test_explicit_starting_then_authenticated_ready(self):
        with patch("readiness.time.sleep") as sleep:
            paths = self.probe([(202,{"runtime":{"state":"starting"}})]*4 +
                               [(200,{"agents":{"default":{}},"runtime":{"state":"ready"}}), (200,{"ok":True,"source":"basic","subject":"a"})])
        self.assertEqual([1,2,4,4],[c.args[0] for c in sleep.call_args_list])
        self.assertEqual(paths,[("/custom/api/assistant/info","Basic YTpi")]*5+[("/admin/auth/me","Basic YTpi")])

    def test_terminal_responses_are_never_retried(self):
        for reply in [(503,{"runtime":{"state":"starting"}}),(403,{}),(302,{}),(202,{}),(202,{"runtime":None}),(200,{"agents":{}}),
                      (200,{"agents":{"default":{}},"runtime":{"state":"starting"}}),
                      (200,{"agents":{"default":{}},"runtime":{"state":"failed"}})]:
            with self.subTest(reply=reply), self.assertRaises(ReadinessFailure), patch("readiness.time.sleep",side_effect=AssertionError):
                self.probe([reply])

    def test_identity_and_startup_deadline(self):
        with self.assertRaisesRegex(ReadinessFailure,"identity"):
            self.probe([(200,{"agents":{"default":{}}}),(200,{"ok":True,"source":"basic","subject":""})])
        with self.assertRaisesRegex(ReadinessFailure,"timeout"):
            self.probe([(202,{"runtime":{"state":"starting"}})],timeout=0.05)
