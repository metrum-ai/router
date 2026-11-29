# Copyright 2026 Metrum AI
# SPDX-License-Identifier: Apache-2.0
"""Linux-only transport for evaluating an immutable router binary on loopback."""
from contextlib import ExitStack, contextmanager
import os
from pathlib import Path
import select
import socket
import socketserver
import struct
import threading
import time


def socket_inodes(pid):
    inodes = set()
    for fd in Path(f"/proc/{pid}/fd").iterdir():
        try:
            target = os.readlink(fd)
        except FileNotFoundError:
            continue
        if target.startswith("socket:["):
            inodes.add(target[8:-1])
    return inodes


def tcp_sockets(pid, state):
    inodes = socket_inodes(pid)
    with open(f"/proc/{pid}/net/tcp") as table:
        next(table)
        for line in table:
            fields = line.split()
            if fields[3] == state and fields[9] in inodes:
                yield fields[1], fields[2]


def peer_pid(conn):
    return struct.unpack("3i", conn.getsockopt(socket.SOL_SOCKET, socket.SO_PEERCRED, 12))[0]


def unix_connection(path):
    conn = socket.socket(socket.AF_UNIX)
    try:
        conn.connect(str(path))
        return conn
    except BaseException:
        conn.close()
        raise


def router_identity(preview, directory, binary):
    # The private oracle listener and serving socket must belong to the same
    # direct child of this preview. No HTTP request is used to discover it.
    with unix_connection(directory/"oracle.sock") as conn:
        pid = peer_pid(conn)
    proc = Path(f"/proc/{pid}")
    if (preview.poll() is not None or int((proc/"status").read_text().split("PPid:")[1].split()[0]) != preview.pid
            or not (proc/"exe").samefile(binary) or not (proc/"cwd").samefile(directory/"database")):
        raise RuntimeError("fixture-router-owner")
    ports = [int(local.split(":")[1], 16) for local, _ in tcp_sockets(pid, "0A")
             if local.startswith("0100007F:")]
    if len(ports) > 1:
        raise RuntimeError("fixture-router-listener-ambiguous")
    return (pid, ports[0]) if ports else None


def connect_router(pid, port):
    conn = socket.create_connection(("127.0.0.1", port), timeout=2)
    # Verify THIS established connection, not just the listener observed at
    # startup. A port rebound after router exit receives no HTTP bytes.
    pair = (f"0100007F:{port:04X}", f"0100007F:{conn.getsockname()[1]:04X}")
    try:
        deadline = time.monotonic() + 2
        while pair not in tcp_sockets(pid, "01"):
            if time.monotonic() >= deadline:
                raise OSError("fixture-connection-owner")
            time.sleep(.01)
        conn.settimeout(None)
        return conn
    except BaseException:
        conn.close()
        raise


class Forward(socketserver.BaseRequestHandler):
    def handle(self):
        try:
            if select.select([self.server.pidfd], [], [], 0)[0]:
                return
            with self.server.connect() as upstream:
                if select.select([self.server.pidfd], [], [], 0)[0]:
                    return
                peers = {self.request: upstream, upstream: self.request}
                while peers:
                    readable, _, _ = select.select(list(peers), [], [])
                    for src in readable:
                        data = src.recv(65536)
                        if data:
                            peers[src].sendall(data)
                        else:
                            peers.pop(src).shutdown(socket.SHUT_WR)
        except OSError:
            return


class TCPForward(socketserver.ThreadingTCPServer):
    daemon_threads = True


class UnixForward(socketserver.ThreadingMixIn, socketserver.UnixStreamServer):
    daemon_threads = True


@contextmanager
def fixture_endpoints(pid, port, directory):
    def oracle():
        conn = unix_connection(directory/"oracle.sock")
        if peer_pid(conn) != pid:
            conn.close()
            raise OSError("fixture-oracle-owner")
        return conn

    # Retain both public-facing listeners for the entire trial. pidfd pins
    # process identity even if a numeric PID or listening port is recycled.
    path = directory/"verified.sock"
    with ExitStack() as stack:
        pidfd = os.pidfd_open(pid)
        stack.callback(os.close, pidfd)
        tcp = stack.enter_context(TCPForward(("127.0.0.1", 0), Forward))
        unix = stack.enter_context(UnixForward(str(path), Forward))
        stack.callback(path.unlink, missing_ok=True)
        for server, connect in ((tcp, lambda: connect_router(pid, port)), (unix, oracle)):
            server.pidfd, server.connect = pidfd, connect
            thread = threading.Thread(target=server.serve_forever, args=(.05,), daemon=True)
            thread.start()
            stack.callback(thread.join)
            stack.callback(server.shutdown)
        yield f"http://127.0.0.1:{tcp.server_address[1]}/admin/", path
