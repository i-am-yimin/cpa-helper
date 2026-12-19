import { expect, test, type Page } from '@playwright/test'
import { setTime } from './helpers/date-time'

test.use({ timezoneId: 'America/Los_Angeles' })

const users = Array.from({ length: 55 }, (_, index) => ({
  user_id: index + 1, username: `user-${index + 1}`, label: `用户 ${index + 1}`,
}))
const items = users.map((user, index) => ({
  ...user, cost_usd: index === 54 ? 0 : 100 - index, records: index === 54 ? 0 : 1000,
  failed_records: 0, total_tokens: index === 54 ? 0 : 1200000, unpriced_records: index === 0 ? 1 : 0,
}))

async function mockAPI(page: Page, admin = true, language = 'zh') {
  await page.addInitScript(lang => localStorage.setItem('cpa-helper-language', lang), language)
  await page.route(url => url.pathname.startsWith('/api/'), async route => {
    const url = new URL(route.request().url())
    if (url.pathname === '/api/auth/me') return route.fulfill({ json: {
      id: 1, username: 'admin', nickname: 'Admin', email: '', avatar: '', created_at: '2026-10-01T00:00:00+08:00',
      is_admin: admin, cas_bound: false, oidc_bound: false, can_change_password: true,
      must_change_password: false, can_view_account_status: false, can_view_usage_history: true,
    } })
    if (url.pathname === '/api/branding') return route.fulfill({ json: {
      brand_name_zh: 'AI Gateway', brand_name_en: 'AI Gateway', brand_subtitle_zh: '边缘 AI 平台', brand_subtitle_en: 'Edge AI Platform',
    } })
    if (url.pathname === '/api/usage/options') return route.fulfill({ json: {
      users: [], api_key_descriptions: [], providers: ['openai'], models: ['gpt-model'], sources: [], endpoints: ['/v1/responses'],
    } })
    if (url.pathname === '/api/usage/billing') {
      const selected = url.searchParams.get('user_id')
      const filtered = selected ? items.filter(item => String(item.user_id) === selected) : items
      return route.fulfill({ json: {
        start: url.searchParams.get('start'), end: url.searchParams.get('end'), items: filtered, users,
        active_users: filtered.filter(item => item.records > 0).length,
        summary: {
          cost_usd: filtered.reduce((sum, item) => sum + item.cost_usd, 0), records: filtered.reduce((sum, item) => sum + item.records, 0),
          total_tokens: filtered.reduce((sum, item) => sum + item.total_tokens, 0), failed_records: 0,
          unpriced_records: filtered.reduce((sum, item) => sum + item.unpriced_records, 0),
        },
      } })
    }
    return route.fulfill({ status: 200, json: {} })
  })
}

test('billing shows all users with pagination, zero costs, filters, ranges and detail links', async ({ page }) => {
  await mockAPI(page)
  await page.goto('/admin/billing')
  await expect(page.getByRole('heading', { name: '费用核算', exact: true })).toBeVisible({ timeout: 15000 })
  await expect(page.locator('[data-billing-row]')).toHaveCount(50)
  await expect(page.getByText('存在未定价用量', { exact: true })).toBeVisible()
  await expect(page.locator('[data-billing-row]').first()).toContainText('$100.00')
  await expect(page.locator('[data-billing-row]').first()).toContainText('1.2M')
  await page.getByRole('button', { name: '下一页', exact: true }).click()
  await expect(page.locator('[data-billing-row]')).toHaveCount(5)
  await expect(page.locator('[data-billing-row]').last()).toContainText('$0.00')
  await page.getByRole('combobox', { name: '用户昵称', exact: true }).click()
  await page.getByPlaceholder('搜索用户昵称').fill('user-55')
  await page.getByRole('option', { name: '用户 55 (user-55)', exact: true }).click()
  await expect(page.locator('[data-billing-row]')).toHaveCount(1)
  await expect(page).toHaveURL(/user_id=55/)
  await page.getByRole('combobox', { name: '用户昵称', exact: true }).click()
  await page.getByRole('option', { name: '清除筛选', exact: true }).click()
  await expect(page.locator('[data-billing-row]')).toHaveCount(50)
  for (const [name, key] of [['昨日', 'yesterday'], ['近 24 小时', 'last24h'], ['近 3 日', 'last3d'], ['近 7 日', 'last7d'], ['近 30 日', 'last30d'], ['今日', 'today']]) {
    const request = page.waitForRequest(req => new URL(req.url()).pathname === '/api/usage/billing')
    await page.getByRole('tab', { name, exact: true }).click()
    const params = new URL((await request).url()).searchParams
    const start = params.get('start')!
    const end = params.get('end')!
    if (key === 'yesterday' || key === 'today') {
      expect(start).toContain('T00:00:00')
      expect(end).toContain('T00:00:00')
    } else {
      const days = { last24h: 1, last3d: 3, last7d: 7, last30d: 30 }[key]!
      expect(new Date(end).getTime() - new Date(start).getTime()).toBe(days * 86400000)
    }
    await expect(page).toHaveURL(new RegExp(`quick_range=${key}`))
    await expect(page.locator('.billing-page')).toHaveAttribute('aria-busy', 'false')
  }
  await page.locator('[data-slot="date-time-range-trigger"]').click()
  await setTime(page.getByRole('group', { name: '开始时间', exact: true }), '00:15')
  await page.getByRole('button', { name: '应用', exact: true }).click()
  await expect(page).not.toHaveURL(/quick_range/)
  await expect(page.locator('[data-slot="date-time-range-trigger"]')).toContainText('00:15')
  await page.getByRole('combobox', { name: '模型', exact: true }).click()
  await page.getByRole('option', { name: 'gpt-model', exact: true }).click()
  await expect(page).toHaveURL(/model=gpt-model/)
  await expect(page.locator('.billing-page')).toHaveAttribute('aria-busy', 'false')
  await page.screenshot({ path: 'test-results/billing-desktop.png', fullPage: true })
  await page.locator('[data-billing-row]').first().getByRole('button', { name: '明细', exact: true }).click()
  await expect(page).toHaveURL(/\/admin\/records\?/)
  const detail = new URL(page.url())
  expect(detail.searchParams.get('user_id')).toBe('1')
  expect(detail.searchParams.get('model')).toBe('gpt-model')
  expect(detail.searchParams.get('start')).toContain('00:15:00')
})

test('billing has English labels and an empty state', async ({ page }) => {
  await mockAPI(page, true, 'en')
  await page.route('**/api/usage/billing**', route => route.fulfill({ json: {
    items: [], users: [], active_users: 0, start: '', end: '',
    summary: { cost_usd: 0, records: 0, total_tokens: 0, failed_records: 0, unpriced_records: 0 },
  } }))
  await page.goto('/admin/billing')
  await expect(page.getByRole('heading', { name: 'Cost Accounting', exact: true })).toBeVisible()
  await expect(page.getByText('No matching users', { exact: true })).toBeVisible()
  await expect(page.getByRole('tab', { name: 'Last 30 days', exact: true })).toBeVisible()
})

test('billing uses skeletons, rejects stale responses and surfaces load failure', async ({ page }) => {
  await mockAPI(page)
  let release!: () => void
  const gate = new Promise<void>(resolve => { release = resolve })
  let held = true
  await page.route('**/api/usage/billing**', async route => {
    if (held) { held = false; await gate }
    await route.fallback()
  })
  await page.goto('/admin/billing')
  await expect(page.locator('.billing-page [data-slot="skeleton"]').first()).toBeVisible()
  await expect(page.getByRole('button', { name: '导出', exact: true })).toBeDisabled()
  await page.getByRole('tab', { name: '昨日', exact: true }).click()
  await expect(page.locator('[data-billing-row]')).toHaveCount(50)
  release()
  await expect(page.getByRole('tab', { name: '昨日', exact: true })).toHaveAttribute('data-state', 'active')
  await page.route('**/api/usage/billing**', route => route.fulfill({ status: 503, json: { detail: { message: '暂时不可用' } } }))
  await page.getByRole('button', { name: '刷新', exact: true }).click()
  await expect(page.getByText('加载失败', { exact: true })).toBeVisible()
  await expect(page.getByRole('button', { name: '导出', exact: true })).toBeDisabled()
  await expect(page.locator('[data-billing-row]')).toHaveCount(0)
})

test('billing is responsive and regular users cannot navigate to it', async ({ page }) => {
  await mockAPI(page)
  await page.setViewportSize({ width: 390, height: 844 })
  await page.goto('/admin/billing')
  await expect(page.locator('[data-billing-row]')).toHaveCount(50)
  expect(await page.evaluate(() => document.documentElement.scrollWidth)).toBeLessThanOrEqual(390)
  await page.screenshot({ path: 'test-results/billing-mobile.png', fullPage: true })
  await page.unrouteAll()
  await mockAPI(page, false)
  await page.goto('/admin/billing')
  await expect(page).toHaveURL(/\/account\/usage/)
  await expect(page.getByRole('button', { name: '费用核算', exact: true })).toHaveCount(0)
})

test('sidebar and export retain compatible billing filters', async ({ page }) => {
  await mockAPI(page)
  const shared = { quick_range: 'last7d', provider: 'openai', model: 'gpt-model', source_key: 'src', failed: 'true' }
  const query = new URLSearchParams({ ...shared, api_key_description: 'private', page: '4' })
  const loaded = page.waitForRequest(req => new URL(req.url()).pathname === '/api/usage/billing')
  await page.goto('/admin/billing?' + query)
  const initial = new URL((await loaded).url()).searchParams
  await expect(page.getByText('54 / 55', { exact: true })).toBeVisible({ timeout: 15000 })
  const exportRequest = page.waitForRequest(req => new URL(req.url()).pathname === '/api/usage/billing/export')
  await page.getByRole('button', { name: '导出', exact: true }).click()
  const exported = new URL((await exportRequest).url()).searchParams
  initial.forEach((value, key) => expect(exported.get(key)).toBe(value))
  expect(initial.get('source_key')).toBe('src')
  await page.getByText('请求明细', { exact: true }).first().click()
  await expect(page).toHaveURL(/admin\/records/, { timeout: 15000 })
  const params = new URL(page.url()).searchParams
  for (const [key, value] of Object.entries(shared)) expect(params.get(key)).toBe(value)
  expect(params.has('page')).toBe(false)
  expect(params.has('api_key_description')).toBe(false)
})

test('currency preference survives reload and a missing quote restores USD', async ({ page }) => {
  await mockAPI(page)
  let available = true
  await page.route('**/api/exchange-rate', route => route.fulfill({ json: available
    ? { usd_cny: 7.2, published_at: '2026-12-18T10:00:00+08:00', fetched_at: '2026-12-18T10:01:00+08:00' }
    : { usd_cny: null } }))
  await page.goto('/admin/billing')
  const first = page.locator('[data-billing-row]').first()
  await expect(first).toContainText('$100.00', { timeout: 15000 })
  await page.getByTestId('currency-toggle').click()
  await expect(first).toContainText('¥720.00')
  await expect(page.getByText(/发布时间 2026-12-18/).first()).toBeVisible()
  await page.reload()
  await expect(first).toContainText('¥720.00', { timeout: 15000 })
  available = false
  await page.reload()
  await expect(first).toContainText('$100.00', { timeout: 15000 })
  await expect(page.getByTestId('currency-toggle')).toHaveAttribute('aria-disabled', 'true')
})

test('performance is opt-in, respects the selected model and recovers from a failed refresh', async ({ page }) => {
  await mockAPI(page)
  const summary = { start: '2026-12-15T10:00:00+08:00', end: '2026-12-15T12:00:00+08:00', total_records: 4 }
  await page.route('**/api/usage/overview**', route => route.fulfill({ json: { summary, trends: [], today_trends: [] } }))
  const observabilityBucket = {
    latency: {
      times: [Date.parse('2026-12-15T10:00:00+08:00'), Date.parse('2026-12-15T11:00:00+08:00')],
      sample_counts: [2, 2],
      p50: [1000, 1500],
      p95: [2000, 3000],
      p99: [2500, 3500],
      average: [1250, 1750],
    },
    throughput: [
      {
        timestamp_ms: Date.parse('2026-12-15T10:00:00+08:00'), output_tokens: 300, decode_duration_ms: 3000,
        output_samples: 2, average_tokens: 300, average_duration_ms: 4000, average_samples: 2,
        visible_tokens: 280, visible_duration_ms: 4000, visible_samples: 2,
      },
      {
        timestamp_ms: Date.parse('2026-12-15T11:00:00+08:00'), output_tokens: 200, decode_duration_ms: 2000,
        output_samples: 2, average_tokens: 220, average_duration_ms: 3200, average_samples: 2,
        visible_tokens: 200, visible_duration_ms: 3200, visible_samples: 2,
      },
    ],
    cache: [
      {
        timestamp_ms: Date.parse('2026-12-15T10:00:00+08:00'), requests: 2, cached_requests: 1,
        input_tokens: 1000, cache_read_tokens: 200, cache_write_tokens: 100, cache_rate: 0.2,
      },
      {
        timestamp_ms: Date.parse('2026-12-15T11:00:00+08:00'), requests: 2, cached_requests: 2,
        input_tokens: 800, cache_read_tokens: 240, cache_write_tokens: 80, cache_rate: 0.3,
      },
    ],
  }

  const observability = {
    start: summary.start,
    end: summary.end,
    timings: {
      latency: { p50: 1250, p90: 2000, p95: 2500, p99: 3000, average: 1750, sample_count: 4 },
      ttft: { p50: 300, p90: 500, p95: 600, p99: 700, average: 400, sample_count: 3 },
      ttfa: { p50: 500, p90: 700, p95: 800, p99: 900, average: 600, sample_count: 3 },
      first_content: { p50: 300, p90: 500, p95: 600, p99: 700, average: 400, sample_count: 3 },
    },
    histogram: { edges_ms: [0, 100, 250, 500, 1000, 2500, 5000, 10000], counts: [0, 0, 0, 1, 2, 1, 0, 0], sample_count: 4 },
    cache: {
      requests: 22, cached_requests: 10, cache_hit_request_ratio: 0.4545,
      input_tokens: 1800, cache_read_tokens: 440, cache_write_tokens: 180, cache_read_rate: 0.2444,
    },
    request_size: {
      edges: [0, 65536, 262144, 524288, 786432, 1048576, 2097152],
      requests: [2, 1, 1, 0, 1, 0, 0], failures: [0, 0, 0, 0, 1, 0, 0],
      websocket_requests: [0, 0, 1, 0, 1, 0, 0], websocket_failures: [0, 0, 0, 0, 1, 0, 0],
      sample_count: 5, unmeasured: 1,
    },
    hour: observabilityBucket,
    day: observabilityBucket,
  }
  const calls: URL[] = []
  await page.route('**/api/usage/observability**', route => {
    calls.push(new URL(route.request().url()))
    if (calls.length === 2) return route.fulfill({ status: 503, json: { detail: 'temporarily unavailable' } })
    return route.fulfill({ json: calls.length === 1 ? observability : { cache: { requests: 0 } } })
  })
  await page.goto('/admin/usage?model=gpt-model&provider=openai')
  const open = page.getByRole('button', { name: '性能分析', exact: true })
  await expect(open).toBeVisible({ timeout: 20000 })
  expect(calls).toHaveLength(0)
  await open.click()
  const panel = page.getByTestId('usage-observability')
  await expect(panel.getByText('TTFA', { exact: true })).toBeVisible({ timeout: 15000 })
  expect(calls).toHaveLength(1)
  expect(calls[0]?.searchParams.get('model')).toBe('gpt-model')
  expect(calls[0]?.searchParams.get('provider')).toBe('openai')
  await page.setViewportSize({ width: 390, height: 844 })
  await expect.poll(() => panel.evaluate(el => el.scrollWidth - el.clientWidth)).toBeLessThanOrEqual(2)
  await page.getByRole('button', { name: '刷新分析' }).click()
  await panel.getByRole('button', { name: '重试' }).click()
  await expect(panel.getByText('暂无数据', { exact: true })).toBeVisible()
  await page.getByRole('button', { name: '收起性能分析' }).click()
  await expect(panel).toHaveCount(0)
})

test('historical cost preview is read-only, filtered, and distinguishes missing costs from zero', async ({ page }) => {
  await mockAPI(page)
  const methods: string[] = []
  await page.route('**/api/usage/billing/preview**', route => {
    const url = new URL(route.request().url())
    methods.push(route.request().method())
    expect(url.searchParams.get('model')).toBe('gpt-model')
    expect(url.searchParams.get('user_id')).toBe('1')
    return route.fulfill({ json: url.searchParams.get('after') === '0' ? {
      next: 500, records: 500, items: [
        { user: 'user-1', model: 'gpt-model', count: 499, tier: 'fast', unpriced: false, original_usd: 2, base_usd: 2, multiplier: 1.5, estimate_usd: 3, delta_usd: 1 },
        { user: 'user-1', model: 'gpt-model', count: 1, unpriced: true, reason: 'incomplete', original_usd: null, base_usd: null, multiplier: null, estimate_usd: null, delta_usd: null },
      ],
    } : { next: 0, records: 1, items: [{ user: 'user-1', model: 'gpt-model', count: 1, unpriced: true, original_usd: null, base_usd: 2, multiplier: 0, estimate_usd: 0, delta_usd: null }] } })
  })
  await page.goto('/admin/billing?user_id=1&model=gpt-model')
  await page.getByRole('button', { name: '费用预览', exact: true }).click()
  const dialog = page.getByRole('dialog', { name: '历史费用预览' })
  await expect(dialog.getByText('计量资料不足')).toBeVisible()
  await expect(dialog.getByText('$3.00', { exact: true })).toBeVisible()
  await expect(dialog.getByText('×1.5')).toBeVisible()
  await expect(dialog.getByRole('button', { name: /补扣|退款|确认调整|执行/ })).toHaveCount(0)
  await page.setViewportSize({ width: 390, height: 844 })
  await dialog.getByRole('button', { name: '下一批' }).click()
  await expect(dialog.getByText('$0.00', { exact: true })).toBeVisible()
  await expect(dialog.getByRole('button', { name: '下一批' })).toBeDisabled()
  await dialog.getByRole('button', { name: '上一批' }).click()
  await expect(dialog.getByText('计量资料不足')).toBeVisible()
  expect(methods).toEqual(['GET', 'GET', 'GET'])
})
