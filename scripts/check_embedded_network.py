# Copyright 2026 Metrum AI
# SPDX-License-Identifier: Apache-2.0
"""Trace every thread and descendant of the embedded tool-call integration test on Linux."""

import pathlib
import re
import subprocess
import sys
import tempfile


def observe(directory, name, command):
    prefix = directory / name
    result = subprocess.run(
        ["strace", "-ff", "-qq", "-s", "0", "-o", str(prefix), "-e",
         "trace=connect,socket,sendto,sendmsg,sendmmsg,io_uring_setup", *command],
        stdout=subprocess.PIPE, text=True, check=True, timeout=90,
    )
    traces = list(directory.glob(name + ".*"))
    if not traces:
        raise RuntimeError("strace produced no trace files")
    return result.stdout, [line for path in traces for line in path.read_text().splitlines()]


def verify(lines, port):
    allowed = re.compile(
        rf'^connect\(\d+, \{{sa_family=AF_INET, sin_port=htons\({port}\), '
        r'sin_addr=inet_addr\("127\.0\.0\.1"\)\}, 16\)'
    )
    connections = 0
    for line in lines:
        if line.startswith("connect("):
            if not allowed.match(line):
                raise ValueError("unexpected connect destination")
            connections += 1
        elif line.startswith("socket("):
            if not re.match(r"socket\(AF_INET6?, SOCK_STREAM[|,]", line):
                raise ValueError("unexpected socket family or type")
        elif line.startswith(("sendto(", "sendmsg(", "sendmmsg(", "io_uring_setup(")):
            raise ValueError("unexpected alternate network operation")
    if connections == 0:
        raise RuntimeError("observer missed the configured upstream")


def main():
    with tempfile.TemporaryDirectory() as tmp:
        directory = pathlib.Path(tmp)
        binary = directory / "router.test"
        subprocess.run(["go", "test", "-c", "-o", str(binary), "./internal/router"], check=True)
        output, trace = observe(directory, "embedded", [
            str(binary), "-test.v", "-test.run", "^TestEmbeddedOpenRouterTools$",
        ])
        ports = re.findall(r"configured upstream http://127\.0\.0\.1:(\d+)$", output, re.M)
        if len(ports) != 1 or "PASS: TestEmbeddedOpenRouterTools" not in output:
            raise RuntimeError("embedded turn did not complete against one configured upstream")
        verify(trace, ports[0])
        # A different client in a descendant attempts another port, even if refused.
        _, control = observe(directory, "control", [
            sys.executable, "-c", """
import os
import socket

pid = os.fork()
if pid == 0:
    with socket.socket() as client:
        client.connect_ex(("127.0.0.1", 0))
else:
    os.waitpid(pid, 0)
""",
        ])
        try:
            verify(control, ports[0])
        except ValueError as err:
            if str(err) != "unexpected connect destination":
                raise
        else:
            raise RuntimeError("observer permitted the unrelated client's connection")
        print("PASS embedded upstream isolation and unrelated-client negative control")


if __name__ == "__main__":
    main()
