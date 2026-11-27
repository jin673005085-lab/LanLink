export const statusLabels = {
  idle: '未连接', signaling: '信令中', punching: '打洞中', connected: '已连接', reconnecting: '重连中', failed: '失败',
} as const
export type Status = keyof typeof statusLabels
export type Conn = 'direct' | 'relay' | 'connecting' | null
export type Strategy = 'auto' | 'direct' | 'tcp' | 'relay'
export type Proto = 'tcp' | 'udp'
export type Measure = number | null
export type Service = { ok: boolean | null; rttMs: Measure }
export type Member = { id: string; name: string; virtualIp?: string; conn: Conn; rttMs: Measure; up: Measure; down: Measure; loss: Measure }
export type Tunnel = { id: string; proto: Proto; localPort: number; targetPort: number; peer: string; conn: Conn; rtt: Measure; up: Measure; down: Measure; enabled?: boolean }
export type State = {
  status: Status; failReason: string; uptimeSec: number
  me: { publicIp: string; country: string; org: string; natType: string; lanIp: string; quality: 'good' | 'fair' | 'poor' | '' }
  room: { code: string; role: 'host' | 'guest' | ''; virtualIp?: string; members: Member[] }
  traffic: { upBps: Measure; downBps: Measure; upPeak: Measure; downPeak: Measure; upTotal: Measure; downTotal: Measure }
  services: { signal: Service; stun: Service; turn: Service }
  tunnels: Tunnel[]
  lanDiscovery: { enabled: boolean; detected: { motd: string; port: number }[] }
  vlan: { enabled: boolean; ifaceName: string; myIp: string; subnet: string; members: { id: string; ip: string; rttMs: Measure; loss: Measure }[] }
  resource: { appMemMB: Measure; coreMemMB: Measure }
}
export type Settings = { signalDomain: string; proxyPort: number; ipv4Only: boolean; icePort: number; tcpPublicIpv4: string; stun: string[]; strategy: Strategy; turn: boolean; vlan: boolean; vlanNoiseFilter: boolean }
export type RecordEntry = { id: string; time: string; title: string; detail: string }
export type Records = { events: RecordEntry[]; logs: RecordEntry[] }
export type VLANDiagnosis = { ifaceName: string; exists: boolean; ips: string[]; routes: string[]; firewall: string; members: { id: string; ip: string; rttMs: Measure; loss: Measure; error: string }[]; error: string }
export type Diagnosis = { natType: string; services: State['services']; suggestions: string[] }
export type Actions = {
  create: undefined; join: { code: string }; disconnect: undefined; discovery: { enabled: boolean }
  settings: Settings; vlanNoiseFilter: { enabled: boolean }; addTunnel: Pick<Tunnel, 'proto' | 'localPort' | 'targetPort' | 'peer'>
  toggleTunnel: { id: string; enabled: boolean }; removeTunnel: { id: string }; policy: Strategy
}
export type Capabilities = { addTunnel: boolean; removeTunnel?: boolean; toggleTunnel: boolean; directOnly: boolean; disableTurn: boolean; customStun: boolean; diagnose: boolean; discoveryWhileConnected: boolean; details: string }
export const fullCapabilities: Capabilities = { addTunnel: true, removeTunnel: true, toggleTunnel: true, directOnly: true, disableTurn: true, customStun: true, diagnose: true, discoveryWhileConnected: true, details: '' }
export type Api = {
  capabilities: Capabilities
  mode: 'mock' | 'real'
  state: () => Promise<State>
  subscribe: (listener: (state: State) => void) => () => void
  settings: () => Promise<Settings>
  records: () => Promise<Records>
  action: <K extends keyof Actions>(name: K, payload: Actions[K]) => Promise<void>
  diagnose: () => Promise<Diagnosis>
  diagnoseVLAN: () => Promise<VLANDiagnosis>
  demo?: (status: Status | 'cycle') => void
  clipboard?: (text: string) => Promise<void>
  exportFile?: (name: string, content: string) => Promise<void>
}

