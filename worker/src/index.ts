const VERSION = 1;
const ROOM_IDLE_MS = 2 * 60 * 60 * 1000;
const RESUME_MS = 120000;
const TURN_TTL = 3600;
const MAX_MESSAGE = 64 * 1024;
const UUID = /^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$/i;

interface Env {
  ROOMS: DurableObjectNamespace;
  GATE: DurableObjectNamespace;
  TURN_KEY_ID: string;
  TURN_API_TOKEN: string;
}
interface Metadata { room: string; hostToken: string; generation: string; emptySince: number | null; vlanOctet?: number }
interface Member {
  id: string; role: "host" | "guest"; token: string; generation: string; departed: boolean;
  signalAt: number; signalCount: number; turnAt: number;
  vlan?: { host: number; exclude: number[] };
}
interface Candidate { candidate: string; sdpMid?: string | null; sdpMLineIndex?: number | null; usernameFragment?: string | null }
type Signal = { v: 1 } & ({ type: "leave" } | ({ to: string } & (
  { type: "offer" | "answer"; sdp: { type: "offer" | "answer"; sdp: string } } |
  { type: "ice"; candidate: Candidate }
)));

function json(body: object, status = 200): Response {
  return Response.json({ ...body, v: VERSION }, { status, headers: {
    "Cache-Control": "no-store", ...(status === 429 ? { "Retry-After": "60" } : {})
  } });
}
function error(message: string, status: number): Response { return json({ message }, status); }
function record(value: unknown): value is Record<string, unknown> {
  return value !== null && typeof value === "object" && !Array.isArray(value);
}
function secret(): string {
  return Array.from(crypto.getRandomValues(new Uint8Array(32)), b => b.toString(16).padStart(2, "0")).join("");
}
export function roomCode(): string {
  const value = new Uint32Array(1);
  do { crypto.getRandomValues(value); } while (value[0] >= 4294000000);
  return String(value[0] % 1000000).padStart(6, "0");
}
export function equalSecret(a: unknown, b: string): boolean {
  if (typeof a !== "string" || a.length !== b.length) return false;
  let diff = 0;
  for (let i = 0; i < a.length; i++) diff |= a.charCodeAt(i) ^ b.charCodeAt(i);
  return diff === 0;
}
export function validateSignal(message: unknown): message is Signal {
  if (!record(message) || message.v !== VERSION) return false;
  if (message.type === "leave") return message.to === undefined;
  if (typeof message.to !== "string" || !UUID.test(message.to)) return false;
  if (message.type === "offer" || message.type === "answer") {
    return record(message.sdp) && message.sdp.type === message.type && typeof message.sdp.sdp === "string" &&
      message.sdp.sdp.length > 0 && message.sdp.sdp.length <= 48 * 1024;
  }
  if (message.type === "ice") {
    const c = message.candidate;
    return record(c) && typeof c.candidate === "string" && c.candidate.length <= 4096 &&
      (c.sdpMid == null || (typeof c.sdpMid === "string" && c.sdpMid.length <= 256)) &&
      (c.sdpMLineIndex == null || (typeof c.sdpMLineIndex === "number" && Number.isInteger(c.sdpMLineIndex) && c.sdpMLineIndex >= 0 && c.sdpMLineIndex <= 65535)) &&
      (c.usernameFragment == null || (typeof c.usernameFragment === "string" && c.usernameFragment.length <= 256));
  }
  return false;
}
export function normalizeICE(data: unknown) {
  if (!record(data) || !Array.isArray(data.iceServers) || data.iceServers.length > 16) throw new Error("TURN 服务返回格式不正确");
  const iceServers = data.iceServers.map((server: unknown) => {
    if (!record(server)) throw new Error("TURN 服务返回格式不正确");
    const urls: unknown = typeof server.urls === "string" ? [server.urls] : server.urls;
    if (!Array.isArray(urls) || !urls.length || urls.some(url => typeof url !== "string" ||
      !/^(stun:stun\.cloudflare\.com:\d+|turns?:turn\.cloudflare\.com:\d+(\?transport=(udp|tcp))?)$/.test(url))) {
      throw new Error("TURN 服务返回地址不正确");
    }
    if (urls.some(url => url.startsWith("turn"))) {
      if (typeof server.username !== "string" || typeof server.credential !== "string" || !server.username || !server.credential) throw new Error("TURN 服务未返回凭证");
      return { urls: urls as string[], username: server.username, credential: server.credential };
    }
    return { urls: urls as string[] };
  });
  if (!iceServers.some(server => server.username)) throw new Error("TURN 服务未返回中继地址");
  return { iceServers, ttl: TURN_TTL };
}

async function smallJSON(request: Request): Promise<unknown> {
  const reader = request.body?.getReader();
  if (!reader) throw new Error("缺少 JSON 请求体");
  const chunks: Uint8Array[] = [];
  let size = 0;
  for (;;) {
    const { done, value } = await reader.read();
    if (done) break;
    size += value.length;
    if (size > 2048) { await reader.cancel(); throw new Error("请求过大"); }
    chunks.push(value);
  }
  const bytes = new Uint8Array(size);
  let offset = 0;
  for (const chunk of chunks) { bytes.set(chunk, offset); offset += chunk.length; }
  return JSON.parse(new TextDecoder().decode(bytes));
}

export default {
  async fetch(request: Request, env: Env): Promise<Response> {
    try {
      const url = new URL(request.url);
      const version = url.searchParams.get("v") ?? request.headers.get("X-LanLink-Version");
      if (version !== null && version !== String(VERSION)) return error("协议版本不支持，请使用 v=1", 426);
      if (url.pathname === "/health" && request.method === "GET") return json({ ok: true });
      const create = url.pathname === "/rooms" && request.method === "POST";
      const turn = url.pathname === "/turn-credentials" && request.method === "POST";
      const join = url.pathname === "/ws" && request.method === "GET";
      const whoami = url.pathname === "/whoami" && request.method === "GET";
      if (!create && !turn && !join && !whoami) return error("接口不存在或请求方法不正确", 404);
      const ip = request.headers.get("CF-Connecting-IP") || "local";
      const gate = env.GATE.get(env.GATE.idFromName("lanlink-gate"));
      const allowed = await gate.fetch("https://gate/check", { method: "POST", body: JSON.stringify({ ip, op: create ? "create" : turn ? "turn" : join ? "join" : "whoami" }) });
      if (!allowed.ok) return error("操作太频繁，请稍后再试", 429);
      if (whoami) return json({ ip: ip === "local" ? null : ip, country: request.cf?.country ?? null, asOrganization: request.cf?.asOrganization ?? null });
      if (create) {
        for (let attempt = 0; attempt < 10; attempt++) {
          const room = roomCode();
          const stub = env.ROOMS.get(env.ROOMS.idFromName(room));
          const response = await stub.fetch("https://room/create", { method: "POST", body: JSON.stringify({ room }) });
          if (response.status !== 409) return response;
        }
        return error("暂时无法分配房间码，请重试", 503);
      }
      let room = url.searchParams.get("room");
      if (turn) {
        let body: unknown;
        try { body = await smallJSON(request); } catch { return error("请发送不超过 2 KiB 的 JSON：{v:1,room:六位码}", 400); }
        if (!record(body) || body.v !== VERSION || typeof body.room !== "string") return error("TURN 请求必须包含 v:1 和六位数字 room", 400);
        room = body.room;
      }
      if (!room || !/^\d{6}$/.test(room)) return error("请输入六位数字房间码", 400);
      if (join && request.headers.get("Upgrade")?.toLowerCase() !== "websocket") return error("请使用 WebSocket 加入房间", 426);
      // TURN 的请求体已校验并消费；DO 只需成员 Authorization，不能再次转发已消费的流。
      const forwarded = turn ? new Request(request.url, { method: "POST", headers: request.headers }) : request;
      return await env.ROOMS.get(env.ROOMS.idFromName(room)).fetch(forwarded);
    } catch { return error("信令服务暂时不可用，请稍后重试", 503); }
  }
};

// SQLite 原子计数跨边缘节点生效；只短暂保存限流 IP，不保存游戏数据。
export class Gate {
  readonly sql: SqlStorage;
  constructor(readonly ctx: DurableObjectState) {
    this.sql = ctx.storage.sql;
    this.sql.exec("CREATE TABLE IF NOT EXISTS limits (key TEXT PRIMARY KEY, window INTEGER NOT NULL, count INTEGER NOT NULL)");
  }
  async fetch(request: Request): Promise<Response> {
    const { ip, op } = await request.json<{ ip: string; op: "create" | "join" | "turn" | "whoami" }>();
    const limit = { create: 5, join: 10, turn: 12, whoami: 60 }[op];
    if (!limit || typeof ip !== "string" || ip.length > 128) return error("限流参数不正确", 400);
    const window = Math.floor(Date.now() / 60000);
    const result = this.sql.exec<{count: number}>(
      "INSERT INTO limits(key, window, count) VALUES (?, ?, 1) ON CONFLICT(key) DO UPDATE SET count = CASE WHEN window = excluded.window THEN count + 1 ELSE 1 END, window = excluded.window RETURNING count",
      `${op}:${ip}`, window
    ).one();
    if (await this.ctx.storage.getAlarm() === null) await this.ctx.storage.setAlarm((window + 2) * 60000);
    return json({ ok: result.count <= limit }, result.count <= limit ? 200 : 429);
  }
  async alarm(): Promise<void> {
    this.sql.exec("DELETE FROM limits WHERE window < ?", Math.floor(Date.now() / 60000));
    if (this.sql.exec<{count: number}>("SELECT COUNT(*) AS count FROM limits").one().count) await this.ctx.storage.setAlarm(Date.now() + 60000);
  }
}

export class Room {
  readonly sql: SqlStorage;
  constructor(readonly ctx: DurableObjectState, readonly env: Env) {
    this.sql = ctx.storage.sql;
    this.sql.exec("CREATE TABLE IF NOT EXISTS metadata (id INTEGER PRIMARY KEY CHECK (id = 1), value TEXT NOT NULL)");
    this.sql.exec("CREATE TABLE IF NOT EXISTS offline (id TEXT PRIMARY KEY, value TEXT NOT NULL, expires INTEGER NOT NULL)");
  }
  metadata(): Metadata | null {
    const rows = this.sql.exec<{value: string}>("SELECT value FROM metadata WHERE id = 1").toArray();
    return rows.length ? JSON.parse(rows[0].value) as Metadata : null;
  }
  save(meta: Metadata): void { this.sql.exec("INSERT OR REPLACE INTO metadata(id, value) VALUES (1, ?)", JSON.stringify(meta)); }
  members(meta: Metadata): WebSocket[] {
    return this.ctx.getWebSockets().filter(ws => {
      const info = ws.deserializeAttachment() as Member | null;
      return info && !info.departed && info.generation === meta.generation;
    });
  }
  participants(meta: Metadata): Member[] {
    const online = this.members(meta).map(ws => ws.deserializeAttachment() as Member);
    const offline = this.sql.exec<{value: string}>("SELECT value FROM offline").toArray().map(row => JSON.parse(row.value) as Member);
    return [...online, ...offline.filter(info => info.generation === meta.generation)];
  }
  async schedule(): Promise<void> {
    const meta = this.metadata();
    if (!meta) return;
    const offline = this.sql.exec<{expires: number | null}>("SELECT MIN(expires) AS expires FROM offline").one().expires;
    const deadline = Math.min(offline ?? Infinity, meta.emptySince === null ? Infinity : meta.emptySince + ROOM_IDLE_MS);
    if (Number.isFinite(deadline)) await this.ctx.storage.setAlarm(deadline);
    else await this.ctx.storage.deleteAlarm();
  }
  expire(meta: Metadata): void {
    const expired = this.sql.exec<{id: string, value: string}>("DELETE FROM offline WHERE expires <= ? RETURNING id, value", Date.now()).toArray();
    for (const row of expired) {
      if ((JSON.parse(row.value) as Member).generation === meta.generation) this.broadcast(meta, { type: "leave", from: row.id, reason: "timeout" });
    }
    if (expired.length) this.vlanUpdate(meta);
  }
  send(ws: WebSocket, message: object): void {
    try { ws.send(JSON.stringify({ ...message, v: VERSION })); } catch { this.ctx.waitUntil(this.disconnect(ws)); }
  }
  broadcast(meta: Metadata, message: object, except?: WebSocket): void {
    for (const ws of this.members(meta)) if (ws !== except) this.send(ws, message);
  }
  virtualIp(meta: Metadata, info: Member): string | undefined {
    return info.vlan && meta.vlanOctet !== undefined ? `10.26.${meta.vlanOctet}.${info.vlan.host}` : undefined;
  }
  peer(meta: Metadata, info: Member, vlan: boolean): object {
    const virtualIp = vlan ? this.virtualIp(meta, info) : undefined;
    return { id: info.id, role: info.role, ...(virtualIp ? { virtualIp } : {}) };
  }
  vlanPeers(meta: Metadata, self: string): object[] {
    const active = new Set(this.members(meta).map(ws => (ws.deserializeAttachment() as Member).id));
    return this.participants(meta).filter(peer => peer.vlan && peer.id !== self).map(peer => ({
      ...this.peer(meta, peer, true), active: active.has(peer.id)
    }));
  }
  vlanUpdate(meta: Metadata): void {
    const members = this.members(meta);
    for (const ws of members) {
      const info = ws.deserializeAttachment() as Member;
      if (!info.vlan) continue;
      this.send(ws, { type: "vlan", vlanSubnet: `10.26.${meta.vlanOctet}.0/24`, virtualIp: this.virtualIp(meta, info),
        peers: members.filter(peer => peer !== ws).map(peer => this.peer(meta, peer.deserializeAttachment() as Member, true)),
        vlanPeers: this.vlanPeers(meta, info.id) });
    }
  }
  clear(): void {
    this.sql.exec("DELETE FROM metadata");
    this.sql.exec("DELETE FROM offline");
    for (const ws of this.ctx.getWebSockets()) {
      const info = ws.deserializeAttachment() as Member | null;
      if (info) ws.serializeAttachment({ ...info, departed: true });
      try { ws.close(1000, "空房间已清理"); } catch { /* 关闭已断开的连接无需重试。 */ }
    }
  }
  async fetch(request: Request): Promise<Response> {
    const url = new URL(request.url);
    let meta = this.metadata();
    if (meta && !this.members(meta).length && meta.emptySince !== null && Date.now() - meta.emptySince >= ROOM_IDLE_MS) { this.clear(); meta = null; }
    if (url.pathname === "/create" && request.method === "POST") {
      if (meta) return error("房间码已被使用", 409);
      const { room } = await request.json<{room: string}>();
      if (this.metadata()) return error("房间码已被使用", 409);
      meta = { room, hostToken: secret(), generation: crypto.randomUUID(), emptySince: Date.now() };
      this.save(meta);
      await this.ctx.storage.setAlarm(meta.emptySince! + ROOM_IDLE_MS);
      return json({ room, hostToken: meta.hostToken }, 201);
    }
    if (!meta) return error("房间不存在或已清理，请检查六位房间码", 404);
    this.expire(meta);
    if (url.pathname === "/turn-credentials") return await this.turn(request, meta);
    if (url.pathname !== "/ws" || request.headers.get("Upgrade")?.toLowerCase() !== "websocket") return error("请使用 /ws WebSocket 加入房间", 426);
    const role = url.searchParams.get("role") || "guest";
    const resume = url.searchParams.get("resume");
    const vlanParams = url.searchParams.getAll("vlan");
    const exclusions = url.searchParams.getAll("vlanExclude");
    if (vlanParams.length > 1 || (vlanParams.length && vlanParams[0] !== "1") ||
      exclusions.length > 256 || (exclusions.length && !vlanParams.length) ||
      exclusions.some(value => !/^(0|[1-9]\d{0,2})$/.test(value) || Number(value) > 255)) {
      return error("VLAN 参数无效：使用 vlan=1 和最多 256 个 vlanExclude=0..255", 400);
    }
    const members = this.members(meta);
    const participants = this.participants(meta);
    const host = participants.find(info => info.role === "host");
    if (role !== "host" && role !== "guest") return error("请选择房主或访客身份", 400);
    const token = request.headers.get("Authorization")?.replace(/^Bearer /, "");
    let info: Member;
    if (resume !== null) {
      if (!UUID.test(resume)) return error("恢复会话的成员编号无效", 400);
      const previous = participants.find(info => info.id === resume);
      if (!previous || previous.role !== role || !equalSecret(token, previous.token)) return error("会话恢复凭证无效或已超过两分钟，请重新加入房间", 401);
      if (role === "guest" && !host) return error("房主已离开，请重新创建房间", 409);
      info = { ...previous, departed: false };
    } else {
      if (role === "host") {
        if (!equalSecret(token, meta.hostToken)) return error("房主凭证不正确", 403);
        if (host) return error("房主已在线或处于两分钟会话恢复期", 409);
      } else if (!host) return error("房主尚未上线，请稍后重试", 409);
      if (participants.length >= 8) return error("房间已满，最多支持八人（断线成员保留两分钟）", 409);
      info = { id: crypto.randomUUID(), role, token: secret(), generation: meta.generation, departed: false, signalAt: Date.now(), signalCount: 0, turnAt: 0 };
    }
    const others = participants.filter(peer => peer.id !== info.id);
    if (vlanParams.length) {
      const used = new Set(others.flatMap(peer => peer.vlan ? [peer.vlan.host] : []));
      const hostOctet = info.vlan?.host ?? Array.from({ length: 253 }, (_, i) => i + 2).find(n => !used.has(n));
      if (hostOctet === undefined) return error("VLAN 地址已用尽", 409);
      info.vlan = { host: hostOctet, exclude: [...new Set(exclusions.map(Number))] };
    }
    const excluded = new Set([...others, info].flatMap(peer => peer.vlan?.exclude ?? []));
    if (info.vlan && (meta.vlanOctet === undefined || excluded.has(meta.vlanOctet))) {
      meta.vlanOctet = Array.from({ length: 256 }, (_, i) => i).find(n => !excluded.has(n));
      if (meta.vlanOctet === undefined) return error("没有可用的 VLAN 子网", 409);
    }
    if (resume !== null) {
      // 先使旧连接失效，迟到的 close 事件不能移除刚恢复的身份。
      for (const ws of members) {
        const old = ws.deserializeAttachment() as Member;
        if (old.id === resume) {
          ws.serializeAttachment({ ...old, departed: true });
          try { ws.close(1000, "会话已恢复到新连接"); } catch {}
        }
      }
      this.sql.exec("DELETE FROM offline WHERE id = ?", resume);
    }
    const [client, server] = Object.values(new WebSocketPair());
    server.serializeAttachment(info);
    this.ctx.acceptWebSocket(server);
    meta.emptySince = null;
    this.save(meta);
    const active = this.members(meta).filter(ws => ws !== server).map(ws => ws.deserializeAttachment() as Member);
    this.send(server, { type: "join", room: meta.room, self: info.id, host: role === "host" ? info.id : host!.id,
      token: info.token, ...(info.vlan ? { vlanSubnet: `10.26.${meta.vlanOctet}.0/24`, virtualIp: this.virtualIp(meta, info), vlanPeers: this.vlanPeers(meta, info.id) } : {}),
      peers: (info.vlan ? active : others).map(peer => this.peer(meta, peer, !!info.vlan)) });
    for (const ws of this.members(meta)) if (ws !== server) {
      const recipient = ws.deserializeAttachment() as Member;
      this.send(ws, { type: "join", peer: this.peer(meta, info, !!recipient.vlan), resumed: resume !== null });
    }
    this.vlanUpdate(meta);
    await this.schedule();
    return new Response(null, { status: 101, webSocket: client });
  }
  async turn(request: Request, meta: Metadata): Promise<Response> {
    const token = request.headers.get("Authorization")?.replace(/^Bearer /, "");
    const ws = this.members(meta).find(ws => equalSecret(token, (ws.deserializeAttachment() as Member).token));
    if (!ws) return error("房间会话已失效，请重新加入", 401);
    if (!this.env.TURN_KEY_ID || !this.env.TURN_API_TOKEN) return error("服务端尚未配置 Cloudflare TURN 凭证", 503);
    const info = ws.deserializeAttachment() as Member;
    if (Date.now() - info.turnAt < 60000) return error("TURN 凭证请求太频繁，请稍后再试", 429);
    ws.serializeAttachment({ ...info, turnAt: Date.now() });
    try {
      const response = await fetch(`https://rtc.live.cloudflare.com/v1/turn/keys/${encodeURIComponent(this.env.TURN_KEY_ID)}/credentials/generate-ice-servers`, {
        method: "POST", headers: { "Authorization": `Bearer ${this.env.TURN_API_TOKEN}`, "Content-Type": "application/json" },
        body: JSON.stringify({ ttl: TURN_TTL }), signal: AbortSignal.timeout(10000)
      });
      if (!response.ok) return error("Cloudflare TURN 凭证签发失败，请检查服务端配置或配额", 502);
      const credentials = normalizeICE(await response.json());
      if (this.metadata()?.generation !== meta.generation || (ws.deserializeAttachment() as Member).departed) return error("房间会话已失效，请重新加入", 401);
      return json(credentials);
    } catch { return error("Cloudflare TURN 服务暂时不可用，请稍后重试", 502); }
  }
  async webSocketMessage(ws: WebSocket, raw: string | ArrayBuffer): Promise<void> {
    const meta = this.metadata();
    const info = ws.deserializeAttachment() as Member | null;
    if (!meta || !info || info.departed || info.generation !== meta.generation) { try { ws.close(1008, "会话已失效"); } catch {} return; }
    const now = Date.now();
    if (now - info.signalAt >= 10000) { info.signalAt = now; info.signalCount = 0; }
    info.signalCount++;
    ws.serializeAttachment(info);
    let message: unknown;
    try {
      if (info.signalCount > 1024 || typeof raw !== "string" || raw.length > MAX_MESSAGE || new TextEncoder().encode(raw).length > MAX_MESSAGE) throw new Error();
      message = JSON.parse(raw);
      if (!validateSignal(message)) throw new Error();
    } catch {
      this.send(ws, { type: "error", message: "仅允许 v:1 的 offer/answer/ice/leave；报文过大或发送过于频繁也会断开" });
      await this.depart(ws);
      try { ws.close(1008, "信令不合法"); } catch {}
      return;
    }
    if (message.type === "leave") {
      await this.depart(ws);
      try { ws.close(1000, "已离开房间"); } catch {}
      return;
    }
    const target = this.members(meta).find(peer => peer !== ws && (peer.deserializeAttachment() as Member).id === message.to);
    if (!target) return;
    if (message.type === "ice") {
      const c = message.candidate;
      this.send(target, { type: "ice", from: info.id, to: message.to, candidate: { candidate: c.candidate, sdpMid: c.sdpMid, sdpMLineIndex: c.sdpMLineIndex, usernameFragment: c.usernameFragment } });
    } else this.send(target, { type: message.type, from: info.id, to: message.to, sdp: { type: message.sdp.type, sdp: message.sdp.sdp } });
  }
  async depart(ws: WebSocket): Promise<void> {
    const meta = this.metadata();
    const info = ws.deserializeAttachment() as Member | null;
    if (!info || info.departed) return;
    ws.serializeAttachment({ ...info, departed: true });
    if (!meta || meta.generation !== info.generation) return;
    this.sql.exec("DELETE FROM offline WHERE id = ?", info.id);
    this.broadcast(meta, { type: "leave", from: info.id, reason: "left" }, ws);
    this.vlanUpdate(meta);
    if (!this.members(meta).length) {
      meta.emptySince = Date.now();
      this.save(meta);
    }
    await this.schedule();
  }
  async disconnect(ws: WebSocket): Promise<void> {
    const meta = this.metadata();
    const info = ws.deserializeAttachment() as Member | null;
    if (!info || info.departed) return;
    ws.serializeAttachment({ ...info, departed: true });
    if (!meta || meta.generation !== info.generation) return;
    this.sql.exec("INSERT OR REPLACE INTO offline(id, value, expires) VALUES (?, ?, ?)", info.id, JSON.stringify(info), Date.now() + RESUME_MS);
    this.vlanUpdate(meta);
    if (!this.members(meta).length && meta.emptySince === null) { meta.emptySince = Date.now(); this.save(meta); }
    await this.schedule();
  }
  async webSocketClose(ws: WebSocket): Promise<void> { await this.disconnect(ws); }
  async webSocketError(ws: WebSocket): Promise<void> { await this.disconnect(ws); try { ws.close(1011, "连接发生错误"); } catch {} }
  async alarm(): Promise<void> {
    const meta = this.metadata();
    if (!meta) return;
    this.expire(meta);
    if (this.members(meta).length) { if (meta.emptySince !== null) { meta.emptySince = null; this.save(meta); } await this.schedule(); return; }
    if (meta.emptySince === null) { meta.emptySince = Date.now(); this.save(meta); }
    const deadline = meta.emptySince + ROOM_IDLE_MS;
    if (deadline > Date.now()) { await this.schedule(); return; }
    this.clear();
  }
}
