import { expect, test } from '@playwright/test'

test('Codex in-place login, per-model policy, and alert acknowledgement', async ({ page }) => {
  await page.addInitScript(() => localStorage.setItem('cpa-helper-language', 'zh'))
  const account = {
    name: 'codex.json',
    provider: 'codex',
    email: 'test@example.invalid',
    auth_index: 'test-index',
    account_type: 'plus',
    runtime_only: false,
    disabled: true,
    priority: 7,
    primary_used_percent: 25,
    secondary_used_percent: 50,
    primary_window_seconds: 18000,
    secondary_window_seconds: 604800,
  }
  const policy = {
    enabled: false,
    models: [] as string[],
    fingerprint: true,
    ability: true,
    minutes: 360,
    pass: 60,
    drop: 40,
    confidence: 75,
    cap: -2,
    version: 0,
  }
  const health = {
    name: account.name,
    state: { auth: 'required', saved: true, base: 7, incidents: {} },
    policy,
    next_due: 0,
  }
  let ack = false
  let conflict = true
  let cancelled = false
  let saved = false
  let login = false
  let callback = false
  const errors: string[] = []
  page.on('pageerror', (e) => errors.push(e.message))
  await page.route('**/api/**', async (route) => {
    const request = route.request()
    const path = new URL(request.url()).pathname
    if (!path.startsWith('/api/')) return route.continue()
    let data: unknown = {}
    if (path === '/api/auth/me')
      data = {
        id: 1,
        username: 'admin',
        nickname: 'Admin',
        email: '',
        avatar: '',
        created_at: new Date().toISOString(),
        cas_bound: false,
        can_change_password: true,
        is_admin: true,
        must_change_password: false,
        can_view_account_status: true,
        can_view_usage_history: true,
      }
    if (path === '/api/codex-keeper/accounts')
      data = { items: [account], priority_rules: [], degraded: false }
    if (path === '/api/codex-keeper/status')
      data = { running: false, daemon_running: false, running_modes: [], logs: [], stats: {} }
    if (path === '/api/codex-keeper/health')
      data = { accounts: { [account.name]: health }, unread: ack ? 0 : 1, dry_run: false, collector: true }
    if (path.endsWith('/quality-policy')) {
      if (request.method() === 'PUT') {
        if (conflict) {
          conflict = false
          policy.version += 1
          return route.fulfill({ status: 409, json: { detail: { code: 'conflict', message: '配置已变化' } } })
        }
        Object.assign(policy, request.postDataJSON())
        saved = true
      }
      data = health
    }
    if (path.endsWith('/models')) data = { models: [{ id: 'test-model' }] }
    if (path.endsWith('/reauthorize')) {
      expect(request.postDataJSON()).toEqual({ auth_index: 'test-index' })
      login = true
      data = { id: 'session', url: 'https://auth.openai.com/mock', expires_at: Date.now() + 60000 }
    }
    if (path.endsWith('/session/callback')) {
      callback = true
      data = { status: 'submitted' }
    }
    if (path.endsWith('/reauthorize/session')) {
      if (request.method() === 'DELETE') cancelled = true
      if (callback) {
        health.state.auth = ''
        health.state.saved = false
        account.disabled = false
      }
      data = { status: callback ? 'ok' : 'waiting' }
    }
    if (path === '/api/alerts')
      data = {
        events: [
          {
            id: 'demo',
            kind: 'auth',
            name: account.name,
            ref: 'sample',
            created_at: Date.now(),
            message: '模拟授权告警',
            ack_at: ack ? Date.now() : 0,
            deliveries: { inbox: 'sent' },
          },
        ],
        channels: { inbox: { kind: 'inbox', configured: true, enabled: true, events: ['auth'] } },
      }
    if (path === '/api/alerts/demo/ack') ack = true
    await route.fulfill({ json: data })
  })
  await page.goto('/admin/credential-mgmt')
  const button = (name: string) => page.getByRole('button', { name, exact: true })
  await button('待重授权').click()
  await button('发起授权').click()
  await expect(page.getByRole('link', { name: '打开官方授权页' })).toHaveAttribute(
    'href',
    'https://auth.openai.com/mock',
  )
  expect(login).toBeTruthy()
  await page.keyboard.press('Escape')
  await expect.poll(() => cancelled).toBeTruthy()
  await button('待重授权').click()
  await button('发起授权').click()
  await page.locator('#target-redirect').fill('http://localhost/?code=fake&state=mock')
  await button('提交').click()
  await expect(page.getByRole('dialog')).toBeHidden({ timeout: 9000 })
  expect(callback).toBeTruthy()
  await button('打开 test@example.invalid 的操作菜单').click()
  await page.getByRole('menuitem', { name: '模型巡检' }).click()
  await page.setViewportSize({ width: 390, height: 844 })
  await page.locator('#quality-enabled').click()
  await page.getByRole('checkbox', { name: 'test-model' }).check()
  await expect(page.getByText('预计每日调用 · 32')).toBeVisible()
  await page.getByRole('spinbutton').nth(1).fill('-4')
  await button('保存设置').click()
  await button('保留草稿继续编辑').click()
  await expect(page.getByRole('spinbutton').nth(1)).toHaveValue('-4')
  const dialog = page.getByRole('dialog')
  expect(await dialog.evaluate((el) => el.scrollWidth <= el.clientWidth + 1)).toBeTruthy()
  await page.screenshot({ path: 'test-results/codex-health-settings.png' })
  await button('保存设置').click()
  await expect.poll(() => saved).toBe(true)
  expect(policy).toMatchObject({ enabled: true, models: ['test-model'], cap: -4 })
  await page.getByRole('button', { name: /告警中心/ }).click()
  await expect(page.getByText('模拟授权告警')).toBeVisible()
  await button('确认已读').click()
  await expect(page.getByText('暂无告警')).toBeVisible()
  await button('通知渠道').click()
  await expect(page.getByRole('switch', { name: '站内' })).toBeChecked()
  expect(errors).toEqual([])
})
