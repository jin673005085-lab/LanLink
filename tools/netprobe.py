"""LanLink NAT behaviour probe.

Queries several STUN servers from the SAME local UDP socket and prints the
mapped endpoint for each. Identical mapped ports => endpoint-independent
mapping (cone NAT, hole punching works). Different ports => endpoint-dependent
mapping (symmetric NAT, UDP hole punching unreliable).
"""

import os
import random
import socket
import struct
import sys

MAGIC = 0x2112A442
BIND = 0x0001
MAPPED = 0x0001
XOR_MAPPED = 0x0020
XOR_MAPPED6 = 0x0020

SERVERS = [
    ("stun.miwifi.com", 3478),
    ("stun.qq.com", 3478),
    ("stun.chat.bilibili.com", 3478),
    ("stun.cloudflare.com", 3478),
    ("stun.l.google.com", 19302),
    ("stun.hitv.com", 3478),
]


def build_request():
    tid = os.urandom(12)
    # type(2) len(2) magic(4) tid(12) + attributes
    software = b"LanLinkProbe"
    attr = struct.pack("!HH", 0x8022, len(software)) + software
    attr += b"\x00" * ((4 - len(software) % 4) % 4)
    header = struct.pack("!HHI", BIND, len(attr), MAGIC) + tid
    return header + attr, tid


def parse_response(data, tid):
    if len(data) < 20:
        return None
    mtype, mlen, magic = struct.unpack("!HHI", data[:8])
    if magic != MAGIC or data[8:20] != tid:
        return None
    if mtype != 0x0101:
        return None
    pos = 20
    end = min(20 + mlen, len(data))
    while pos + 4 <= end:
        atype, alen = struct.unpack("!HH", data[pos:pos + 4])
        val = data[pos + 4:pos + 4 + alen]
        pos += 4 + alen + ((4 - alen % 4) % 4)
        if atype == XOR_MAPPED and len(val) >= 8:
            family = val[1]
            port = struct.unpack("!H", val[2:4])[0] ^ (MAGIC >> 16)
            raw = val[4:8]
            ip = bytes(b ^ m for b, m in zip(raw, struct.pack("!I", MAGIC)))
            if family == 1:
                return socket.inet_ntoa(ip), port
        if atype == MAPPED and len(val) >= 8:
            family = val[1]
            port = struct.unpack("!H", val[2:4])[0]
            if family == 1:
                return socket.inet_ntoa(val[4:8]), port
    return None


def probe(local_ip, servers):
    sock = socket.socket(socket.AF_INET, socket.SOCK_DGRAM)
    sock.bind((local_ip, 0))
    sock.settimeout(3.0)
    local_port = sock.getsockname()[1]
    print(f"本地套接字 {local_ip}:{local_port}")
    print("-" * 72)
    results = []
    for host, port in servers:
        try:
            addr = socket.getaddrinfo(host, port, socket.AF_INET, socket.SOCK_DGRAM)[0][4]
        except OSError as exc:
            print(f"{host:26} DNS 失败 {exc}")
            continue
        req, tid = build_request()
        try:
            sock.sendto(req, addr)
            data, _ = sock.recvfrom(1500)
        except socket.timeout:
            print(f"{host:26} 超时（无响应）")
            continue
        mapped = parse_response(data, tid)
        if mapped is None:
            print(f"{host:26} 响应无法解析")
            continue
        print(f"{host:26} → {mapped[0]}:{mapped[1]}   (服务器 {addr[0]}:{addr[1]})")
        results.append((host, mapped))
    sock.close()
    print("-" * 72)
    if not results:
        print("结论：所有 STUN 均不可达，无法判断 NAT 行为。")
        return
    ips = {ip for _, (ip, _) in results}
    ports = {p for _, (_, p) in results}
    print(f"公网 IP 集合: {sorted(ips)}")
    print(f"映射端口集合: {sorted(ports)}")
    if len(ips) > 1:
        print("结论：不同 STUN 看到不同公网 IP —— 流量被分流/多出口（代理或负载均衡）。")
    if len(ports) == 1:
        print("结论：映射端口与目的无关 → 端点无关映射（Cone NAT），UDP 打洞可行。")
    else:
        print("结论：映射端口随目的变化 → 端点相关映射（Symmetric NAT），UDP 打洞基本不可行。")


if __name__ == "__main__":
    ip = sys.argv[1] if len(sys.argv) > 1 else "0.0.0.0"
    names = SERVERS
    if len(sys.argv) > 2:
        names = [(h, int(p)) for h, p in (x.split(":") for x in sys.argv[2:])]
    random.seed()
    probe(ip, names)
