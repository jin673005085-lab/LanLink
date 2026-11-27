import { CircleAlert, Inbox, X, type LucideIcon } from 'lucide-react'
import { useEffect, useRef, type ReactNode } from 'react'
import type { Conn, Measure, Strategy } from '../api/types'

export const strategyLabels: Record<Strategy, string> = { auto: '自动', direct: '仅直连', tcp: '纯 TCP 直连', relay: '仅中继' }
const connLabels: Record<NonNullable<Conn>, string> = { direct: '直连', relay: '中继', connecting: '连接中' }
export const connLabel = (conn: Conn) => conn ? connLabels[conn] : '—'
export const strategiesFor = (directOnly: boolean) => ({ ...strategyLabels, ...(!directOnly && { direct: '', tcp: '' }) })
export const portLabel = (port: number) => port > 0 ? String(port) : '—'
export const ms = (value: Measure) => value == null ? '—' : `${Math.round(value)} ms`
export function metric(value: Measure, rate = false): [string, string] {
  if (value == null) return ['—', rate ? 'B/s' : 'B']
  const unit = Math.min(3, Math.floor(Math.log(Math.max(1, value)) / Math.log(1024)))
  const scaled = value / 1024 ** unit
  return [scaled.toFixed(unit > 0 && scaled < 10 ? 2 : unit > 0 && scaled < 100 ? 1 : 0), ['B', 'KB', 'MB', 'GB'][unit] + (rate ? '/s' : '')]
}
export const sizeText = (value: Measure, rate = false) => metric(value, rate).join(' ')
export function duration(seconds: number) {
  return [Math.floor(seconds / 3600), Math.floor(seconds / 60) % 60, seconds % 60].map(value => String(value).padStart(2, '0')).join(':')
}

export function Card({ children, className = '' }: { children: ReactNode; className?: string }) {
  return <section className={`card ${className}`}>{children}</section>
}
export function CardTitle({ icon: Icon, children, trailing }: { icon: LucideIcon; children: ReactNode; trailing?: ReactNode }) {
  return <h2 className="card-title"><span className="card-icon"><Icon size={15} strokeWidth={2} /></span>{children}{trailing && <span className="card-trailing">{trailing}</span>}</h2>
}
export function Empty({ text = '暂无数据' }: { text?: string }) {
  return <div className="empty"><Inbox size={22} strokeWidth={1.6} aria-hidden="true" /><span>{text}</span></div>
}
export function Pill({ tone = '', children }: { tone?: string; children: ReactNode }) {
  return <span className={`pill ${tone}`}><i aria-hidden="true" />{children}</span>
}
export function Switch({ checked, label, disabled, onChange }: { checked: boolean; label: string; disabled?: boolean; onChange: (next: boolean) => void }) {
  return <button type="button" className="switch" role="switch" aria-label={label} aria-checked={checked} disabled={disabled} onClick={() => onChange(!checked)}><span /></button>
}
export function Segmented<T extends string>({ options, value, onChange, label, disabled }: { options: Record<T, string>; value: T; onChange: (next: T) => void; label: string; disabled?: boolean }) {
  return <div className="segmented" role="group" aria-label={label}>
    {(Object.keys(options) as T[]).filter(key => options[key]).map(key => <button key={key} type="button" aria-pressed={key === value} disabled={disabled} onClick={() => onChange(key)}>{options[key]}</button>)}
  </div>
}
export function Modal({ title, onClose, children }: { title: string; onClose: () => void; children: ReactNode }) {
  const dialog = useRef<HTMLDialogElement>(null)
  useEffect(() => {
    const element = dialog.current!
    element.showModal()
    return () => element.close()
  }, [])
  return <dialog ref={dialog} aria-labelledby="dialog-title" onCancel={e => { e.preventDefault(); onClose() }} onClick={e => { if (e.target === e.currentTarget) onClose() }}>
    <div className="dialog-inner"><header><h2 id="dialog-title">{title}</h2><button className="icon-button" aria-label="关闭面板" onClick={onClose}><X size={19} /></button></header>{children}</div>
  </dialog>
}
export type Notice = { title: string; text: string; error?: boolean; retry?: () => void }
export function Toast({ notice, close, detail }: { notice: Notice; close: () => void; detail: () => void }) {
  return <div className={`toast ${notice.error ? 'error' : ''}`} role={notice.error ? 'alert' : 'status'}>
    {notice.error && <CircleAlert size={20} />}
    <div className="toast-body"><strong>{notice.title}</strong><p>{notice.text}</p>
      {notice.error && <div className="toast-actions">{notice.retry && <button className="text-button" onClick={notice.retry}>重试</button>}<button className="text-button" onClick={detail}>查看详情</button></div>}
    </div><button className="icon-button" aria-label="关闭通知" onClick={close}><X size={17} /></button>
  </div>
}
export function Skeleton() {
  return <div className="dashboard-grid skeleton-layout" role="status" aria-label="正在加载界面">
    {[7, 5, 7, 5, 3, 3, 3, 3, 8, 4].map((cols, index) => <div key={index} className={`skeleton span-${cols}`} />)}
  </div>
}


