import { Activity, ChartNoAxesCombined, ChevronRight, CircleHelp, DoorOpen, Gamepad2, LayoutDashboard, Network, PanelLeftClose, PanelLeftOpen, Radio, Terminal, Waypoints } from 'lucide-react'
import { useState, type ReactNode } from 'react'

export const navigation = [
  { id: 'dashboard', label: '仪表盘', icon: LayoutDashboard, description: '连接状态、实时流量与房间成员' },
  { id: 'room', label: '房间', icon: DoorOpen, description: '创建房间或使用六位房间码加入' },
  { id: 'ports', label: '游戏端口', icon: Gamepad2, description: 'Minecraft 局域网世界与游戏端口转发' },
  { id: 'network', label: '网络', icon: Network, description: '信令、STUN 与 WebRTC 连接策略' },
  { id: 'records', label: '记录', icon: Terminal, description: '查看和导出隧道、事件与日志' },
  { id: 'tools', label: '工具', icon: CircleHelp, description: '网络诊断与 LanLink 应用信息' },
] as const
export type Page = typeof navigation[number]['id']

export function AppShell({ page, navigate, mode, children }: { page: Page; navigate: (page: Page) => void; mode?: 'mock' | 'real'; children: ReactNode }) {
  const [collapsed, setCollapsed] = useState(false)
  const current = navigation.find(item => item.id === page)!
  return <div className={`app-shell ${collapsed ? 'collapsed' : ''}`}>
    <aside className="sidebar">
      <div className="sidebar-heading">
        <div className="brand"><div className="brand-mark"><Waypoints size={21} /></div><b className="nav-text">LanLink</b></div>
        <button type="button" className="icon-button sidebar-toggle" aria-label={collapsed ? '展开侧栏' : '折叠侧栏'} title={collapsed ? '展开侧栏' : '折叠侧栏'} onClick={() => setCollapsed(!collapsed)}>{collapsed ? <PanelLeftOpen size={17} /> : <PanelLeftClose size={17} />}</button>
      </div>
      <nav aria-label="主导航" className="navigation">
        {navigation.map(({ id, label, icon: Icon }) => <button key={id} type="button" onClick={() => navigate(id)} aria-current={id === page ? 'page' : undefined} aria-label={label} title={label}>
          <Icon size={18} /><span className="nav-text">{label}</span>{id === page && <ChevronRight size={14} className="nav-text nav-arrow" />}
        </button>)}
      </nav>
      <div className="sidebar-footer" title="点对点游戏联机"><Activity size={17} /><span className="nav-text">点对点游戏联机</span></div>
    </aside>
    <main className="main-content" id="main-content">
      <header className="page-header">
        <div><h1>{current.label}</h1><p>{current.description}</p></div>
        {mode && <span className="mode-tag">{mode === 'mock' ? <ChartNoAxesCombined size={15} /> : <Radio size={15} />}{mode === 'mock' ? 'Mock 演示' : '实时模式'}</span>}
      </header>
      <div key={page} className="page-enter">{children}</div>
    </main>
  </div>
}
