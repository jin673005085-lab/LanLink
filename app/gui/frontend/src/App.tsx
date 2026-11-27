import { useEffect, useRef, useState } from 'react'
import { loadApi } from './api'
import type { Actions, Api, Diagnosis, Records, Settings, State, VLANDiagnosis } from './api/types'
import { AppShell, type Page } from './components/AppShell'
import { RecordCard, type RecordTab } from './components/Records'
import { Empty, Modal, Skeleton, Toast, type Notice } from './components/ui'
import { NetworkPage, PortsPage, RoomForm, RoomPage, ToolsPage } from './pages/Pages'
import { Dashboard } from './pages/dashboard/Dashboard'

type SavedRoom = { name: 'create' } | { name: 'join'; code: string }
const messageOf = (error: unknown) => error instanceof Error ? error.message : String(error || '请重试。')

export default function App() {
  const [api, setApi] = useState<Api>()
  const [state, setState] = useState<State>()
  const [settings, setSettings] = useState<Settings>()
  const [records, setRecords] = useState<Records>()
  const [recordsFailed, setRecordsFailed] = useState(false)
  const [page, navigate] = useState<Page>('dashboard')
  const [tab, setTab] = useState<RecordTab>('tunnels')
  const [modal, setModal] = useState<'room' | 'detail' | 'vlan'>()
  const [busy, setBusy] = useState(false)
  const [notice, setNotice] = useState<Notice>()
  const [startupFailed, setStartupFailed] = useState(false)
  const [diagnosis, setDiagnosis] = useState<Diagnosis>()
  const [vlanDiagnosis, setVLANDiagnosis] = useState<VLANDiagnosis>()
  const [vlanChecking, setVLANChecking] = useState(false)
  const [vlanFailed, setVLANFailed] = useState(false)
  const pendingVLAN = useRef<(() => void) | null>(null)
  const vlanDiagnosisInFlight = useRef(false)
  const [checking, setChecking] = useState(false)
  const [diagnosisFailed, setDiagnosisFailed] = useState(false)
  const lastRoom = useRef<SavedRoom>(null)
  const failed = useRef(false)
  const actionInFlight = useRef(false)
  const diagnosisInFlight = useRef(false)
  const nextDiagnosis = useRef(0)
  const [testCooling, setTestCooling] = useState(false)
  useEffect(() => {
    if (!testCooling) return
    const timer = window.setTimeout(() => setTestCooling(false), Math.max(0, nextDiagnosis.current - Date.now()))
    return () => clearTimeout(timer)
  }, [testCooling])
  const nextRoom = useRef(0)

  useEffect(() => {
    let canceled = false
    let unsubscribe: (() => void) | undefined
    async function initialize() {
      const source = await loadApi()
      if (canceled) return
      let receivedEvent = false
      unsubscribe = source.subscribe(next => { receivedEvent = true; if (!canceled) setState(next) })
      const [initial, config] = await Promise.all([source.state(), source.settings()])
      if (!canceled) {
        if (!receivedEvent) setState(initial)
        setSettings(config)
        setApi(source)
      }
    }
    void initialize().catch(error => { if (!canceled) { setStartupFailed(true); setNotice({ title: '界面加载失败', text: messageOf(error), error: true, retry: () => window.location.reload() }) } })
    return () => { canceled = true; unsubscribe?.() }
  }, [])

  useEffect(() => {
    if (!api || (page !== 'records' && page !== 'dashboard') || tab === 'tunnels') return
    let active = true
    const refresh = () => { void api.records().then(result => { if (active) { setRecords(result); setRecordsFailed(false) } }).catch(error => {
      if (active) { setRecordsFailed(true); setNotice(current => current?.error ? current : { title: '读取记录失败', text: messageOf(error), error: true, retry: refresh }) }
    }) }
    refresh()
    const timer = window.setInterval(refresh, 1000)
    return () => { active = false; clearInterval(timer) }
  }, [api, page, tab])

  async function perform<K extends keyof Actions>(name: K, payload: Actions[K]): Promise<boolean> {
    if (!api || actionInFlight.current) return false
    if (name === 'create' || name === 'join') {
      if (Date.now() < nextRoom.current) return false
      nextRoom.current = Date.now() + 3000
    }
    actionInFlight.current = true
    setBusy(true)
    try {
      await api.action(name, payload)
      if (name === 'disconnect') nextRoom.current = 0
      setState(await api.state())
      if (name === 'settings' || name === 'policy' || name === 'vlanNoiseFilter') {
        setSettings(await api.settings())
        setDiagnosis(undefined)
        setDiagnosisFailed(false)
        setNotice({ title: '设置已保存', text: '可在网络页测试当前设置。' })
      }
      return true
    } catch (error) {
      setNotice({ title: '操作失败', text: messageOf(error), error: true, retry: () => { void perform(name, payload) } })
      return false
    } finally { actionInFlight.current = false; setBusy(false) }
  }

  async function openRoom(request: SavedRoom) {
    if (actionInFlight.current || Date.now() < nextRoom.current) return
    lastRoom.current = request
    setModal(undefined)
    if (request.name === 'create') await perform('create', undefined)
    else await perform('join', { code: request.code })
  }
  function retryRoom() {
    setNotice(undefined)
    if (lastRoom.current) void openRoom(lastRoom.current)
    else setModal('room')
  }
  useEffect(() => {
    if (state?.status !== 'failed') {
      if (failed.current) setNotice(old => old?.title === '连接失败' ? undefined : old)
      failed.current = false
      return
    }
    if (failed.current) return
    failed.current = true
    setNotice({ title: '连接失败', text: state.failReason || '连接未建立，请重试。', error: true, retry: retryRoom })
  })
  useEffect(() => {
    if (!notice || notice.error) return
    const timer = window.setTimeout(() => setNotice(undefined), 2600)
    return () => clearTimeout(timer)
  }, [notice])

  async function copy(invite = false) {
    const code = state?.room.code
    if (!code) return
    const text = invite ? `来 LanLink 一起联机！打开「房间」并输入房间码 ${code}。` : code
    try {
      await (api?.clipboard ? api.clipboard(text) : navigator.clipboard.writeText(text))
      setNotice({ title: invite ? '邀请已复制' : '房间码已复制', text: invite ? '可粘贴到聊天窗口。' : code })
    } catch (error) { setNotice({ title: '复制失败', text: messageOf(error), error: true, retry: () => { void copy(invite) } }) }
  }
  async function copyIP(ip: string) {
    try {
      await (api?.clipboard ? api.clipboard(ip) : navigator.clipboard.writeText(ip))
      setNotice({ title: '虚拟 IP 已复制', text: ip })
    } catch (error) { setNotice({ title: '复制失败', text: messageOf(error), error: true, retry: () => { void copyIP(ip) } }) }
  }
  function changeVLAN(enabled: boolean, apply: () => void) {
    if (enabled && !localStorage.getItem('lanlink-vlan-admin-notice')) { pendingVLAN.current = apply; setModal('vlan'); return }
    apply()
  }
  async function diagnoseVLAN() {
    if (!api || vlanDiagnosisInFlight.current) return
    vlanDiagnosisInFlight.current = true
    setVLANChecking(true)
    setVLANFailed(false)
    try { setVLANDiagnosis(await api.diagnoseVLAN()) }
    catch (error) { setVLANDiagnosis(undefined); setVLANFailed(true); setNotice({ title: '虚拟网卡诊断失败', text: messageOf(error), error: true, retry: () => { void diagnoseVLAN() } }) }
    finally { vlanDiagnosisInFlight.current = false; setVLANChecking(false) }
  }
  async function diagnose() {
    if (!api || diagnosisInFlight.current || Date.now() < nextDiagnosis.current) return
    nextDiagnosis.current = Date.now() + 3000
    setTestCooling(true)
    diagnosisInFlight.current = true
    setChecking(true)
    setDiagnosisFailed(false)
    try { setDiagnosis(await api.diagnose()) }
    catch (error) { setDiagnosis(undefined); setDiagnosisFailed(true); setNotice({ title: '网络测试失败', text: messageOf(error), error: true, retry: () => { void diagnose() } }) }
    finally { diagnosisInFlight.current = false; setChecking(false) }
  }
  async function exportRecords(kind: RecordTab | 'support' = tab) {
    if (!api || !state) return
    try {
      const exportedAt = new Date().toISOString()
      let data
      if (kind === 'support') {
        const timeline = (await api.records()).events.filter(entry => entry.title === '联机诊断').map(({ time, detail }) => ({ time, detail }))
        if (!timeline.length) { setNotice({ title: '还没有联机诊断记录', text: '请先尝试建房、加入房间或在工具页运行诊断。' }); return }
        data = { version: import.meta.env.VITE_LANLINK_VERSION || 'dev', exportedAt, timeline }
      } else { data = kind === 'tunnels' ? state.tunnels : (await api.records())[kind] }
      const content = JSON.stringify(data, null, 2)
      const name = `lanlink-${kind}-${exportedAt.replace(/[:.]/g, '-')}.json`
      if (api.exportFile) await api.exportFile(name, content)
      else {
        const url = URL.createObjectURL(new Blob([content], { type: 'application/json' }))
        const link = document.createElement('a')
        link.href = url
        link.download = name
        link.click()
        window.setTimeout(() => URL.revokeObjectURL(url), 1000)
      }
    } catch (error) { setNotice({ title: '导出失败', text: messageOf(error), error: true, retry: () => { void exportRecords(kind) } }) }
  }
  const showPage = (next: Page) => {
    navigate(next)
    document.getElementById('main-content')?.scrollTo(0, 0)
  }
  const create = () => { void openRoom({ name: 'create' }) }
  const join = (code: string) => { void openRoom({ name: 'join', code }) }
  const leave = () => { void perform('disconnect', undefined) }
  const changeDiscovery = (enabled: boolean) => { void perform('discovery', { enabled }) }

  return <>
    <AppShell page={page} navigate={showPage} mode={api?.mode}>
      {startupFailed ? <Empty text="界面加载失败" /> : !api || !state || !settings ? <Skeleton /> : <>
        {page === 'dashboard' && <Dashboard capabilities={api.capabilities} state={state} settings={settings} records={records} recordsFailed={recordsFailed} tab={tab} setTab={setTab} busy={busy} copyCode={() => { void copy() }} onStrategy={strategy => { void perform('policy', strategy) }} onDiscovery={changeDiscovery} onVLAN={enabled => changeVLAN(enabled, () => { void perform('settings', { ...settings, vlan: enabled }) })} onCopyIP={ip => { void copyIP(ip) }} onAction={() => state.status === 'idle' ? setModal('room') : state.status === 'failed' ? retryRoom() : leave()} />}
        {page === 'room' && <RoomPage state={state} busy={busy} onCreate={create} onJoin={join} onCopy={invite => { void copy(invite) }} onCopyIP={ip => { void copyIP(ip) }} onLeave={leave} />}
        {page === 'ports' && <PortsPage capabilities={api.capabilities} state={state} busy={busy} onAdd={item => perform('addTunnel', item)} onToggle={(id, enabled) => { void perform('toggleTunnel', { id, enabled }) }} onRemove={id => { void perform('removeTunnel', { id }) }} onDiscovery={changeDiscovery} />}
        {page === 'network' && <NetworkPage policyLocked={api.mode === 'real' && !['idle', 'failed'].includes(state.status)} vlanLocked={!['idle', 'failed'].includes(state.status)} capabilities={api.capabilities} settings={settings} busy={busy} diagnosis={diagnosis} testCooling={testCooling} checking={checking} diagnosisFailed={diagnosisFailed} onSave={value => { void perform('settings', value) }} onVLAN={changeVLAN} onNoiseFilter={enabled => { void perform('vlanNoiseFilter', { enabled }) }} onTest={() => { void diagnose() }} />}
        {page === 'records' && <RecordCard tab={tab} setTab={setTab} tunnels={state.tunnels} records={records} recordsFailed={recordsFailed} onExport={() => { void exportRecords() }} onSupport={api.mode === 'real' ? () => { void exportRecords('support') } : undefined} />}
        {page === 'tools' && <ToolsPage vlanDiagnosis={vlanDiagnosis} vlanChecking={vlanChecking} vlanFailed={vlanFailed} onVLANTest={() => { void diagnoseVLAN() }} capabilities={api.capabilities} diagnosis={diagnosis} testCooling={testCooling} checking={checking} diagnosisFailed={diagnosisFailed} onTest={() => { void diagnose() }} demo={api.demo ? next => { api.demo?.(next); showPage('dashboard') } : undefined} />}
      </>}
    </AppShell>
    {modal === 'room' && <Modal title="开始联机" onClose={() => setModal(undefined)}><RoomForm busy={busy} onCreate={create} onJoin={join} /></Modal>}
    {modal === 'vlan' && <Modal title="启用虚拟局域网" onClose={() => { pendingVLAN.current = null; setModal(undefined) }}><p className="muted">虚拟网卡需要管理员权限。启用后，请以管理员身份运行 LanLink。</p><div className="button-row vlan-confirm"><button className="secondary-button" onClick={() => { pendingVLAN.current = null; setModal(undefined) }}>取消</button><button className="primary-button" onClick={() => { localStorage.setItem('lanlink-vlan-admin-notice', '1'); const apply = pendingVLAN.current; pendingVLAN.current = null; setModal(undefined); apply?.() }}>继续启用</button></div></Modal>}
    {modal === 'detail' && notice && <Modal title={notice.title} onClose={() => setModal(undefined)}><p>{notice.text}</p></Modal>}
    {notice && <Toast notice={notice} close={() => { setNotice(undefined); setModal(current => current === 'detail' ? undefined : current) }} detail={() => setModal('detail')} />}
  </>
}


