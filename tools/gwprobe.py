"""Detect UPnP-IGD and NAT-PMP/PCP support on the local gateway.

UPnP: SSDP M-SEARCH for InternetGatewayDevice (or WANIPConnection).
NAT-PMP: single-byte request to gateway:5351.
"""

import socket
import struct
import sys
import time

GATEWAY = sys.argv[1] if len(sys.argv) > 1 else "192.168.31.1"

MSEARCH = (
    "M-SEARCH * HTTP/1.1\r\n"
    "HOST: 239.255.255.250:1900\r\n"
    'MAN: "ssdp:discover"\r\n'
    "MX: 2\r\n"
    "ST: urn:schemas-upnp-org:device:InternetGatewayDevice:1\r\n\r\n"
).encode()

ALT_ST = "urn:schemas-upnp-org:service:WANIPConnection:1"


def ssdp(target=GATEWAY, st=None):
    msg = MSEARCH
    if st:
        msg = MSEARCH.replace(
            b"urn:schemas-upnp-org:device:InternetGatewayDevice:1", st.encode()
        )
    sock = socket.socket(socket.AF_INET, socket.SOCK_DGRAM)
    sock.setsockopt(socket.IPPROTO_IP, socket.IP_MULTICAST_TTL, 2)
    sock.settimeout(2.5)
    sock.bind(("", 0))
    sock.sendto(msg, ("239.255.255.250", 1900))
    found = {}
    deadline = time.time() + 3
    while time.time() < deadline:
        try:
            data, addr = sock.recvfrom(4096)
        except socket.timeout:
            break
        if addr[0].startswith(target.rsplit(".", 1)[0]):
            found[addr[0]] = data.decode("utf-8", "replace")
    sock.close()
    return found


def natpmp():
    sock = socket.socket(socket.AF_INET, socket.SOCK_DGRAM)
    sock.settimeout(1.5)
    sock.sendto(b"\x00\x00", (GATEWAY, 5351))
    try:
        data, _ = sock.recvfrom(64)
        sock.close()
        return data
    except socket.timeout:
        sock.close()
        return None


if __name__ == "__main__":
    print(f"网关 {GATEWAY}")
    print("=" * 60)
    for ip, text in ssdp().items():
        print(f"[SSDP] 来自 {ip}")
        for line in text.splitlines()[:8]:
            if line.strip():
                print("   " + line.strip())
    _, _, _, _, addr = socket.getaddrinfo(GATEWAY, 1900, socket.AF_INET, socket.SOCK_DGRAM)[0]
    print("-" * 60)
    p = natpmp()
    if p is None:
        print("[NAT-PMP] 无响应（网关可能未启用，或并非 NAT-PMP 设备）")
    else:
        print(f"[NAT-PMP] 有响应：{p.hex()}")
        if len(p) >= 8 and p[1] == 128:
            print(f"   公网 IP: {'.'.join(str(b) for b in p[8:12])}")
    print("-" * 60)
    r = ssdp(st=ALT_ST)
    print(f"[WANIPConnection] {'发现' if r else '未发现'}")
