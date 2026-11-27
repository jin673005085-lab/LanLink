const assert = require('node:assert/strict')
const { chromium } = require(process.env.LANLINK_PLAYWRIGHT_MODULE || 'playwright')

async function main() {
  const browser = await chromium.launch({ channel: 'msedge', args: ['--disable-extensions'] })
  try {
    const page = await browser.newPage({ viewport: { width: 1180, height: 760 } })
    const errors = []
    page.on('pageerror', error => errors.push(error.message))
    await page.addInitScript(() => {
      const service = { ok: true, rttMs: 12 }
      const settings = { signalDomain: 'test.example', proxyPort: 0, stun: ['stun.example:3478'], strategy: 'auto', turn: true, vlan: false, vlanNoiseFilter: true }
      const state = {
        status: 'idle', failReason: '', uptimeSec: 0,
        me: { publicIp: '', country: '', org: '', natType: '', lanIp: '', quality: '' },
        room: { code: '', role: '', members: null },
        traffic: { upBps: 0, downBps: 0, upPeak: 0, downPeak: 0, upTotal: 0, downTotal: 0 },
        services: { signal: service, stun: service, turn: service }, tunnels: null,
        lanDiscovery: { enabled: true, detected: null }, vlan: { enabled: false, ifaceName: '', myIp: '', subnet: '', members: null }, resource: { appMemMB: 1, coreMemMB: 1 },
      }
      window.calls = []
      window.testDiagnostic = { signal: true, stun: true, turn: true, fail: false, pending: false, suggestions: [] }
      window.testRecords = { pending: false, fail: false }
      window.testVLAN = { pending: false, fail: false }
      let listener
      const call = (name, ...args) => { window.calls.push([name, ...args]) }
      const emit = () => listener?.(structuredClone(state))
      window.runtime = { EventsOnMultiple: (_event, callback) => { listener = callback; return () => {} }, ClipboardSetText: async text => { call('ClipboardSetText', text); return true } }
      window.go = { main: { Bridge: {
        GetCapabilities: async () => ({ addTunnel: true, toggleTunnel: true, directOnly: true, disableTurn: false, customStun: false, diagnose: true, discoveryWhileConnected: true, details: '' }),
        GetState: async () => structuredClone(state), GetSettings: async () => structuredClone(settings), GetRecords: async () => {
          if (window.testRecords.pending) await new Promise(resolve => { window.resolveRecords = resolve })
          if (window.testRecords.fail) throw new Error('记录读取出错')
          return window.testRecords.data || { events: null, logs: null }
        },
        CreateRoom: async () => { call('CreateRoom'); state.status = 'connected'; state.room = { code: '123456', role: 'host', ...(settings.vlan ? { virtualIp: '10.26.1.1' } : {}), members: [{ id: 'guest', name: 'guest', ...(settings.vlan ? { virtualIp: '10.26.1.2' } : {}), conn: 'direct', rttMs: 1, up: 0, down: 0, loss: 0 }] }; state.vlan = { enabled: settings.vlan, ifaceName: 'LanLink', myIp: settings.vlan ? '10.26.1.1' : '', subnet: '10.26.1.0/24', members: settings.vlan ? [{ id: 'guest', ip: '10.26.1.2', rttMs: 1, loss: 0 }] : [] }; emit() },
        JoinRoom: async code => { call('JoinRoom', code); state.status = 'connected'; state.room = { code, role: 'guest', members: [] }; emit() },
        Leave: async () => { call('Leave'); state.status = 'idle'; state.room = { code: '', role: '', members: [] }; emit() },
        SetPolicy: async policy => { call('SetPolicy', policy); settings.strategy = policy },
        AddTunnel: async input => { call('AddTunnel', input); state.tunnels = [...(state.tunnels || []), { ...JSON.parse(input), id: 't1', enabled: true, conn: null, rtt: null, up: 0, down: 0 }]; emit() },
        RemoveTunnel: async id => { call('RemoveTunnel', id); state.tunnels = state.tunnels.filter(t => t.id !== id); emit() },
        Action: async (name, input) => { call('Action', name, input); const payload = JSON.parse(input); if (name === 'toggleTunnel') state.tunnels.find(t => t.id === payload.id).enabled = payload.enabled; if (name === 'discovery') state.lanDiscovery.enabled = payload.enabled; if (name === 'settings') { Object.assign(settings, payload); state.vlan.enabled = settings.vlan }; if (name === 'vlanNoiseFilter') settings.vlanNoiseFilter = payload.enabled; emit() },
        Diagnose: async () => {
          call('Diagnose')
          if (window.testDiagnostic.pending) await new Promise(resolve => { window.resolveDiagnostic = resolve })
          if (window.testDiagnostic.fail) throw new Error('探测连接中断')
          return { natType: '映射一致', services: { signal: { ok: window.testDiagnostic.signal, rttMs: null }, stun: { ok: window.testDiagnostic.stun, rttMs: null }, turn: { ok: window.testDiagnostic.turn, rttMs: window.testDiagnostic.turn ? 25 : null } }, suggestions: window.testDiagnostic.suggestions }
        },
        DiagnoseVLAN: async () => { call('DiagnoseVLAN'); if (window.testVLAN.pending) await new Promise(resolve => { window.resolveVLAN = resolve }); if (window.testVLAN.fail) throw new Error('诊断失败'); return { ifaceName: 'LanLink', exists: true, ips: ['10.26.1.1'], routes: ['224.0.2.60/32'], firewall: '专用 · 规则启用', members: [{ id: 'guest', ip: '10.26.1.2', rttMs: 2, loss: 0, error: '' }], error: '' } },
        ExportFile: async (name, content) => { call('ExportFile', name, content) },
      } } }
    })
    const nav = label => page.getByRole('navigation').getByRole('button', { name: label, exact: true }).click()
    const button = label => page.getByRole('button', { name: label, exact: true })
    await page.goto(process.env.LANLINK_SMOKE_URL || 'http://127.0.0.1:5175/')
    await page.getByText('实时模式', { exact: true }).waitFor()
    await page.getByRole('switch', { name: '虚拟局域网' }).click()
    await page.getByRole('dialog').getByText('需要管理员权限', { exact: false }).waitFor()
    await button('取消').click()
    assert.equal(await page.getByRole('switch', { name: '虚拟局域网' }).getAttribute('aria-checked'), 'false')
    await nav('网络')
    await page.getByRole('switch', { name: '虚拟局域网' }).click()
    await page.getByRole('dialog').getByText('需要管理员权限', { exact: false }).waitFor()
    await button('继续启用').click()
    await page.getByLabel('本地 HTTP 代理端口').fill('7897')
    await page.getByRole('switch', { name: '仅 IPv4 模式' }).click()
    await page.getByLabel('直连 UDP 首选端口').fill('42821')
    await button('保存设置').click()
    await page.waitForFunction(() => window.calls.some(([method, name, data]) => method === 'Action' && name === 'settings' && JSON.parse(data).proxyPort === 7897 && JSON.parse(data).ipv4Only === true && JSON.parse(data).icePort === 42821 && JSON.parse(data).vlan === true))
    await nav('仪表盘')
    await page.locator('.status-card').getByText('虚拟局域网', { exact: true }).waitFor()
    await page.getByRole('switch', { name: '虚拟局域网' }).click()
    await page.getByRole('switch', { name: '虚拟局域网', checked: false }).waitFor()
    await page.getByRole('switch', { name: '虚拟局域网' }).click()
    await page.getByRole('switch', { name: '虚拟局域网', checked: true }).waitFor()
    assert.equal(await page.getByRole('dialog').count(), 0)
    await page.getByRole('switch', { name: '公告转发' }).click()
    await page.waitForFunction(() => window.calls.some(call => call[0] === 'Action' && call[1] === 'discovery'))
    await button('仅直连').click()
    await page.waitForFunction(() => window.calls.some(call => call[0] === 'SetPolicy' && call[1] === 'direct'))
    await button('仅中继').click()
    await page.waitForFunction(() => window.calls.some(call => call[0] === 'SetPolicy' && call[1] === 'relay'))
    await nav('房间')
    await button('创建房间').evaluate(el => { for (let i = 0; i < 7; i++) el.click() })
    await page.getByText('123456', { exact: true }).waitFor()
    assert.equal(await page.evaluate(() => window.calls.filter(([name]) => name === 'CreateRoom').length), 1)
    await page.getByText('本机虚拟 IP：10.26.1.1').waitFor()
    await page.getByText('虚拟 IP：10.26.1.2', { exact: false }).waitFor()
    await button('复制 guest 的虚拟 IP').click()
    await page.waitForFunction(() => window.calls.some(call => call[0] === 'ClipboardSetText' && call[1] === '10.26.1.2'))
    await nav('游戏端口')
    await page.getByText('游戏请用对方虚拟 IP 和原端口直接连接。', { exact: false }).waitFor()
    assert.equal(await button('添加').count(), 0)
    await nav('网络')
    assert.equal(await page.getByRole('switch', { name: '虚拟局域网' }).isDisabled(), true)
    await page.getByRole('switch', { name: '过滤局域网噪音' }).click()
    await page.waitForFunction(() => window.calls.some(call => call[0] === 'Action' && call[1] === 'vlanNoiseFilter' && JSON.parse(call[2]).enabled === false))
    await nav('房间')
    await button('离开房间').click()
    await nav('网络')
    await page.getByRole('switch', { name: '虚拟局域网' }).click()
    await button('保存设置').click()
    await page.waitForFunction(() => window.calls.some(([method, name, data]) => method === 'Action' && name === 'settings' && JSON.parse(data).vlan === false))
    await nav('房间')
    await button('创建房间').click()
    await nav('游戏端口')
    assert.equal(await page.getByRole('switch', { name: '公告转发' }).isDisabled(), true)
    await page.getByLabel('协议').selectOption('udp')
    await page.getByLabel('目标端口').fill('27771')
    await button('添加').click()
    await page.getByRole('switch', { name: 'UDP 0 隧道' }).click()
    await button('删除 UDP 0 隧道').click()
    await page.waitForFunction(() => window.calls.some(call => call[0] === 'RemoveTunnel'))
    const calls = await page.evaluate(() => window.calls)
    assert.deepEqual(JSON.parse(calls.find(call => call[0] === 'AddTunnel')[1]), { proto: 'udp', localPort: 0, targetPort: 27771, peer: '' })
    assert.deepEqual(calls.find(call => call[0] === 'Action' && call[1] === 'toggleTunnel').slice(1), ['toggleTunnel', '{"id":"t1","enabled":false}'])
    assert.deepEqual(calls.find(call => call[0] === 'RemoveTunnel'), ['RemoveTunnel', 't1'])
    await nav('网络')
    assert.equal(await button('自动').isDisabled(), true)
    assert.equal(await page.getByRole('switch', { name: '虚拟局域网' }).isDisabled(), true)
    await button('测试已保存的设置').click()
    await page.getByText('映射一致', { exact: true }).waitFor()
    await nav('工具')
    await page.getByText('防火墙提示', { exact: true }).waitFor()
    assert.equal(await button('开始诊断').isDisabled(), true)
    await button('开始诊断').evaluate(el => { for (let i = 0; i < 7; i++) el.click() })
    assert.equal(await page.evaluate(() => window.calls.filter(([name]) => name === 'Diagnose').length), 1)
    await page.evaluate(() => { window.testVLAN.pending = true; window.testVLAN.fail = true })
    await button('诊断虚拟网卡').click()
    await page.getByRole('status', { name: '正在诊断虚拟网卡' }).waitFor()
    await page.evaluate(() => window.resolveVLAN())
    await page.getByText('虚拟网卡诊断失败，请重试').waitFor()
    await page.evaluate(() => { window.testVLAN.pending = false; window.testVLAN.fail = false })
    await button('重试').click()
    await page.getByText('专用 · 规则启用').waitFor()
    await page.getByText('224.0.2.60/32').waitFor()
    await page.getByText('10.26.1.2 · 2 ms · 丢包 0.0%').waitFor()
    await button('关闭通知').click()
    await page.getByText('Windows 安全中心', { exact: false }).waitFor()
    const turnRow = page.locator('.diagnosis .service-list li').filter({ hasText: 'TURN' })
    assert.match(await turnRow.innerText(), /可用.*25/)
    await page.evaluate(() => { window.testDiagnostic.turn = null; window.testDiagnostic.suggestions = ['凭证服务尚未响应'] })
    await button('开始诊断').click()
    await turnRow.getByText('尚未验证', { exact: true }).waitFor()
    await page.getByText('凭证服务尚未响应', { exact: true }).waitFor()
    await page.evaluate(() => { window.testDiagnostic.signal = false; window.testDiagnostic.stun = false; window.testDiagnostic.turn = false; window.testDiagnostic.suggestions = ['TURN 凭证获取失败'] })
    await button('开始诊断').click()
    await turnRow.getByText('不可用', { exact: true }).waitFor()
    await page.getByText('TURN 凭证获取失败', { exact: true }).waitFor()
    await page.getByText('无法访问信令服务', { exact: false }).waitFor()
    await page.getByText('STUN 未响应', { exact: false }).waitFor()
    for (const colorScheme of ['light', 'dark']) {
      await page.emulateMedia({ colorScheme })
      for (const width of [1180, 980]) {
        await page.setViewportSize({ width, height: 640 })
        assert.equal(await page.locator('main').evaluate(element => element.scrollWidth > element.clientWidth + 1), false, `工具页横向溢出 ${colorScheme} ${width}`)
      }
    }
    await page.setViewportSize({ width: 1180, height: 760 })
    await page.evaluate(() => { window.testDiagnostic.pending = true; window.testDiagnostic.fail = true })
    await button('开始诊断').click()
    await page.getByRole('status', { name: '正在测试网络' }).waitFor()
    const beforeClicks = await page.evaluate(() => window.calls.filter(([name]) => name === 'Diagnose').length)
    await button('诊断中').evaluate(el => { for (let i = 0; i < 7; i++) el.click() })
    assert.equal(await page.evaluate(() => window.calls.filter(([name]) => name === 'Diagnose').length), beforeClicks)
    await page.evaluate(() => window.resolveDiagnostic())
    await page.getByText('诊断未完成，请重试', { exact: true }).waitFor()
    assert.equal(await page.getByText('TURN 凭证获取失败', { exact: true }).count(), 0)
    await page.evaluate(() => { window.testDiagnostic.pending = false; window.testDiagnostic.fail = false })
    await page.waitForFunction(() => ![...document.querySelectorAll('button')].find(el => el.textContent === '开始诊断')?.disabled)
    await button('重试').click()
    await turnRow.getByText('不可用', { exact: true }).waitFor()
    await button('关闭通知').click()
    await nav('房间')
    await button('离开房间').click()
    await page.getByLabel('房间码').fill('009834')
    await button('加入房间').click()
    await page.getByText('009834', { exact: true }).waitFor()
    await nav('游戏端口')
    await page.getByLabel('本机端口').fill('25565')
    await page.getByLabel('目标端口').fill('25566')
    await button('添加').click()
    await page.getByRole('switch', { name: 'TCP 25565 隧道' }).waitFor()
    const tcp = await page.evaluate(() => window.calls.filter(call => call[0] === 'AddTunnel').at(-1)[1])
    assert.deepEqual(JSON.parse(tcp), { proto: 'tcp', localPort: 25565, targetPort: 25566, peer: '' })
    await nav('网络')
    assert.equal(await button('保存设置').isDisabled(), true)
    await nav('记录')
    await button('导出联机诊断').click()
    await page.getByText('还没有联机诊断记录', { exact: true }).waitFor()
    assert.equal(await page.evaluate(() => window.calls.filter(call => call[0] === 'ExportFile').length), 0)
    await button('关闭通知').click()
    await page.evaluate(() => {
      const time = '2026-06-01T12:00:00.123+08:00'
      window.testRecords.data = {
        events: [{ time, title: '已加入房间', detail: 'PRIVATE-ROOM' }, { time, title: '联机诊断', detail: 'HTTP 403', id: 'PRIVATE-ID' }],
        logs: [{ time, title: '核心', detail: 'PRIVATE-TOKEN' }],
      }
    })
    await button('导出联机诊断').click()
    await page.waitForFunction(() => window.calls.some(call => call[0] === 'ExportFile' && call[1].startsWith('lanlink-support-')))
    const report = await page.evaluate(() => JSON.parse(window.calls.find(call => call[0] === 'ExportFile')[2]))
    assert.deepEqual(Object.keys(report).sort(), ['exportedAt', 'timeline', 'version'])
    assert(report.version && Number.isFinite(Date.parse(report.exportedAt)))
    assert.deepEqual(report.timeline, [{ time: '2026-06-01T12:00:00.123+08:00', detail: 'HTTP 403' }])
    await page.evaluate(() => { delete window.testRecords.data })
    await button('导出隧道').click()
    await page.waitForFunction(() => window.calls.some(call => call[0] === 'ExportFile' && call[1].includes('tunnels')))
    await page.evaluate(() => { window.testRecords.pending = true; window.testRecords.fail = true })
    await button('日志').click()
    await page.getByRole('status', { name: '正在读取记录' }).waitFor()
    await page.evaluate(() => window.resolveRecords())
    await page.getByText('读取记录失败，请重试', { exact: true }).waitFor()
    await page.evaluate(() => { window.testRecords.pending = false; window.testRecords.fail = false })
    await button('重试').click()
    await page.getByText('暂无数据', { exact: true }).waitFor()
    await button('导出日志').click()
    await page.waitForFunction(() => window.calls.some(call => call[0] === 'ExportFile' && call[1].includes('logs')))
    await button('关闭通知').click()
    await nav('房间')
    await button('离开房间').click()
    await nav('网络')
    await button('保存设置').click()
    await page.waitForFunction(() => window.calls.some(call => call[0] === 'Action' && call[1] === 'settings'))
    const finalCalls = await page.evaluate(() => window.calls)
    assert(finalCalls.some(call => call[0] === 'Diagnose'))
    assert(finalCalls.some(call => call[0] === 'Leave'))
    assert(finalCalls.some(call => call[0] === 'JoinRoom' && call[1] === '009834'))
    assert.deepEqual(errors, [])
    console.log('Passed: real bridge methods, UDP tunnel lifecycle, policy and discovery locks, diagnostics and export.')
  } finally { await browser.close() }
}
main().catch(error => { console.error(error); process.exitCode = 1 })
