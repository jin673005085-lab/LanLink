import { ClipboardCopy, DoorOpen, Gamepad2, Plus, Radio, ScanLine, Settings2, ShieldCheck, Stethoscope, Trash2, Waypoints } from 'lucide-react'
import { useState, type FormEvent } from 'react'
import { statusLabels, type Actions, type Capabilities, type Diagnosis, type VLANDiagnosis, type Proto, type Settings, type State, type Status } from '../api/types'
import { Members } from '../components/Records'
import { Card, CardTitle, Empty, Pill, Segmented, Switch, ms, portLabel, strategiesFor } from '../components/ui'
import { AboutCard, ServiceRows } from './dashboard/Dashboard'

export function RoomForm({ busy, onCreate, onJoin }: { busy: boolean; onCreate: () => void; onJoin: (code: string) => void }) {
  const [code, setCode] = useState('')
  return <div className="room-form space-y-4">
    <button type="button" className="primary-button" onClick={onCreate} disabled={busy}><Plus size={17} />创建房间</button>
    <form onSubmit={e => { e.preventDefault(); onJoin(code) }}>
      <label htmlFor="join-code">房间码</label>
      <div className="input-row"><input id="join-code" placeholder="输入 6 位数字" inputMode="numeric" pattern="[0-9]{6}" maxLength={6} required autoComplete="off" value={code} onChange={e => setCode(e.target.value.replace(/[^0-9]/g, '').slice(0, 6))} /><button className="secondary-button" disabled={busy || code.length !== 6}>加入房间</button></div>
    </form>
  </div>
}

export function RoomPage({ state, busy, onCreate, onJoin, onCopy, onCopyIP, onLeave }: { state: State; busy: boolean; onCreate: () => void; onJoin: (code: string) => void; onCopy: (invite: boolean) => void; onCopyIP: (ip: string) => void; onLeave: () => void }) {
  const { room } = state
  return <div className="page-grid">
    <Card><CardTitle icon={DoorOpen}>房间会话</CardTitle>
      {room.code && state.status !== 'failed' ? <><div className="room-code"><strong>{room.code}</strong><Pill tone="blue">{room.role === 'host' ? '房主' : '访客'}</Pill></div>{(state.vlan.myIp || room.virtualIp) && <p>本机虚拟 IP：{state.vlan.myIp || room.virtualIp}</p>}<div className="button-row"><button className="secondary-button" onClick={() => onCopy(false)}><ClipboardCopy size={16} />复制房间码</button><button className="primary-button" onClick={() => onCopy(true)}><ClipboardCopy size={16} />复制邀请</button><button className="text-button danger" disabled={busy} onClick={onLeave}>离开房间</button></div></> : <RoomForm busy={busy} onCreate={onCreate} onJoin={onJoin} />}
    </Card>
    <Members members={room.members} vlanMembers={state.vlan.members} onCopyIP={onCopyIP} expanded />
  </div>
}

export function PortsPage({ state, busy, capabilities, onAdd, onToggle, onRemove, onDiscovery }: { state: State; busy: boolean; capabilities: Capabilities; onAdd: (item: Actions['addTunnel']) => Promise<boolean>; onToggle: (id: string, enabled: boolean) => void; onRemove: (id: string) => void; onDiscovery: (enabled: boolean) => void }) {
  const [proto, setProto] = useState<Proto>('tcp')
  const [localPort, setLocal] = useState('')
  const [targetPort, setTarget] = useState('')
  async function add(e: FormEvent) {
    e.preventDefault()
    if (await onAdd({ proto, localPort: Number(localPort), targetPort: Number(targetPort), peer: '' })) {
      setLocal('')
      setTarget('')
    }
  }
  if (state.vlan.myIp || state.room.virtualIp) return <Card><CardTitle icon={Gamepad2}>虚拟局域网</CardTitle><p className="muted">在「房间」查看成员虚拟 IP。游戏请用对方虚拟 IP 和原端口直接连接。</p></Card>
  return <div className="page-grid">
    <Card><CardTitle icon={Radio}>Minecraft 局域网世界</CardTitle><div className="setting-row"><div><b>公告转发</b><p className="muted">将房间内的世界显示在 Minecraft 多人游戏列表。</p></div><Switch label="公告转发" checked={state.lanDiscovery.enabled} disabled={busy || (!capabilities.discoveryWhileConnected && !['idle', 'failed'].includes(state.status))} onChange={onDiscovery} /></div>
      {state.lanDiscovery.detected.length ? <ul className="plain-list">{state.lanDiscovery.detected.map((world, index) => <li key={`${world.port}-${index}`}><ScanLine size={16} /><b>{world.motd}</b><Pill tone="success">端口 {world.port}</Pill></li>)}</ul> : <><Empty />{state.lanDiscovery.enabled && <p className="muted text-center">请让房主在 Minecraft 中选择「对局域网开放」。</p>}</>}
    </Card>
    <Card><CardTitle icon={Plus}>手动添加端口</CardTitle><p className="capability-note">房主与访客请配置相同的协议和目标端口。房主可留空本机端口。</p>{capabilities.addTunnel ? <form className="port-form" onSubmit={add}>
      <label>协议<select value={proto} onChange={e => setProto(e.target.value as Proto)}><option value="tcp">TCP</option><option value="udp">UDP</option></select></label>
      <label>本机端口<input type="number" inputMode="numeric" value={localPort} onChange={e => setLocal(e.target.value)} required={state.room.role !== 'host'} min={1} max={65535} placeholder={state.room.role === 'host' ? '房主可留空' : '25565'} /></label>
      <label>目标端口<input type="number" inputMode="numeric" value={targetPort} onChange={e => setTarget(e.target.value)} required min={1} max={65535} placeholder="25565" /></label>
      <button className="primary-button" disabled={busy}><Plus size={16} />添加</button>
    </form> : <p className="capability-note">当前服务不支持手动添加隧道。</p>}</Card>
    <Card className="page-wide"><CardTitle icon={Gamepad2}>游戏隧道</CardTitle>
      {state.tunnels.length ? <ul className="plain-list">{state.tunnels.map(t => <li key={t.id}><Pill tone="blue">{t.proto.toUpperCase()}</Pill><b>{portLabel(t.localPort)} → {portLabel(t.targetPort)}</b><span className="muted grow">{t.peer}</span><Switch label={`${t.proto.toUpperCase()} ${t.localPort} 隧道`} checked={t.enabled !== false} disabled={busy || !capabilities.toggleTunnel} onChange={enabled => onToggle(t.id, enabled)} />{t.id !== 'minecraft' && <button className="icon-button" aria-label={`删除 ${t.proto.toUpperCase()} ${t.localPort} 隧道`} title="删除隧道" disabled={busy || !(capabilities.removeTunnel ?? capabilities.addTunnel)} onClick={() => onRemove(t.id)}><Trash2 size={16} /></button>}</li>)}</ul> : <Empty />}
    </Card>
  </div>
}

function DiagnosisCard({ diagnosis, checking, failed }: { diagnosis?: Diagnosis; checking: boolean; failed: boolean }) {
  if (checking) return <div className="skeleton diagnostic-skeleton" role="status" aria-label="正在测试网络" />
  if (failed) return <Empty text="诊断未完成，请重试" />
  if (!diagnosis) return <Empty text="暂无诊断结果，请先开始测试" />
  const { signal, stun, turn } = diagnosis.services
  const advice = [
    signal.ok === false && '无法访问信令服务：检查网络和信令域名，然后重试。',
    stun.ok === false && 'STUN 未响应：检查网络是否限制 UDP，或尝试更换网络。',
    turn.ok === false && 'TURN 不可用：检查信令服务和网络，必要时联系房间服务管理员。',
    turn.ok == null && 'TURN 尚未验证：直连失败时暂时无法确定中继是否可用。',
    diagnosis.natType === '映射随目标变化' && '当前映射随目标变化，直连可能较困难；可以尝试自动策略或仅中继。',
  ].filter(Boolean)
  return <div className="diagnosis"><div className="setting-row"><b>NAT 映射</b><span>{diagnosis.natType || '未知'}</span></div><p className="capability-note">比较两个 STUN 服务返回的映射，仅反映本次测试，不能判断完整 NAT 类型。</p><ServiceRows services={diagnosis.services} diagnostic />{(advice.length > 0 || diagnosis.suggestions.length > 0) && <><h3 className="diagnosis-heading">建议与详情</h3><ul className="suggestions">{[...advice, ...diagnosis.suggestions].map((text, index) => <li key={index}>{text}</li>)}</ul></>}</div>
}

export function NetworkPage({ settings, busy, capabilities, diagnosis, checking, testCooling, diagnosisFailed, onSave, onTest, onVLAN, onNoiseFilter, policyLocked, vlanLocked }: { settings: Settings; busy: boolean; capabilities: Capabilities; diagnosis?: Diagnosis; checking: boolean; testCooling: boolean; diagnosisFailed: boolean; onSave: (settings: Settings) => void; onTest: () => void; onVLAN: (enabled: boolean, apply: () => void) => void; onNoiseFilter: (enabled: boolean) => void; policyLocked: boolean; vlanLocked: boolean }) {
  const [domain, setDomain] = useState(settings.signalDomain)
  const [proxyPort, setProxyPort] = useState(settings.proxyPort ? String(settings.proxyPort) : '')
  const [ipv4Only, setIPv4Only] = useState(settings.ipv4Only)
  const [icePort, setIcePort] = useState(String(settings.icePort))
  const [tcpPublicIpv4, setTcpPublicIpv4] = useState(settings.tcpPublicIpv4)
  const [stun, setStun] = useState(settings.stun.join('\n'))
  const [strategy, setStrategy] = useState(settings.strategy)
  const tcp = strategy === 'tcp'
  const [turn, setTurn] = useState(settings.turn)
  const [vlan, setVlan] = useState(settings.vlan ?? false)
  return <div className="page-grid network-page">
    <Card><CardTitle icon={Settings2}>网络设置</CardTitle>{capabilities.details && <p className="capability-note">{capabilities.details}</p>}
      <form className="settings-form" onSubmit={e => { e.preventDefault(); onSave({ signalDomain: domain.trim(), proxyPort: Number(proxyPort), ipv4Only, icePort: Number(icePort), tcpPublicIpv4: tcpPublicIpv4.trim(), stun: stun.split(/\r?\n/).map(item => item.trim()).filter(Boolean), strategy, turn, vlan, vlanNoiseFilter: settings.vlanNoiseFilter }) }}>
        <label>信令域名<input value={domain} onChange={e => setDomain(e.target.value)} placeholder="signal.example.com" required /></label>
        <label>本地 HTTP 代理端口<input type="number" inputMode="numeric" min={1} max={65535} step={1} value={proxyPort} onChange={e => setProxyPort(e.target.value)} placeholder="7897" aria-describedby="proxy-port-help" disabled={busy || policyLocked} /><small id="proxy-port-help" className="muted">只代理信令服务请求，游戏流量走成员间的连接。留空使用默认网络设置。</small></label>
        <div className="setting-row"><b>仅 IPv4 模式</b><Switch checked={ipv4Only || tcp} label="仅 IPv4 模式" disabled={busy || policyLocked || tcp} onChange={setIPv4Only} /></div>
        <label>{tcp ? '直连 TCP 监听端口' : '直连 UDP 首选端口'}<input type="number" min={1} max={65535} step={1} required value={icePort} onChange={e => setIcePort(e.target.value)} disabled={busy || policyLocked} /></label>
        {tcp && <label>房主公网 IPv4（选填）<input value={tcpPublicIpv4} onChange={e => setTcpPublicIpv4(e.target.value)} disabled={busy || policyLocked} /><small className="muted">同一局域网留空。跨网时，把路由器的同号 TCP 端口转发到电脑，再填公网 IPv4。</small></label>}
        <label>STUN 列表<textarea rows={3} value={stun} onChange={e => setStun(e.target.value)} placeholder={capabilities.customStun ? "每行一个主机和端口" : "由信令服务器配置"} required={capabilities.customStun} disabled={!capabilities.customStun} /></label>
        <div><span className="field-label">连接策略</span><Segmented options={strategiesFor(capabilities.directOnly)} value={strategy} onChange={setStrategy} label="连接策略" disabled={policyLocked || busy} />{strategy === 'direct' && <p className="muted">双方均需选择仅直连。若打洞失败，游戏不会改走中继。</p>}</div>
        <div className="setting-row"><b>启用 TURN</b><Switch checked={strategy !== 'direct' && !tcp && turn} label="启用 TURN" disabled={strategy === 'direct' || tcp || !capabilities.disableTurn} onChange={setTurn} /></div>
        <div className="setting-row"><div><b>虚拟局域网</b><p className="muted">切换为虚拟网卡模式，在房间里通过虚拟 IP 和游戏原端口互连。需要管理员权限。</p></div><Switch checked={vlan} label="虚拟局域网" disabled={busy || vlanLocked} onChange={enabled => onVLAN(enabled, () => setVlan(enabled))} /></div>
        <div className="setting-row"><div><b>过滤局域网噪音</b><p className="muted">过滤 NetBIOS、SSDP、mDNS 和 LLMNR，保留 Minecraft 公告。</p></div><Switch checked={settings.vlanNoiseFilter} label="过滤局域网噪音" disabled={busy} onChange={onNoiseFilter} /></div>
        <button className="primary-button" disabled={busy || policyLocked}>保存设置</button>
      </form>
    </Card>
    <Card><CardTitle icon={Stethoscope}>服务测试</CardTitle><button className="secondary-button" onClick={onTest} disabled={checking || testCooling || !capabilities.diagnose}>{checking ? '测试中' : '测试已保存的设置'}</button>{capabilities.diagnose ? <DiagnosisCard diagnosis={diagnosis} checking={checking} failed={diagnosisFailed} /> : <p className="capability-note mt-3">当前服务不支持网络诊断。</p>}</Card>
  </div>
}

export function ToolsPage({ diagnosis, checking, testCooling, diagnosisFailed, onTest, vlanDiagnosis, vlanChecking, vlanFailed, onVLANTest, demo, capabilities }: { diagnosis?: Diagnosis; checking: boolean; testCooling: boolean; diagnosisFailed: boolean; onTest: () => void; vlanDiagnosis?: VLANDiagnosis; vlanChecking: boolean; vlanFailed: boolean; onVLANTest: () => void; capabilities: Capabilities; demo?: (status: Status | 'cycle') => void }) {
  return <div className="page-grid">
    <Card><CardTitle icon={Stethoscope}>网络诊断</CardTitle><button className="primary-button" onClick={onTest} disabled={checking || testCooling || !capabilities.diagnose}>{checking ? '诊断中' : '开始诊断'}</button>{capabilities.diagnose ? <DiagnosisCard diagnosis={diagnosis} checking={checking} failed={diagnosisFailed} /> : <p className="capability-note mt-3">当前服务不支持网络诊断。</p>}</Card>
    <Card><CardTitle icon={Waypoints}>虚拟网卡诊断</CardTitle><button className="secondary-button" onClick={onVLANTest} disabled={vlanChecking}>{vlanChecking ? '诊断中' : '诊断虚拟网卡'}</button>
      {vlanChecking ? <div className="skeleton diagnostic-skeleton" role="status" aria-label="正在诊断虚拟网卡" /> : vlanFailed ? <Empty text="虚拟网卡诊断失败，请重试" /> : !vlanDiagnosis ? <Empty text="暂无诊断结果，请先开始诊断" /> : <div className="vlan-diagnosis">
        <div className="setting-row"><b>网卡</b><span>{vlanDiagnosis.ifaceName || 'LanLink'} · {vlanDiagnosis.exists ? '存在' : '未找到'}</span></div>
        <div className="setting-row"><b>IP 地址</b><span>{vlanDiagnosis.ips.join('、') || '暂无数据'}</span></div>
        <div className="setting-row"><b>路由</b><span>{vlanDiagnosis.routes.join('、') || '暂无数据'}</span></div>
        <div className="setting-row"><b>防火墙类别</b><span>{vlanDiagnosis.firewall || '暂无数据'}</span></div>
        {vlanDiagnosis.error && <p className="diagnostic-error">{vlanDiagnosis.error}</p>}
        <h3 className="diagnosis-heading">成员 Ping</h3>{vlanDiagnosis.members.length ? <ul className="plain-list vlan-pings">{vlanDiagnosis.members.map(member => <li key={member.id}><b>{member.id}</b><span>{member.ip || '—'} · {member.error || `${ms(member.rttMs)} · 丢包 ${member.loss == null ? '—' : `${member.loss.toFixed(1)}%`}`}</span></li>)}</ul> : <Empty text="暂无成员" />}
      </div>}
    </Card>
    <AboutCard />
    <Card className="page-wide"><CardTitle icon={ShieldCheck}>防火墙提示</CardTitle><p className="muted firewall-note">如果能加入房间却无法连接，或 Minecraft 找不到局域网世界，请检查 Windows 安全中心 → 防火墙和网络保护 → 允许应用通过防火墙，确认 LanLink 与游戏在当前网络类型下被允许。公司或公共网络可能限制 UDP，可更换网络或联系网络管理员。</p></Card>
    {demo && <Card className="page-wide"><CardTitle icon={Waypoints}>连接状态演示</CardTitle><div className="button-row demo-row">{(Object.keys(statusLabels) as Status[]).map(status => <button className="secondary-button" key={status} onClick={() => demo(status)}>{statusLabels[status]}</button>)}<button className="primary-button" onClick={() => demo('cycle')}>自动循环</button></div></Card>}
  </div>
}

