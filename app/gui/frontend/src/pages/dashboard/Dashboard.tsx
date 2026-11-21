import { Activity, ArrowDown, ArrowUp, AudioLines, Clock3, Copy, Cpu, Globe2, Radio, RotateCcw, ScanLine, Server, ShieldCheck, Network, Square, Play, Route, Wifi } from 'lucide-react'
import { useEffect, useState } from 'react'
import { type Capabilities, type Records, type Settings, type State, type Strategy, statusLabels } from '../../api/types'
import { Members, RecordCard, type RecordTab } from '../../components/Records'
import { Card, CardTitle, Pill, Segmented, Switch, duration, metric, ms, sizeText, strategiesFor } from '../../components/ui'

const qualityLabels = { good: '优', fair: '良', poor: '差', '': '—' }
const statusTone = { idle: '', signaling: 'blue', punching: 'blue', connected: 'success', reconnecting: 'blue', failed: 'danger' }
const actionLabels = { idle: '开始联机', signaling: '取消连接', punching: '取消连接', connected: '停止联机', reconnecting: '取消重连', failed: '重试连接' }

export function StatusCard({ state, busy, onAction, onCopy }: { state: State; busy: boolean; onAction: () => void; onCopy: () => void }) {
  const { me, room, status, uptimeSec } = state
  const pending = status === 'signaling' || status === 'punching' || status === 'reconnecting'
  return <Card className="status-card span-7">
    <svg className="status-glow" viewBox="0 0 480 240" preserveAspectRatio="xMidYMid slice" aria-hidden="true">
      <defs><radialGradient id="status-light"><stop stopColor="#0A66E8" stopOpacity=".23" /><stop offset="1" stopColor="#0A66E8" stopOpacity="0" /></radialGradient></defs>
      <ellipse cx="314" cy="105" rx="192" ry="134" fill="url(#status-light)" />
      <path d="M 205 -30 C 234 83 347 37 462 92 M 172 -16 C 231 108 338 64 485 126 M 145 -2 C 231 133 343 91 507 160" fill="none" stroke="#5396F0" strokeOpacity=".18" />
    </svg>
    <div className="status-content">
      <CardTitle icon={Activity} trailing={<span className="status-pills"><Pill tone="blue">{state.vlan.enabled ? '虚拟局域网' : '端口转发'}</Pill><Pill tone={statusTone[status]}>{statusLabels[status]}</Pill></span>}>连接状态</CardTitle>
      <div className="status-main">
        <div className="min-w-0"><div className="address-line"><strong className="large address">{me.publicIp || '—'}</strong>{me.country && <span className="country">{me.country}</span>}</div>
          <p className="muted status-subtitle">{me.org || '运营商 —'}<span>·</span>{me.natType ? `NAT ${me.natType}` : 'NAT —'}</p>
        </div>
        <button type="button" className={`play-button ${status}`} aria-label={actionLabels[status]} title={actionLabels[status]} onClick={onAction} disabled={busy}>
          {pending ? <span className="connection-ring" aria-hidden="true" /> : status === 'connected' ? <Square size={24} fill="currentColor" /> : status === 'failed' ? <RotateCcw size={28} /> : <Play size={28} fill="currentColor" />}
        </button>
      </div>
      <div className="status-meta">
        <div><span className="meta-label"><Clock3 size={13} />运行时长</span><b>{duration(uptimeSec)}</b></div>
        <div><span className="meta-label"><AudioLines size={13} />连接质量</span><Pill tone={me.quality === 'good' ? 'success' : me.quality === 'poor' ? 'danger' : ''}>{qualityLabels[me.quality] ?? '—'}</Pill></div>
        <div><span className="meta-label"><ScanLine size={13} />房间码</span>{room.code ? <button className="code-copy" title="复制房间码" aria-label="复制房间码" onClick={onCopy}>{room.code}<Copy size={13} /></button> : <b>—</b>}</div>
      </div>
    </div>
  </Card>
}

function TrafficCard({ upload, traffic }: { upload?: boolean; traffic: State['traffic'] }) {
  const rate = upload ? traffic.upBps : traffic.downBps
  const peak = upload ? traffic.upPeak : traffic.downPeak
  const total = upload ? traffic.upTotal : traffic.downTotal
  const [value, unit] = metric(rate, true)
  const [history, setHistory] = useState<number[]>([])
  useEffect(() => {
    if (rate != null) setHistory(old => [...old.slice(-19), rate])
  }, [rate])
  const samples = history.length > 1 ? history : [0, ...history, rate ?? 0]
  const max = Math.max(...samples, 1)
  const points = samples.map((sample, index) => `${index * 240 / (samples.length - 1)},${35 - sample * 30 / max}`).join(' ')
  const gradient = upload ? 'spark-up' : 'spark-down'
  return <Card className={`traffic-card ${upload ? 'upload' : 'download'}`}>
    <CardTitle icon={upload ? ArrowUp : ArrowDown}>{upload ? '上传' : '下载'}</CardTitle>
    <div className="traffic-value"><strong className="large">{value}</strong><span className="unit">{unit}</span></div>
    <div className="traffic-meta"><span>峰值</span><b>{sizeText(peak, true)}</b></div>
    <div className="traffic-meta"><span>累计</span><b>{sizeText(total)}</b></div>
    <svg className="spark" viewBox="0 0 240 44" preserveAspectRatio="none" aria-hidden="true"><defs><linearGradient id={gradient} x2="0" y2="100%"><stop stopColor="currentColor" stopOpacity=".22" /><stop offset="1" stopColor="currentColor" stopOpacity="0" /></linearGradient></defs><polygon points={`0,44 ${points} 240,44`} fill={`url(#${gradient})`} /><polyline points={points} fill="none" stroke="currentColor" strokeWidth="1.5" vectorEffect="non-scaling-stroke" /></svg>
  </Card>
}

export const serviceLabels = { signal: '信令', stun: 'STUN', turn: 'TURN 分配' }
export function ServiceRows({ services, diagnostic = false }: { services: State['services']; diagnostic?: boolean }) {
  return <ul className="service-list">{(Object.keys(serviceLabels) as (keyof typeof serviceLabels)[]).map(key => {
    const service = services[key]
    const label = service.ok == null ? (diagnostic ? '尚未验证' : '—') : service.ok ? (diagnostic ? `可用${service.rttMs == null ? '' : ` · ${ms(service.rttMs)}`}` : ms(service.rttMs)) : '不可用'
    return <li key={key}><Pill tone={service.ok == null ? '' : service.ok ? 'success' : 'danger'}>{serviceLabels[key]}</Pill><span>{label}</span></li>
  })}</ul>
}

export function Dashboard({ state, settings, records, recordsFailed, tab, setTab, busy, capabilities, onAction, copyCode, onStrategy, onDiscovery, onVLAN, onCopyIP }: { state: State; settings: Settings; records?: Records; recordsFailed: boolean; tab: RecordTab; setTab: (tab: RecordTab) => void; busy: boolean; capabilities: Capabilities; onAction: () => void; copyCode: () => void; onStrategy: (strategy: Strategy) => void; onDiscovery: (enabled: boolean) => void; onVLAN: (enabled: boolean) => void; onCopyIP: (ip: string) => void }) {
  const lockSettings = !capabilities.discoveryWhileConnected && state.status !== 'idle' && state.status !== 'failed'
  const { appMemMB, coreMemMB } = state.resource
  const memory = [appMemMB, coreMemMB].filter(x => x != null).reduce((sum, n) => sum + n, 0)
  return <div className="dashboard-grid">
    <StatusCard state={state} busy={busy} onAction={onAction} onCopy={copyCode} />
    <div className="traffic-pair span-5"><TrafficCard upload traffic={state.traffic} /><TrafficCard traffic={state.traffic} /></div>
    <Card className="rail-card span-6"><CardTitle icon={Route}>连接策略</CardTitle><Segmented options={strategiesFor(capabilities.directOnly)} value={settings.strategy} onChange={onStrategy} label="连接策略" disabled={busy || lockSettings} /></Card>
    <div className="dashboard-switches span-6"><Card className="rail-card"><div><CardTitle icon={Radio}>公告转发</CardTitle><span className="rail-note">用于端口转发模式</span></div><Switch label="公告转发" checked={state.lanDiscovery.enabled} onChange={onDiscovery} disabled={busy || lockSettings} /></Card><Card className="rail-card"><div><CardTitle icon={Network}>虚拟局域网</CardTitle><span className="rail-note">虚拟网卡模式</span></div><Switch label="虚拟局域网" checked={settings.vlan} onChange={onVLAN} disabled={busy || !['idle', 'failed'].includes(state.status)} /></Card></div>
    <Card className="info-card span-3"><CardTitle icon={Wifi}>本机网络</CardTitle><b className="info-value">{state.me.lanIp || '—'}</b><span className="muted">局域网 IPv4</span></Card>
    <Card className="info-card span-3"><CardTitle icon={Globe2}>信令服务</CardTitle><b className="info-value signal-host" title={settings.signalDomain}>{settings.signalDomain || '—'}</b><span className="muted">{ms(state.services.signal.rttMs)}</span></Card>
    <Card className="info-card span-3"><CardTitle icon={ShieldCheck}>服务状态</CardTitle><ServiceRows services={state.services} /></Card>
    <Card className="info-card span-3"><CardTitle icon={Cpu}>资源占用</CardTitle><div><strong className="large">{appMemMB == null && coreMemMB == null ? '—' : memory.toFixed(1)}</strong><span className="unit">MB</span></div>
      <div className="memory-bar" role="presentation"><span style={{ width: `${memory > 0 ? 100 * (appMemMB ?? 0) / memory : 0}%` }} /></div>
      <div className="memory-legend"><span>应用 {appMemMB ?? '—'}</span><span>核心 {coreMemMB ?? '—'}</span></div>
    </Card>
    <div className="span-8"><RecordCard tab={tab} setTab={setTab} tunnels={state.tunnels} records={records} recordsFailed={recordsFailed} /></div>
    <div className="span-4"><Members members={state.room.members} vlanMembers={state.vlan.members} onCopyIP={onCopyIP} /></div>
  </div>
}

export function AboutCard() {
  return <Card><CardTitle icon={Server}>关于 LanLink</CardTitle><div className="about-mark">LanLink</div><p className="muted">Windows 游戏联机工具。通过 WebRTC 连接房间成员，支持端口转发和虚拟局域网。</p></Card>
}

