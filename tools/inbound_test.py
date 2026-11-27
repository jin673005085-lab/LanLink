"""Send one UDP datagram from an outside network into this PC's mapped port.

Prints the STUN-observed endpoint, then reports whether anything arrived.
Used to tell "our NAT filters inbound" apart from "the peer's NAT does".
"""

import os
import socket
import struct
import sys
import time

MAGIC = 0x2112A442


def stun_mapped(sock, server="stun.miwifi.com:3478", timeout=3.0):
    host, port = server.split(":")
    addr = socket.getaddrinfo(host, int(port), socket.AF_INET, socket.SOCK_DGRAM)[0][4]
    tid = os.urandom(12)
    req = struct.pack("!HHI", 0x0001, 0, MAGIC) + tid
    sock.sendto(req, addr)
    deadline = time.time() + timeout
    while time.time() < deadline:
        sock.settimeout(max(0.1, deadline - time.time()))
        try:
            data, _ = sock.recvfrom(2048)
        except socket.timeout:
            return None
        if len(data) < 20 or data[8:20] != tid:
            continue
        mtype, mlen = struct.unpack("!HH", data[:4])
        if mtype != 0x0101:
            continue
        pos, end = 20, min(20 + mlen, len(data))
        while pos + 4 <= end:
            atype, alen = struct.unpack("!HH", data[pos:pos + 4])
            val = data[pos + 4:pos + 4 + alen]
            pos += 4 + alen + ((4 - alen % 4) % 4)
            if atype == 0x0020 and len(val) >= 8:
                port = struct.unpack("!H", val[2:4])[0] ^ (MAGIC >> 16)
                ip = bytes(b ^ m for b, m in zip(val[4:8], struct.pack("!I", MAGIC)))
                return socket.inet_ntoa(ip), port
    return None


def main():
    port = int(sys.argv[1]) if len(sys.argv) > 1 else 42820
    wait = int(sys.argv[2]) if len(sys.argv) > 2 else 30
    sock = socket.socket(socket.AF_INET, socket.SOCK_DGRAM)
    try:
        sock.bind(("0.0.0.0", port))
    except OSError as exc:
        print(f"BINDFAIL {port}: {exc}", flush=True)
        return
    mapped = stun_mapped(sock)
    if not mapped:
        print("STUNFAIL", flush=True)
        return
    print(f"MAPPED {mapped[0]}:{mapped[1]}", flush=True)
    sock.settimeout(1.0)
    deadline = time.time() + wait
    while time.time() < deadline:
        try:
            data, src = sock.recvfrom(2048)
        except socket.timeout:
            continue
        print(f"INBOUND {src[0]}:{src[1]} len={len(data)} data={data[:32]!r}", flush=True)


if __name__ == "__main__":
    main()
