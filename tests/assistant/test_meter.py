# Copyright 2026 Metrum AI
# SPDX-License-Identifier: Apache-2.0

import http.client
import io
import json
import os
import unittest
from unittest.mock import patch
from urllib.parse import urlsplit

from meter import Meter


def response(body, status=200):
    reply = io.BytesIO(body)
    reply.status = status
    reply.getheader = lambda name, default: "text/event-stream"
    return reply


def post(meter, path="/v1/chat/completions", token=None, body=b'{"messages":["private prompt"]}'):
    url = urlsplit(meter.base_url)
    client = http.client.HTTPConnection(url.hostname, url.port, timeout=3)
    try:
        client.request("POST", path, body, {
            "Authorization": "Bearer " + (token or meter.token),
            "X-Private": "do not forward",
        })
        reply = client.getresponse()
        return reply.status, reply.read()
    finally:
        client.close()


class MeterTest(unittest.TestCase):
    def setUp(self):
        self.enterContext(patch.dict(os.environ, {"OPENAI_API_KEY": "test-only"}))
        self.upstream = self.enterContext(patch("meter.http.client.HTTPSConnection"))
        self.meter = self.enterContext(Meter())

    def test_stream_and_numeric_metadata_only(self):
        payload = b'data: {"choices":[{"delta":{"content":"private answer"}}]}\n\n'
        payload += b'data: {"usage":{"total_tokens":77}}\n\n'
        payload += b'data: {"usage":{"prompt_tokens":5,"completion_tokens":2,"total_tokens":7,"prompt_tokens_details":{"cached_tokens":3},"cost":0.25,"cost_currency":"USD","secret":"private metadata"}}\n\ndata: [DONE]\n\n'
        self.upstream.return_value.getresponse.side_effect = [response(payload), response(payload)]
        with self.meter.trial() as observation:
            for _ in range(2):
                self.assertEqual(post(self.meter), (200, payload))
        self.upstream.assert_called_with("api.openai.com", timeout=120)
        method, path, body, headers = self.upstream.return_value.request.call_args.args
        self.assertEqual((method, path, body), ("POST", "/v1/chat/completions", b'{"messages":["private prompt"]}'))
        self.assertEqual(headers, {"Authorization": "Bearer test-only", "Content-Type": "application/json", "Accept-Encoding": "identity"})
        self.assertEqual(observation.result["total_tokens"], 14)
        self.assertEqual(observation.result["prompt_tokens"], 10)
        self.assertEqual(observation.result["completion_tokens"], 4)
        self.assertEqual(observation.result["cost"], 0.5)
        self.assertEqual(observation.result["cost_currency"], "USD")
        self.assertEqual(observation.result["calls"][0]["cost"], 0.25)
        self.assertEqual(observation.result["calls"][0]["cost_currency"], "USD")
        self.assertEqual(observation.result["calls"][0]["cached_tokens"], 3)
        self.assertNotIn("private", json.dumps(observation.result))
        self.assertNotIn("test-only", json.dumps(observation.result))

    def test_responses_stream_terminal_usage(self):
        usage = {"input_tokens": 20, "output_tokens": 13, "total_tokens": 33,
                 "input_tokens_details": {"cached_tokens": 12},
                 "output_tokens_details": {"reasoning_tokens": 9}}
        payload = b'data: {"type":"response.created","response":{"usage":{"output_tokens":999}}}\n\n'
        payload += b"data: " + json.dumps({"type": "response.completed",
            "response": {"output": ["private"], "usage": usage}}).encode() + b"\n\n"
        self.upstream.return_value.getresponse.return_value = response(payload)
        with self.meter.trial() as observation:
            self.assertEqual(post(self.meter, "/v1/responses", body=b'{"reasoning":{"effort":"medium"},"input":"private"}'), (200, payload))
        self.assertEqual(observation.result["transports"], ["responses"])
        self.assertEqual(observation.result["reasoning_efforts"], ["medium"])
        self.assertEqual(self.upstream.return_value.request.call_args.args[1], "/v1/responses")
        for key, value in dict(prompt_tokens=20, completion_tokens=13, total_tokens=33,
                               cached_tokens=12, reasoning_tokens=9).items():
            self.assertEqual(observation.result[key], value)
        self.assertNotIn("private", json.dumps(observation.result))

    def test_destination_and_trial_isolation(self):
        self.assertEqual(post(self.meter)[0], 409)
        with self.meter.trial() as first:
            with self.assertRaises(RuntimeError), self.meter.trial():
                pass
            self.assertEqual(post(self.meter, token="wrong")[0], 403)
            self.assertEqual(post(self.meter, path="https://other.invalid/v1/chat/completions")[0], 404)
            self.upstream.assert_not_called()
            self.upstream.return_value.getresponse.return_value = response(b"", 307)
            self.assertEqual(post(self.meter)[0], 502)
        self.assertEqual(self.upstream.call_count, 1)
        self.assertEqual(first.result["calls"], [{"status": 307}])
        self.assertIsNone(first.result["total_tokens"])
        with self.meter.trial() as second:
            pass
        self.assertEqual(second.result["requests"], 0)
        self.assertEqual(second.result["total_tokens"], 0)

    def test_parallel_router_instances(self):
        with Meter() as candidate:
            with self.meter.trial() as baseline_trial, candidate.trial() as candidate_trial:
                self.assertEqual(post(candidate, token=self.meter.token)[0], 403)
                self.upstream.return_value.getresponse.side_effect = [
                    response(b'data: {"usage":{"total_tokens":3}}\n\n'),
                    response(b'data: {"usage":{"total_tokens":8}}\n\n'),
                ]
                self.assertEqual(post(candidate)[0], 200)
                self.assertEqual(post(self.meter)[0], 200)
            self.assertEqual(baseline_trial.result["total_tokens"], 8)
            self.assertEqual(candidate_trial.result["total_tokens"], 3)
            self.assertIsNone(candidate_trial.result["cost"])

    def test_incomplete_and_error_responses(self):
        replies = [response(b'data: {"usage":{"total_tokens":4}}\n\n'),
                   response(b'{"error":"sensitive detail"}', 429)]
        self.upstream.return_value.getresponse.side_effect = replies
        with self.meter.trial() as observation:
            self.assertEqual(post(self.meter)[0], 200)
            self.assertEqual(post(self.meter), (429, b'{"error":"sensitive detail"}'))
        self.assertEqual(observation.result["calls"], [{"status": 200, "total_tokens": 4}, {"status": 429}])
        self.assertIsNone(observation.result["total_tokens"])
        self.assertIsNone(observation.result["prompt_tokens"])


if __name__ == "__main__":
    unittest.main()
