import { fullCapabilities, statusLabels, type Actions, type Api, type Conn, type Member, type Records, type Settings, type State, type Status, type Tunnel } from './types'

const cycle: [Status, number][] = [['idle', 14], ['signaling', 4], ['punching', 4], ['connected', 22], ['reconnecting', 5], ['failed', 8]]
const members: Member[] = [
  { id: 'lumi', name: 'Lumi', conn: 'direct', rttMs: 24, up: 329400, down: 542900, loss: 0 },
  { id: 'nori', name: 'Nori', conn: 'relay', rttMs: 58, up: 58200, down: 196820, loss: 0.2 },
]
const examples: Tunnel[] = [
  { id: 'mc', proto: 'tcp', localPort: 25565, targetPort: 25565, peer: 'Lumi', conn: 'direct', rtt: 24, up: 329400, down: 542900, enabled: true },
  { id: 'voice', proto: 'udp', localPort: 24454, targetPort: 24454, peer: 'Nori', conn: 'relay', rtt: 58, up: 58200, down: 196820, enabled: true },
]

export function createMock(): Api {
  let status: Status = 'idle'
  let auto = true
  let step = 0
  let ticks = 0
  let start = 0
  let uptime = 0
  let room = '083416'
  let role: State['room']['role'] = 'host'
  let discovery = true
  let upTotal = 0, downTotal = 0, upPeak = 0, downPeak = 0
  let tunnels = examples.map(tunnel => ({ ...tunnel }))
  let settings: Settings = { signalDomain: 'signal.lanlink.example', proxyPort: 0, ipv4Only: false, icePort: 42820, tcpPublicIpv4: '', stun: ['stun.miwifi.com:3478', 'stun.cloudflare.com:3478'], strategy: 'auto', turn: true, vlan: false, vlanNoiseFilter: true }
  const records: Records = { events: [], logs: [] }
  const listeners = new Set<(state: State) => void>()
  let timer: number | undefined

  function log(title: string, detail: string) {
    for (const list of [records.events, records.logs]) {
      list.unshift({ id: crypto.randomUUID(), time: new Date().toISOString(), title, detail })
      list.splice(100)
    }
  }
  function setStatus(next: Status) {
    if (next !== status) log(statusLabels[next], next === 'failed' ? '模拟 ICE 候选连接超时' : `房间会话 · ${statusLabels[next]}`)
    status = next
    start = ticks
    if (next === 'idle' || next === 'signaling') uptime = 0
  }
  function rates() {
    return status === 'connected' ? { up: 340000 + Math.round(Math.sin(ticks * 0.7) * 54000), down: 734000 + Math.round(Math.sin(ticks * 0.46) * 92000) } : { up: 0, down: 0 }
  }
  function snapshot(): State {
    const { up, down } = rates()
    const online = status === 'connected' || status === 'reconnecting'
    const path = (conn: Conn): Conn => status === 'reconnecting' ? 'connecting' : settings.strategy === 'relay' ? 'relay' : settings.strategy === 'direct' || settings.strategy === 'tcp' || !settings.turn ? 'direct' : conn
    return {
      status, failReason: status === 'failed' ? '等待对等连接超时，请检查网络设置或启用 TURN 后重试。' : '', uptimeSec: uptime,
      me: { publicIp: '203.0.113.24', country: 'CN', org: '中国电信', natType: '端口受限锥形', lanIp: '192.168.1.27', quality: status === 'connected' ? 'good' : status === 'reconnecting' ? 'fair' : status === 'failed' ? 'poor' : '' },
      room: { code: status === 'idle' ? '' : room, role: status === 'idle' ? '' : role, virtualIp: online && settings.vlan ? '10.77.0.1' : '', members: online ? members.map((m, index) => ({ ...m, virtualIp: settings.vlan ? `10.77.0.${index + 2}` : '', conn: path(m.conn), up: Math.round(up * (index === 0 ? .85 : .15)), down: Math.round(down * (index === 0 ? .75 : .25)) })) : [] },
      traffic: { upBps: up, downBps: down, upPeak, downPeak, upTotal, downTotal },
      services: { signal: { ok: true, rttMs: 36 }, stun: { ok: true, rttMs: 22 }, turn: { ok: settings.turn ? true : null, rttMs: settings.turn ? 48 : null } },
      tunnels: status === 'idle' ? tunnels.filter(t => !examples.some(example => example.id === t.id)).map(t => ({ ...t, conn: 'connecting', up: 0, down: 0 })) : tunnels.map((t, index) => ({ ...t, conn: status === 'connected' && t.enabled ? path(t.conn) : 'connecting', up: t.enabled ? Math.round(up / (index + 1)) : 0, down: t.enabled ? Math.round(down / (index + 1)) : 0 })),
      lanDiscovery: { enabled: discovery, detected: discovery ? [{ motd: '山谷生存 · Java 版', port: 25565 }] : [] },
      vlan: { enabled: settings.vlan, ifaceName: settings.vlan && online ? 'LanLink' : '', myIp: settings.vlan && online ? '10.77.0.1' : '', subnet: settings.vlan && online ? '10.77.0.0/24' : '', members: settings.vlan && online ? members.map((m, index) => ({ id: m.id, ip: `10.77.0.${index + 2}`, rttMs: m.rttMs, loss: m.loss })) : [] },
      resource: { appMemMB: 68.4, coreMemMB: 19.2 },
    }
  }
  const publish = () => listeners.forEach(listener => listener(snapshot()))
  function tick() {
    ticks++
    const age = ticks - start
    if (auto && age >= cycle[step][1]) {
      step = (step + 1) % cycle.length
      setStatus(cycle[step][0])
    } else if (!auto && pending) {
      if (status === 'signaling' && age >= 2) setStatus('punching')
      if ((status === 'punching' || status === 'reconnecting') && ticks - start >= 2) {
        pending = false
        setStatus('connected')
      }
    }
    if (status === 'connected' || status === 'reconnecting') uptime++
    const { up, down } = rates()
    upTotal += up
    downTotal += down
    upPeak = Math.max(upPeak, up)
    downPeak = Math.max(downPeak, down)
    publish()
  }
  let pending = false
  log('演示已启动', '可在工具页切换连接状态。')

  return {
    mode: 'mock', capabilities: fullCapabilities,
    state: async () => snapshot(),
    subscribe(listener) {
      listeners.add(listener)
      timer ??= window.setInterval(tick, 1000)
      return () => {
        listeners.delete(listener)
        if (!listeners.size) {
          window.clearInterval(timer)
          timer = undefined
        }
      }
    },
    settings: async () => ({ ...settings, stun: [...settings.stun] }),
    records: async () => ({ events: [...records.events], logs: [...records.logs] }),
    demo(next) {
      auto = next === 'cycle'
      pending = false
      step = 0
      setStatus(next === 'cycle' ? 'idle' : next)
      publish()
    },
    async action(name, payload) {
      switch (name) {
        case 'create':
        case 'join': {
          const code = (payload as Actions['join'] | undefined)?.code
          if (name === 'join' && !/^\d{6}$/.test(code ?? '')) throw new Error('请输入 6 位数字房间码。')
          auto = false
          pending = true
          room = name === 'join' && code ? code : String(Math.floor(Math.random() * 1_000_000)).padStart(6, '0')
          role = name === 'join' ? 'guest' : 'host'
          setStatus('signaling')
          break
        }
        case 'disconnect':
          auto = false
          pending = false
          setStatus('idle')
          break
        case 'discovery':
          discovery = (payload as Actions['discovery']).enabled
          log('公告转发已更新', discovery ? '已启用' : '已关闭')
          break
        case 'vlanNoiseFilter':
          settings = { ...settings, vlanNoiseFilter: (payload as Actions['vlanNoiseFilter']).enabled }
          log('局域网噪音过滤已更新', settings.vlanNoiseFilter ? '已启用' : '已关闭')
          break
        case 'policy':
          settings = { ...settings, strategy: payload as Actions['policy'] }
          break
        case 'settings': {
          const next = payload as Settings
          if (!['idle', 'failed'].includes(status) && next.vlan !== settings.vlan) throw new Error('请先离开房间，再修改虚拟局域网设置。')
          if (!Number.isInteger(next.proxyPort) || next.proxyPort < 0 || next.proxyPort > 65535) throw new Error('本地代理端口必须为 1–65535，留空可关闭。')
          if (!next.signalDomain || !next.stun.length) throw new Error('请填写信令域名和至少一个 STUN 地址。')
          if (next.strategy === 'relay' && !next.turn) throw new Error('仅中继策略需要启用 TURN。')
          settings = { ...next, stun: [...next.stun] }
          log('网络设置已保存', settings.signalDomain)
          break
        }
        case 'addTunnel': {
          const item = payload as Actions['addTunnel']
          if (!Number.isInteger(item.targetPort) || item.targetPort < 1 || item.targetPort > 65535 || !Number.isInteger(item.localPort) || item.localPort < (role === 'host' ? 0 : 1) || item.localPort > 65535) throw new Error('端口必须是 1–65535 的整数。')
          if (tunnels.some(t => (item.localPort ? t.localPort === item.localPort : t.targetPort === item.targetPort) && t.proto === item.proto)) throw new Error('该协议的本地端口已存在。')
          tunnels = [...tunnels, { ...item, id: crypto.randomUUID(), enabled: true, conn: 'connecting', rtt: null, up: 0, down: 0 }]
          log('端口已添加', `${item.proto.toUpperCase()} ${item.localPort} → ${item.targetPort}`)
          break
        }
        case 'removeTunnel': {
          const { id } = payload as Actions['removeTunnel']
          if (!tunnels.some(t => t.id === id)) throw new Error('隧道不存在。')
          tunnels = tunnels.filter(t => t.id !== id)
          log('隧道已删除', id)
          break
        }
        case 'toggleTunnel': {
          const { id, enabled } = payload as Actions['toggleTunnel']
          tunnels = tunnels.map(t => t.id === id ? { ...t, enabled } : t)
          log('隧道开关已更新', enabled ? '已启用' : '已关闭')
          break
        }
      }
      publish()
    },
    async diagnoseVLAN() {
      const vlan = snapshot().vlan
      return { ifaceName: vlan.ifaceName || 'LanLink', exists: !!vlan.myIp, ips: vlan.myIp ? [vlan.myIp] : [], routes: vlan.subnet ? [vlan.subnet, '224.0.2.60/32'] : [], firewall: vlan.myIp ? '专用网络' : '', members: vlan.members.map(m => ({ ...m, error: '' })), error: '' }
    },
    async diagnose() {
      const state = snapshot()
      return { natType: state.me.natType, services: state.services, suggestions: ['保持「自动」策略，优先尝试直连。', settings.turn ? '直连不稳定时，可试用「仅中继」。' : '当前 TURN 已关闭，直连失败时可开启。'] }
    },
  }
}

