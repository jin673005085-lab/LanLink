import { createMock } from './mock'
import type { Actions, Api, Capabilities, Diagnosis, Records, Settings, State, VLANDiagnosis } from './types'

type Native = {
  go?: { main?: { Bridge?: {
    GetMode?(): Promise<string>
    GetCapabilities(): Promise<Capabilities>
    GetState(): Promise<State>
    GetSettings(): Promise<Settings>
    GetRecords(): Promise<Records>
    CreateRoom(): Promise<void>
    JoinRoom(code: string): Promise<void>
    Leave(): Promise<void>
    SetPolicy(policy: string): Promise<void>
    AddTunnel(input: string): Promise<void>
    RemoveTunnel(id: string): Promise<void>
    Action(name: string, input: string): Promise<void>
    Diagnose(): Promise<Diagnosis>
    DiagnoseVLAN(): Promise<VLANDiagnosis>
    ExportFile?(name: string, content: string): Promise<void>
  } } }
  runtime?: { EventsOnMultiple(event: string, listener: (state: State) => void, count: number): () => void; ClipboardSetText(text: string): Promise<boolean> }
}

export async function selectNativeApi(): Promise<{ active: boolean; api?: Api }> {
  const native = window as Window & Native
  const bridge = native.go?.main?.Bridge
  const runtime = native.runtime
  if (!bridge || !runtime) return { active: false }
  // Go serializes an absent slice as null. Normalize it once at the bridge.
  const normalize = (state: State): State => ({
    ...state,
    room: { ...state.room, members: state.room.members ?? [] },
    tunnels: state.tunnels ?? [],
    vlan: { enabled: state.vlan?.enabled ?? false, ifaceName: state.vlan?.ifaceName ?? '', myIp: state.vlan?.myIp ?? '', subnet: state.vlan?.subnet ?? '', members: state.vlan?.members ?? [] },
    lanDiscovery: { ...state.lanDiscovery, detected: state.lanDiscovery.detected ?? [] },
  })
  if (bridge.GetMode && await bridge.GetMode() === 'mock') return { active: false, api: { ...createMock(), clipboard: async text => { if (!await runtime.ClipboardSetText(text)) throw new Error('无法写入剪贴板，请手动复制。') }, exportFile: bridge.ExportFile ? (name, content) => bridge.ExportFile!(name, content) : undefined } }
  const capabilities = await bridge.GetCapabilities()
  const api: Api = {
    mode: 'real', capabilities: { ...capabilities, discoveryWhileConnected: false, removeTunnel: capabilities.removeTunnel ?? capabilities.addTunnel },
    state: async () => normalize(await bridge.GetState()),
    subscribe: listener => runtime.EventsOnMultiple('state:update', next => listener(normalize(next)), -1),
    settings: async () => { const settings = await bridge.GetSettings(); return { ...settings, vlanNoiseFilter: settings.vlanNoiseFilter ?? true } },
    records: async () => {
      const records = await bridge.GetRecords()
      return { events: records.events ?? [], logs: records.logs ?? [] }
    },
    async action(name, payload) {
      switch (name) {
        case 'create': await bridge.CreateRoom(); break
        case 'join': await bridge.JoinRoom((payload as Actions['join']).code); break
        case 'disconnect': await bridge.Leave(); break
        case 'policy': await bridge.SetPolicy(payload as Actions['policy']); break
        case 'addTunnel': await bridge.AddTunnel(JSON.stringify(payload)); break
        case 'removeTunnel': await bridge.RemoveTunnel((payload as Actions['removeTunnel']).id); break
        case 'settings':
          {
            const current = await bridge.GetSettings()
            await bridge.Action(name, JSON.stringify(payload))
            if (current.strategy !== (payload as Settings).strategy) await bridge.SetPolicy((payload as Settings).strategy)
          }
          break
        default: await bridge.Action(name, JSON.stringify(payload ?? {}))
      }
    },
    async diagnose() {
      const result = await bridge.Diagnose()
      return { ...result, suggestions: result.suggestions ?? [] }
    },
    async diagnoseVLAN() {
      const result = await bridge.DiagnoseVLAN()
      return { ...result, ips: result.ips ?? [], routes: result.routes ?? [], members: result.members ?? [] }
    },
    async clipboard(text) {
      if (!await runtime.ClipboardSetText(text)) throw new Error('无法写入剪贴板，请手动复制。')
    },
    exportFile: bridge.ExportFile ? (name, content) => bridge.ExportFile!(name, content) : undefined,
  }
  return { active: true, api }
}
