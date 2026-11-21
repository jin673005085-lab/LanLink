import { Copy, Download, Rows3, Users } from 'lucide-react'
import type { Member, Records, State, Tunnel } from '../api/types'
import { Card, CardTitle, Empty, Pill, Segmented, connLabel, ms, portLabel, sizeText } from './ui'

export const tabs = { tunnels: '隧道', events: '事件', logs: '日志' }
export type RecordTab = keyof typeof tabs
export function RecordCard({ tab, setTab, tunnels, records, recordsFailed = false, onExport, onSupport }: { tab: RecordTab; setTab: (tab: RecordTab) => void; tunnels: Tunnel[]; records?: Records; recordsFailed?: boolean; onExport?: () => void; onSupport?: () => void }) {
  const entries = tab === 'tunnels' ? [] : records?.[tab] ?? []
  return <Card className="record-card">
    <div className="record-header"><CardTitle icon={Rows3}>连接记录</CardTitle>
      {onSupport && <button className="small-button" onClick={onSupport}><Download size={15} />导出联机诊断</button>}
      {onExport && <button className="small-button" onClick={onExport}><Download size={15} />导出{tabs[tab]}</button>}
    </div>
    <Segmented options={tabs} value={tab} onChange={setTab} label="记录分类" />
    {tab === 'tunnels' ? tunnels.length ? <div className="table-scroll" tabIndex={0} role="region" aria-label="隧道记录"><table>
      <thead><tr><th>本机端口</th><th>目标</th><th>连接</th><th>延迟</th><th>上行</th><th>下行</th></tr></thead>
      <tbody>{tunnels.map(t => <tr key={t.id}><td><b>{portLabel(t.localPort)}</b> <span className="muted">{t.proto.toUpperCase()}</span></td><td>{t.peer || '—'} · {portLabel(t.targetPort)}</td><td>{t.enabled === false ? '已停用' : connLabel(t.conn)}</td><td>{ms(t.rtt)}</td><td>{sizeText(t.up, true)}</td><td>{sizeText(t.down, true)}</td></tr>)}</tbody>
    </table></div> : <Empty /> : recordsFailed ? <Empty text="读取记录失败，请重试" /> : !records ? <div className="skeleton diagnostic-skeleton" role="status" aria-label="正在读取记录" /> : entries.length ? <div className="table-scroll" tabIndex={0} role="region" aria-label={tabs[tab]}><table>
      <thead><tr><th>时间</th><th>标题</th><th>详情</th></tr></thead><tbody>{entries.map(r => <tr key={r.id}><td>{new Date(r.time).toLocaleTimeString('zh-CN', { hour12: false })}</td><td>{r.title}</td><td className="record-detail">{r.detail}</td></tr>)}</tbody>
    </table></div> : <Empty />}
  </Card>
}

export function Members({ members, vlanMembers, onCopyIP, expanded = false }: { members: Member[]; vlanMembers: State['vlan']['members']; onCopyIP: (ip: string) => void; expanded?: boolean }) {
  return <Card className={expanded ? 'members-card expanded' : 'members-card'}>
    <CardTitle icon={Users} trailing={<span className="count">{members.length}</span>}>房间成员</CardTitle>
    {members.length ? <ul className="member-list">{members.map((m, index) => { const ip = vlanMembers.find(member => member.id === m.id)?.ip || m.virtualIp; return <li key={m.id}>
      <div className={`avatar avatar-${index % 2}`}>{(m.name || m.id).slice(0, 1).toUpperCase()}</div>
      <div className="member-name"><b>{m.name || m.id}</b><span>{connLabel(m.conn)} · {ms(m.rttMs)}</span>{ip && <button type="button" className="member-ip" title="复制虚拟 IP" aria-label={`复制 ${m.name || m.id} 的虚拟 IP`} onClick={() => onCopyIP(ip)}>虚拟 IP：{ip} <Copy size={12} /></button>}</div>
      {expanded ? <div className="member-stats"><span>上传 {sizeText(m.up, true)}</span><span>下载 {sizeText(m.down, true)}</span><span title="按最近的对等探测超时统计">探测丢包 {m.loss == null ? '—' : `${m.loss.toFixed(1)}%`}</span></div> : <Pill tone={m.conn === 'direct' ? 'success' : m.conn === 'relay' ? 'blue' : ''}>{connLabel(m.conn)}</Pill>}
    </li> })}</ul> : <Empty />}
  </Card>
}


