import { expect, test, type Page } from '@playwright/test'
import type { CodexQuotaPolicy } from '../../src/shared/types/api'

// All accounts and traffic in these captures are synthetic test fixtures.
async function fixture(page: Page) {
  await page.addInitScript(() => {
    localStorage.setItem('cpa-helper-language', 'zh')
    localStorage.setItem('cpa-helper-theme', 'light')
  })
  const now = new Date().toISOString()
  const reset = new Date(Date.now() + 3 * 3600000).toISOString()
  const usage = { records: 18, total_tokens: 152000, estimated_cost_usd: 0.42, unpriced_records: 0, reset_at: reset, stale: false }
  const accounts: Array<Record<string, unknown>> = [
    { name: 'codex-team.json', email: 'codex-team@example.test', provider: 'codex', account_type: 'plus', priority: 4, disabled: false, primary_used_percent: 24, secondary_used_percent: 50, primary_window_usage: usage },
    { name: 'antigravity-team.json', email: 'antigravity-team@example.test', provider: 'antigravity', priority: 0, disabled: false },
  ]
  let upstreamItems = [{ name: 'Team gateway', 'base-url': 'https://gateway.example.test/v1', 'api-key': 'test-only-key', priority: 8, disabled: false, custom_setting: 'preserved', _cpa_v8: { group: 0, key: 0 } }]
  const groups = [
    { id: 'gemini', label: 'Gemini Models', priority: 5, effective_priority: 5, degraded: false, model_patterns: ['gemini-*'], buckets: [{ id: 'g5h', window: '5h', remaining_percent: 82, reset_at: reset, usage }] },
    { id: 'claude-gpt', label: 'Claude and GPT models', priority: 8, effective_priority: -1, degraded: true, model_patterns: ['claude-*', 'gpt-*'], buckets: [{ id: 'c5h', window: '5h', remaining_percent: 0, reset_at: reset, usage }] },
  ]
  let savedGroup: Record<string, unknown> | undefined
  let savedUpstream: Record<string, unknown> | undefined
  let upstreamReads = 0
  await page.route('**/api/**', async route => {
    const path = new URL(route.request().url()).pathname
    if (!path.startsWith('/api/')) return route.continue()
    let data: unknown = {}
    if (path === '/api/auth/me') data = { id: 1, username: 'admin', nickname: 'Admin', email: '', avatar: '', is_admin: true, must_change_password: false, created_at: now, cas_bound: false, can_change_password: true, can_view_account_status: true, can_view_usage_history: true }
    else if (path === '/api/upstreams/group-scheduler') {
      if (route.request().method() === 'PUT') {
        savedGroup = route.request().postDataJSON()
        const group = groups.find(group => group.id === savedGroup?.group_id)!
        group.priority = Number(savedGroup?.priority)
        group.model_patterns = savedGroup?.model_patterns as string[]
        data = { groups, checked_at: now, stale: false }
      } else data = { active: false, phase: 'ready', loaded: true, last_pick_at: '0001-01-01T00:00:00Z' }
    } else if (path === '/api/upstreams') { upstreamReads++; data = { sections: { 'openai-compatibility': upstreamItems }, api_version: 8, revision: '"revision-1"' } }
    else if (path === '/api/upstreams/usage') data = {
      revision: '"revision-1"', start: now, end: now, partial: false,
      sections: { 'openai-compatibility': [{ records: 2, failed_records: 1, input_tokens: 100, output_tokens: 50, cached_tokens: 0, reasoning_tokens: 0, total_tokens: 150, base_cost_usd: 0.25, unpriced_records: 0, ambiguous: false, trends: [], models: [] }] },
      unattributed: { records: 1, failed_records: 0, input_tokens: 10, output_tokens: 5, cached_tokens: 0, reasoning_tokens: 0, total_tokens: 15, base_cost_usd: 0.05, unpriced_records: 0, ambiguous: false, trends: [], models: [] },
    }
    else if (path === '/api/upstreams/openai-compatibility') {
      savedUpstream = route.request().postDataJSON()
      upstreamItems = savedUpstream?.items as typeof upstreamItems
    } else if (path === '/api/codex-keeper/accounts') data = { items: accounts, priority_rules: [{ account_type: 'plus', priority: 4 }], degraded: false }
    else if (path.endsWith('/antigravity-team.json/quota')) data = { groups, checked_at: now, attempted_at: now, stale: false }
    else if (path === '/api/codex-keeper/status') data = { logs: [], stats: {}, running_modes: [], running: false }
    await route.fulfill({ json: data })
  })
  return { accounts, groups, getSavedGroup: () => savedGroup, getSavedUpstream: () => savedUpstream, getUpstreamReads: () => upstreamReads }
}

test('unified upstreams edit API priorities with revision and independent Antigravity group rules', async ({ page }) => {
  const state = await fixture(page)
  const errors: string[] = []
  page.on('pageerror', error => errors.push(error.message))
  await page.goto('/admin/upstreams')
  await expect(page.getByRole('heading', { name: '上游与凭证', exact: true })).toBeVisible()
  const allRows = page.locator('[data-upstream-row]')
  await expect(allRows).toHaveCount(3)
  await expect(allRows.first()).toContainText('Team gateway')
  const api = page.locator('[data-upstream-row="openai-compatibility:0"]')
  await api.getByRole('spinbutton').fill('21')
  await api.getByRole('button', { name: '保存', exact: true }).click()
  await expect.poll(() => state.getSavedUpstream()).toMatchObject({ api_version: 8, revision: '"revision-1"', items: [{ priority: 21, custom_setting: 'preserved', _cpa_v8: { group: 0, key: 0 } }] })
  const ag = page.locator('[data-upstream-row="oauth:antigravity-team.json"]')
  await ag.getByRole('button', { name: '设置分组优先级' }).click()
  await expect(page.getByText('当前生效').last()).toContainText('-1')
  await page.getByRole('spinbutton', { name: 'Claude and GPT models 分组优先级', exact: true }).fill('12')
  await page.locator('.group-policy').filter({ hasText: 'Claude and GPT models' }).getByRole('button', { name: '保存分组' }).click()
  await expect.poll(() => state.getSavedGroup()).toMatchObject({ group_id: 'claude-gpt', priority: 12, model_patterns: ['claude-*', 'gpt-*'] })
  expect(state.groups[0]!.priority).toBe(5)
  await expect(page.locator('[data-antigravity-quota]')).toContainText('152K')
  await page.getByRole('button', { name: '查看 antigravity-team@example.test 详情' }).click()
  await page.screenshot({ path: '../.impeccable/review/upstream-hub-desktop.png', fullPage: true })
  await ag.getByRole('button', { name: '设置分组优先级' }).click()
  await page.locator('.group-rules-header').scrollIntoViewIfNeeded()
  await page.screenshot({ path: '../.impeccable/review/upstream-hub-groups.png', fullPage: true })
  await page.locator('[data-antigravity-quota]').scrollIntoViewIfNeeded()
  await page.screenshot({ path: '../.impeccable/review/upstream-hub-window-usage.png', fullPage: true })
  expect(errors).toEqual([])
})

test('native API toggles preserve exclusions and show distinct credential identities', async ({ page }) => {
  await fixture(page)
  let items: Array<Record<string, unknown>> = [
    { 'base-url': 'https://same.example.test/v1', 'auth-index': 'key-a', 'api-key': 'synthetic-secret-aaaa', 'excluded-models': ['*', 'gpt-blocked'], priority: 4 },
    { 'base-url': 'https://same.example.test/v1', 'auth-index': 'key-b', 'api-key': 'synthetic-secret-bbbb', 'excluded-models': ['gpt-other'], priority: 4 },
    { 'base-url': 'https://same.example.test/v1', 'auth-index': 'key-c', 'api-key': 'synthetic-secret-cccc', 'excluded-models': ['*'], priority: 4 },
  ]
  let saved: Array<Record<string, unknown>> | undefined
  await page.route('**/api/upstreams', route => route.fulfill({ json: { sections: { 'codex-api-key': items }, api_version: 8, revision: '"native-revision"' } }))
  await page.route('**/api/upstreams/codex-api-key', async route => { saved = route.request().postDataJSON().items; items = saved!; await route.fulfill({ json: {} }) })
  await page.goto('/admin/upstreams')
  const first = page.locator('[data-upstream-row="codex-api-key:0"]')
  const second = page.locator('[data-upstream-row="codex-api-key:1"]')
  await expect(first).toContainText('#key-a')
  await expect(second).toContainText('#key-b')
  await expect(page.locator('.hub-list')).not.toContainText('synthetic-secret')
  await expect(first.getByRole('switch')).not.toBeChecked()
  await expect(second.getByRole('switch')).toBeChecked()
  await first.getByRole('switch').click()
  await expect.poll(() => saved?.[0]?.['excluded-models']).toEqual(['gpt-blocked'])
  expect(saved?.[1]?.['excluded-models']).toEqual(['gpt-other'])
  await expect(first.getByRole('switch')).toBeChecked()
  await first.getByRole('switch').click()
  await expect.poll(() => saved?.[0]?.['excluded-models']).toEqual(['*', 'gpt-blocked'])
  const third = page.locator('[data-upstream-row="codex-api-key:2"]')
  await expect(third.getByRole('switch')).not.toBeChecked()
  await third.getByRole('switch').click()
  await expect.poll(() => saved?.[2]?.['excluded-models']).toBeUndefined()
  await expect(third.getByRole('switch')).toBeChecked()
})

test('API upstream details load retained usage and call out unattributed records', async ({ page }) => {
  await fixture(page)
  await page.goto('/admin/upstreams')
  const api = page.locator('[data-upstream-row="openai-compatibility:0"]')
  await api.getByRole('button', { name: /查看 .* 详情/ }).click()
  await page.getByRole('button', { name: '查看上游用量', exact: true }).click()
  const detail = page.locator('[data-upstream-usage-detail]')
  await expect(detail).toContainText('有未归属用量')
  await expect(detail).toContainText('2')
  await expect(detail).toContainText('0.25')
})

test('idle plugin stays loaded and manual Codex resume cannot bypass active quota rules', async ({ page }) => {
  const state = await fixture(page)
  const policy: CodexQuotaPolicy = { mode: 'custom', five_hour_remaining: 10, week_remaining: null, paused: true, reason: '5 小时剩余额度 8% ≤ 下限 10%', manual_disabled: false, credential_blocked: false, sync_state: 'paused', paused_at: new Date().toISOString(), version: 1 }
  const codex = state.accounts[0]!
  Object.assign(codex, { quota_policy: policy, disabled: true, priority: -1 })
  let savedRule: unknown, resumeCalls = 0
  await page.route('**/api/codex-keeper/accounts/codex-team.json/quota-policy', async route => {
    savedRule = route.request().postDataJSON()
    Object.assign(policy, savedRule)
    await route.fulfill({ json: policy })
  })
  await page.route('**/api/codex-keeper/accounts/codex-team.json/resume', async route => {
    resumeCalls++
    if (policy.mode !== 'off') return route.fulfill({ status: 409, json: { detail: { code: 'conflict', message: '仍保持暂停：5 小时剩余额度 8% ≤ 下限 10%' } } })
    codex.priority = route.request().postDataJSON().priority
    codex.disabled = false
    policy.paused = false
    policy.manual_priority = Number(codex.priority)
    policy.sync_state = 'synced'
    await route.fulfill({ json: { status: 'resumed' } })
  })
  await page.goto('/admin/upstreams')
  await expect(page.getByText('分组插件已加载', { exact: true }).first()).toBeVisible()
  await expect(page.getByText('待插件接入', { exact: true })).toHaveCount(0)
  const row = page.locator('[data-upstream-row="oauth:codex-team.json"]')
  await expect(row).toContainText('额度触发暂停')
  await row.getByRole('spinbutton').fill('0')
  await row.getByRole('button', { name: '保存并恢复路由', exact: true }).click()
  await expect(page.getByText('仍保持暂停：5 小时剩余额度 8% ≤ 下限 10%', { exact: true })).toBeVisible()
  expect(codex.disabled).toBe(true)
  await page.getByRole('button', { name: '放弃更改', exact: true }).click()
  await row.getByRole('button', { name: '设置额度暂停规则' }).click()
  const editor = page.getByRole('region', { name: 'Codex 低额度暂停规则' })
  await expect(editor).toContainText('CPA 已确认停止路由')
  await expect(editor).toContainText('自动恢复原优先级与路由')
  await editor.evaluate(el => { const scroll = el.closest('.content-scroll'); if (scroll) scroll.scrollTop += el.getBoundingClientRect().top - scroll.getBoundingClientRect().top - 24 })
  await page.screenshot({ path: '../.impeccable/review/boardui-codex-pause.png', fullPage: true })
  await editor.getByRole('combobox', { name: '额度规则模式' }).click()
  await page.getByRole('option', { name: '关闭规则', exact: true }).click()
  await expect(page.getByText('当前有未保存更改，自动刷新已暂停。')).toBeVisible()
  await editor.getByRole('button', { name: '保存暂停规则', exact: true }).click()
  await expect.poll(() => savedRule).toMatchObject({ mode: 'off' })
  expect(codex.disabled).toBe(true)
  await expect(page.getByText('当前有未保存更改，自动刷新已暂停。')).toHaveCount(0)
  await row.getByRole('spinbutton').fill('0')
  await row.getByRole('button', { name: '保存并恢复路由', exact: true }).click()
  await expect(row.getByRole('switch')).toBeChecked()
  await expect(row).toContainText('手动优先级 0')
  expect(resumeCalls).toBe(2)
  await page.setViewportSize({ width: 390, height: 844 })
  await expect(editor).toBeVisible()
  await editor.evaluate(el => { const scroll = el.closest('.content-scroll'); if (scroll) scroll.scrollTop += el.getBoundingClientRect().top - scroll.getBoundingClientRect().top - 24 })
  expect(await page.locator('.content-scroll').evaluate(el => el.scrollWidth <= el.clientWidth)).toBe(true)
  await page.screenshot({ path: '../.impeccable/review/boardui-codex-mobile.png', fullPage: true })
})

test('quota pause shows current remaining quota and refreshes after automatic recovery', async ({ page }) => {
  await page.clock.install()
  const state = await fixture(page)
  const policy: CodexQuotaPolicy = { mode: 'custom', five_hour_remaining: 10, week_remaining: 5, paused: true, reason: '5 小时剩余额度 0% ≤ 下限 10%', manual_disabled: false, credential_blocked: false, sync_state: 'paused', version: 1 }
  const codex = state.accounts[0]!
  Object.assign(codex, { quota_policy: policy, disabled: true, priority: -1, primary_used_percent: 4, secondary_used_percent: 82 })
  await page.goto('/admin/upstreams')
  const row = page.locator('[data-upstream-row="oauth:codex-team.json"]')
  await expect(row).toContainText('96%')
  await expect(row).toContainText('额度恢复后自动恢复原优先级')
  await expect(row.getByRole('switch')).not.toBeChecked()
  Object.assign(codex, { disabled: false, priority: 4, latest_action: '额度恢复：已恢复优先级 4 并启用路由' })
  Object.assign(policy, { paused: false, reason: '', sync_state: 'synced' })
  await page.clock.fastForward(61_000)
  await expect(row.getByRole('switch')).toBeChecked()
  await expect(row.getByRole('spinbutton')).toHaveValue('4')
  await expect(row).toContainText('96%')
  await expect(row).not.toContainText('额度触发暂停')
  await expect(row).not.toContainText('0% ≤')
})

test('an inline draft blocks reloading and switching editors until saved or discarded', async ({ page }) => {
  await page.clock.install()
  const state = await fixture(page)
  await page.goto('/admin/upstreams')
  const api = page.locator('[data-upstream-row="openai-compatibility:0"]')
  await api.getByRole('spinbutton').fill('21')
  await expect(page.getByRole('button', { name: '刷新总览', exact: true })).toBeDisabled()
  await expect(page.locator('[data-upstream-row="oauth:codex-team.json"]').getByRole('spinbutton')).toBeDisabled()
  const reads = state.getUpstreamReads()
  await page.clock.fastForward(61_000)
  expect(state.getUpstreamReads()).toBe(reads)
  await page.getByRole('tab', { name: 'API 接入配置', exact: true }).click()
  await expect(page.getByRole('tab', { name: '全部上游', exact: true })).toHaveAttribute('data-state', 'active')
  await page.getByRole('button', { name: '放弃更改', exact: true }).click()
  await expect.poll(() => state.getUpstreamReads()).toBeGreaterThan(reads)
  await expect(api.getByRole('spinbutton')).toHaveValue('8')
})

test('unified upstreams fit mobile and dark mode, retain filtering and old route', async ({ page }) => {
  await fixture(page)
  await page.setViewportSize({ width: 390, height: 844 })
  await page.goto('/admin/upstreams')
  await expect(page.locator('[data-upstream-row]')).toHaveCount(3)
  expect(await page.evaluate(() => document.documentElement.scrollWidth <= innerWidth)).toBe(true)
  await expect(page.locator('.hub-table tbody')).toHaveCSS('display', 'block')
  expect(await page.locator('.content-scroll').evaluate(el => el.scrollWidth <= el.clientWidth)).toBe(true)
  await page.screenshot({ path: '../.impeccable/review/upstream-hub-mobile.png', fullPage: true })
  await page.setViewportSize({ width: 768, height: 1000 })
  await expect(page.locator('.hub-table tbody')).toHaveCSS('display', 'block')
  expect(await page.locator('.content-scroll').evaluate(el => el.scrollWidth <= el.clientWidth)).toBe(true)
  await page.screenshot({ path: '../.impeccable/review/upstream-hub-tablet.png', fullPage: true })
  await page.getByRole('textbox', { name: '搜索上游' }).fill('antigravity')
  await expect(page.locator('[data-upstream-row]')).toHaveCount(1)
  await page.setViewportSize({ width: 1440, height: 1000 })
  await page.evaluate(() => document.documentElement.classList.add('dark'))
  await page.evaluate(async () => {
    await new Promise<void>(resolve => requestAnimationFrame(() => requestAnimationFrame(() => resolve())))
    await Promise.all(document.getAnimations().filter(animation => Number.isFinite(animation.effect?.getComputedTiming().iterations ?? 0)).map(animation => animation.finished.catch(() => {})))
  })
  await page.screenshot({ path: '../.impeccable/review/upstream-hub-dark.png', fullPage: true })
  await page.goto('/admin/credential-mgmt')
  await expect(page).toHaveURL(/\/admin\/upstreams\?tab=credentials$/)
  await expect(page.getByRole('button', { name: 'OAuth 登录', exact: true })).toBeVisible()
})

test('status filters combine with search, preserve zero and retain rows after partial refresh', async ({ page }) => {
  const state = await fixture(page)
  Object.assign(state.accounts[0]!, {
    disabled: true, primary_window_seconds: 604800, primary_used_percent: 100, secondary_window_seconds: 18000, secondary_used_percent: null,
    quota_policy: { paused: true, manual_disabled: true, sync_error: 'test-only synchronization failure' },
  })
  await page.goto('/admin/upstreams')
  const rows = page.locator('[data-upstream-row]')
  await expect(rows).toHaveCount(3)
  await page.locator('[data-status="paused"]').click()
  await expect(rows).toHaveCount(1)
  await expect(rows.first()).toContainText('人工禁用')
  await expect(rows.first()).toContainText('同步失败')
  await expect(rows.locator('.hub-windows > div').first()).toContainText('本周0%')
  await expect(rows.locator('.hub-windows > div').last()).toContainText('5 小时—')
  await page.getByRole('textbox', { name: '搜索上游' }).fill('missing')
  await expect(rows).toHaveCount(0)
  await page.getByRole('button', { name: '清除筛选' }).click()
  await expect(rows).toHaveCount(3)
  await page.route('**/api/upstreams', route => route.fulfill({ status: 503, json: {} }))
  await page.getByRole('button', { name: '刷新总览' }).click()
  await expect(page.getByRole('alert')).toContainText('列表不完整')
  await expect(rows).toHaveCount(3)
})

test('a partial first load does not report missing status counts as zero', async ({ page }) => {
  await fixture(page)
  await page.route('**/api/codex-keeper/accounts', route => route.fulfill({ status: 503, json: {} }))
  await page.goto('/admin/upstreams')
  await expect(page.getByRole('alert')).toContainText('列表不完整')
  await expect(page.locator('[data-upstream-row]')).toHaveCount(1)
  await expect(page.locator('[data-status="error"] strong')).toHaveText('—')
  await page.unroute('**/api/codex-keeper/accounts')
  await page.getByRole('button', { name: '重试', exact: true }).click()
  await expect(page.locator('[data-status="all"] strong')).toHaveText('3')
})

test('provider tabs stay on one row and reveal keyboard selection on mobile', async ({ page }) => {
  await fixture(page)
  await page.setViewportSize({ width: 360, height: 800 })
  await page.goto('/admin/upstreams?tab=configuration')
  const strip = page.locator('.provider-tabs')
  const tabs = strip.getByRole('tab')
  await tabs.first().focus()
  await tabs.first().press('End')
  await expect(tabs.last()).toBeFocused()
  await expect(tabs.last()).toHaveAttribute('aria-selected', 'true')
  await expect.poll(() => strip.evaluate(el => el.scrollLeft)).toBeGreaterThan(0)
  const first = await tabs.first().boundingBox(), last = await tabs.last().boundingBox()
  expect(last!.y).toBeCloseTo(first!.y, 0)
  expect(last!.x + last!.width).toBeLessThanOrEqual(360)
})

test('global pause rules validate windows and retain enabled thresholds after save and reload', async ({ page }) => {
  await fixture(page)
  let saved = { mode: 'off', five_hour_remaining: null, week_remaining: null }
  await page.route('**/api/codex-keeper/quota-policy', async route => {
    if (route.request().method() === 'PUT') saved = route.request().postDataJSON()
    // Legacy responses contained only the effective rule, not the configured fields.
    await route.fulfill({ json: { effective_rule: saved, version: 3 } })
  })
  await page.route('**/api/codex-keeper/settings', route => route.fulfill({ json: { priority_rules: [], next_run_times: [] } }))
  await page.goto('/admin/upstreams?tab=rules')
  const editor = page.getByRole('region', { name: 'Codex 低额度暂停规则' })
  const mode = editor.getByRole('combobox')
  const save = editor.getByRole('button', { name: '保存暂停规则' })
  const five = editor.getByRole('spinbutton', { name: '5 小时剩余额度下限' })
  const week = editor.getByRole('spinbutton', { name: '周剩余额度下限' })
  await expect(mode).toHaveText('关闭规则')
  await mode.click()
  await page.getByRole('option', { name: '启用规则' }).click()
  await expect(save).toBeDisabled()
  await expect(editor.getByRole('alert')).toContainText('请先勾选')
  await editor.getByRole('checkbox', { name: '5 小时剩余额度 ≤' }).check()
  await five.fill('101')
  await expect(save).toBeDisabled()
  await five.fill('5')
  await editor.getByRole('checkbox', { name: '周剩余额度 ≤' }).check()
  await week.fill('1')
  await save.click()
  await expect(page.getByText('当前有未保存更改，自动刷新已暂停。')).toHaveCount(0)
  expect(saved).toEqual({ mode: 'custom', five_hour_remaining: 5, week_remaining: 1 })
  await expect(mode).toHaveText('启用规则')
  await page.reload()
  await expect(mode).toHaveText('启用规则')
  await expect(five).toHaveValue('5')
  await expect(week).toHaveValue('1')
  await expect(save).toBeDisabled()
})

test('disabled sources coexist with 401 and pending windows do not show a zero cost', async ({ page }) => {
  const { accounts } = await fixture(page)
  const cases = [['manual', '人工禁用'], ['automatic', '巡检自动禁用'], ['quota', '额度暂停'], ['', '已禁用']] as const
  const items = cases.map(([source], index) => ({
    ...accounts[0], name: 'test-' + index + '.json', email: 'person-' + index + '@example.test',
    disabled: true, disabled_source: source, last_status_code: 401, primary_window_usage: null,
  }))
  await page.route('**/api/codex-keeper/accounts*', route => route.fulfill({ json: {
    items, priority_rules: [], degraded: false, window_usage_status: { pending: true, updated_at: null },
  } }))
  await page.goto('/admin/upstreams')
  await expect(page.locator('[data-window-rollup]').first()).toContainText('窗口用量正在更新', { timeout: 15000 })
  for (const [index, [, label]] of cases.entries()) {
    const row = page.locator('[data-upstream-row="oauth:test-' + index + '.json"]')
    await expect(row).toContainText(label)
    await expect(row).toContainText('401')
    await expect(row).not.toContainText('$0.00')
  }
})
