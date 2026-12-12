#!/usr/bin/env python3
# Copyright 2026 Metrum AI
# SPDX-License-Identifier: Apache-2.0
"""Convert held-out canonical data to promptfoo JSON-extraction tests outside Git.

The task requests JSON tool calls in text. Native tool plumbing is tested by the
separate tool-result continuation e2e. Do not conflate these measurements.
"""
import argparse
import hashlib
import json
from pathlib import Path
import yaml

TEST_HASH = 'ade8207dd44c41942c965333ddb8b503f2bf210640904f78a29cbea4ca941361'


def build(rows):
    tests = []
    for index, row in enumerate(rows):
        answer = row['messages'][-1]
        declared = [t['function']['name'] for t in row.get('tools', [])]
        calls = answer.get('tool_calls', [])
        messages = row['messages'][:-1]
        if calls:
            # This is a model prompt added to chat history; the evaluation builder never executes it as SQL.
            messages = [{'role': 'system', 'content': 'Select tools from the following definitions. Return ONLY a JSON object with a tool_calls array of objects with function.name and function.arguments; arguments must be a JSON object or JSON-encoded object. Tool definitions: ' + json.dumps(row.get('tools', []))}] + messages  # noqa: S608  # nosec B608
            assertions = [{'type': 'is-json'}, {'type': 'contains-json', 'value': {
                'type': 'object', 'required': ['tool_calls'], 'properties': {'tool_calls': {
                    'type': 'array', 'items': {'type': 'object', 'required': ['function'],
                        'properties': {'function': {'type': 'object', 'required': ['name', 'arguments'],
                            'properties': {'name': {'enum': declared}, 'arguments': {'type': ['object', 'string']}}}}}}}}},
                {'type': 'python', 'value': 'file://scorers/tools.py'}]
        else:
            assertions = [{'type': 'llm-rubric', 'value': 'Evaluate correctness, relevance, instruction following and completeness. Do not favor verbosity. The answer must address the user without inventing tool results. Reference answer: ' + str(answer.get('content', ''))}]
        tests.append({'description': f'held-out-{index:03d}', 'vars': {'messages': json.dumps(messages),
            'expected': calls, 'declared': declared}, 'assert': assertions})
    return tests


def main():
    p = argparse.ArgumentParser(description=__doc__)
    p.add_argument('--test', type=Path, required=True)
    p.add_argument('--out', type=Path, required=True)
    a = p.parse_args()
    content = a.test.read_bytes()
    if hashlib.sha256(content).hexdigest() != TEST_HASH:
        p.error('held-out hash differs from preregistration')
    rows = [json.loads(line) for line in content.splitlines()]
    if len(rows) != 300 or sum(bool(r['messages'][-1].get('tool_calls')) for r in rows) != 200:
        p.error('expected frozen 300-case cohort with 200 tool targets and 100 text targets')
    a.out.write_text(yaml.safe_dump(build(rows), sort_keys=False))

if __name__ == '__main__':
    main()
