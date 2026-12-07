const assert = require('node:assert/strict')
const path = require('node:path')
const fs = require('node:fs/promises')
const { chromium } = require(process.env.LANLINK_PLAYWRIGHT_MODULE || 'playwright')

async function main() {
  const out = path.resolve(__dirname, '.output')
  await fs.mkdir(out, { recursive: true })
  const browser = await chromium.launch({ channel: 'msedge', args: ['--disable-extensions'] })
  try {
    const context = await browser.newContext({ viewport: { width: 1180, height: 760 }, colorScheme: 'light', permissions: ['clipboard-read', 'clipboard-write'] })
    const page = await context.newPage()
    page.setDefaultTimeout(7000)
    const errors = []
    page.on('pageerror', error => errors.push(error.message))
    const networkCalls = []
    const cdp = await context.newCDPSession(page)
    await cdp.send('Network.enable')
    const appInitiated = initiator => {
      for (let stack = initiator?.stack; stack; stack = stack.parent) {
        if (stack.callFrames.some(frame => /\/src\/|\/assets\/index-/.test(frame.url))) return true
      }
      return false
    }
    cdp.on('Network.requestWillBeSent', event => {
      if (['Fetch', 'XHR'].includes(event.type) && appInitiated(event.initiator)) networkCalls.push(event.request.url)
    })
    cdp.on('Network.webSocketCreated', event => {
      if (appInitiated(event.initiator)) networkCalls.push(event.url)
    })
    const nav = label => page.getByRole('navigation').getByRole('button', { name: label, exact: true }).click()
    const button = label => page.getByRole('button', { name: label, exact: true })
    const statusCard = page.locator('.status-card')
    const statuses = ['未连接', '信令中', '打洞中', '已连接', '重连中', '失败']
    async function setStatus(status) {
      await nav('工具')
      await button(status).click()
      await statusCard.getByText(status, { exact: true }).waitFor()
    }

    await page.clock.install()
    await page.goto(process.env.LANLINK_SMOKE_URL || 'http://127.0.0.1:5175/')
    await page.getByText('Mock 演示', { exact: true }).waitFor()
    await nav('工具')
    await button('自动循环').click()
    for (const [status, seconds] of statuses.slice(1).map((name, index) => [name, [14, 4, 4, 22, 5][index]])) {
      await page.clock.runFor(seconds * 1000)
      await statusCard.getByText(status, { exact: true }).waitFor()
    }
    await page.clock.runFor(8_000)
    await statusCard.getByText('未连接', { exact: true }).waitFor()
    for (const status of statuses) await setStatus(status)
    await page.getByRole('alert').getByText('连接失败', { exact: true }).waitFor()
    await button('查看详情').click()
    await page.getByRole('dialog').getByText('等待对等连接超时', { exact: false }).waitFor()
    await page.keyboard.press('Escape')
    await button('关闭通知').click()

    await setStatus('未连接')
    await button('开始联机').click()
    await page.getByRole('dialog').getByLabel('房间码').fill('009834')
    await button('加入房间').click()
    await statusCard.getByText('已连接', { exact: true }).waitFor({ timeout: 10000 })
    await button('复制房间码').click()
    assert.equal(await page.evaluate(() => navigator.clipboard.readText()), '009834')
    await nav('房间')
    await button('复制邀请').click()
    assert.match(await page.evaluate(() => navigator.clipboard.readText()), /009834/)
    await nav('游戏端口')
    await page.getByLabel('协议').selectOption('udp')
    await page.getByLabel('本机端口').fill('27770')
    await page.getByLabel('目标端口').fill('27771')
    await button('添加').click()
    const tunnel = page.getByRole('switch', { name: 'UDP 27770 隧道' })
    assert.equal(await tunnel.getAttribute('aria-checked'), 'true')
    await tunnel.click()
    await page.getByRole('switch', { name: 'UDP 27770 隧道', checked: false }).waitFor()
    await button('删除 UDP 27770 隧道').click()
    await tunnel.waitFor({ state: 'hidden' })
    const discovery = page.getByRole('switch', { name: '公告转发' })
    await discovery.click()
    await page.getByText('请让房主', { exact: false }).waitFor({ state: 'hidden' })
    await discovery.click()
    await page.getByText('山谷生存', { exact: false }).waitFor()

    await nav('网络')
    assert.equal(await page.getByRole('switch', { name: '虚拟局域网' }).isDisabled(), true)
    await button('仅中继').click()
    await button('保存设置').click()
    await page.getByText('设置已保存', { exact: true }).waitFor()
    await button('测试已保存的设置').click()
    await page.getByText('端口受限锥形', { exact: true }).waitFor()
    await nav('记录')
    for (const tab of ['隧道', '事件', '日志']) {
      await button(tab).click()
      const [download] = await Promise.all([page.waitForEvent('download'), button(`导出${tab}`).click()])
      const content = JSON.parse(await fs.readFile(await download.path(), 'utf8'))
      assert(content.length > 0, `${tab} export was empty`)
    }

    await setStatus('已连接')
    await button('隧道').click()
    await page.clock.runFor(3_000)
    for (const scheme of ['light', 'dark']) {
      await page.emulateMedia({ colorScheme: scheme, reducedMotion: 'reduce' })
      for (const [width, height] of [[1180, 760], [1000, 690], [999, 690], [980, 640]]) {
        await page.setViewportSize({ width, height })
        const info = await page.evaluate(() => ({
          sidebar: parseFloat(getComputedStyle(document.querySelector('.app-shell')).gridTemplateColumns),
          overflow: document.querySelector('main').scrollWidth > document.querySelector('main').clientWidth + 1,
          columns: getComputedStyle(document.querySelector('.dashboard-grid')).gridTemplateColumns.split(' ').length,
          color: getComputedStyle(document.body).backgroundColor,
        }))
        assert.equal(info.sidebar, width < 1080 ? 68 : 190)
        assert.equal(info.overflow, false, `dashboard overflow at ${width} ${scheme}`)
        const [discoveryCard, vlanCard] = await page.locator('.dashboard-switches > .card').evaluateAll(cards => cards.map(card => ({
          top: card.offsetTop, left: card.offsetLeft, right: card.offsetLeft + card.offsetWidth,
          fits: card.scrollWidth <= card.clientWidth + 1,
        })))
        assert.equal(discoveryCard.top, vlanCard.top, `switch cards stacked at ${width} ${scheme}`)
        assert.ok(discoveryCard.right < vlanCard.left && discoveryCard.fits && vlanCard.fits, `switch cards overflow at ${width} ${scheme}`)
        assert.equal(info.columns, 12)
        assert.equal(info.color, scheme === 'light' ? 'rgb(233, 239, 251)' : 'rgb(14, 21, 36)')
        if (width === 1180 || width === 980) await page.screenshot({ path: path.join(out, `dashboard-${scheme}-${width}.png`) })
      }
    }
    await page.setViewportSize({ width: 1180, height: 760 })
    await button('折叠侧栏').click()
    assert.equal(await page.locator('.app-shell').evaluate(element => parseFloat(getComputedStyle(element).gridTemplateColumns)), 68)
    await button('展开侧栏').click()
    await button('停止联机').click()
    await statusCard.getByText('未连接', { exact: true }).waitFor()
    await page.getByRole('switch', { name: '虚拟局域网' }).click()
    await button('继续启用').click()
    await page.getByRole('switch', { name: '虚拟局域网', checked: true }).waitFor()
    await setStatus('已连接')
    await button('复制 Lumi 的虚拟 IP').click()
    assert.equal(await page.evaluate(() => navigator.clipboard.readText()), '10.77.0.2')
    await nav('网络')
    await page.getByRole('switch', { name: '过滤局域网噪音' }).click()
    await page.getByRole('switch', { name: '过滤局域网噪音', checked: false }).waitFor()
    await nav('工具')
    await button('诊断虚拟网卡').click()
    await page.getByText('10.77.0.2 · 24 ms · 丢包 0.0%').waitFor()
    assert.deepEqual(errors, [])
    assert.deepEqual(networkCalls, [])
    console.log('Passed: 6 states, join/stop, clipboard, discovery, UDP switch, settings, diagnosis, 3 exports, 8 theme/size combinations and no application requests.')
  } finally {
    await browser.close()
  }
}

main().catch(error => { console.error(error); process.exitCode = 1 })



