import { expect, test } from '@playwright/test'

// Use a disposable local service, like the quota suite. Screenshots contain synthetic data only.
const sizes = [[1920, 1080], [1440, 900], [1280, 800], [768, 1024], [390, 844], [360, 800]] as const
const routes = ['/login?skipsso=true', '/admin/upstreams', '/admin/users', '/admin/records', '/admin/pricing', '/admin/settings', '/admin/billing', '/account/usage', '/account/quota', '/account/keys', '/account/models', '/account/profile']
for (const theme of ['light', 'dark']) {
  test(`workspace layouts: ${theme}`, async ({ page, baseURL }, testInfo) => {
    test.setTimeout(240_000)
    expect(['127.0.0.1', 'localhost']).toContain(new URL(baseURL!).hostname)
    await page.addInitScript(theme => {
      localStorage.setItem('cpa-helper-language', 'zh')
      localStorage.setItem('cpa-helper-theme', theme)
    }, theme)
    await page.emulateMedia({ reducedMotion: 'reduce' })
    const errors: string[] = []
    page.on('pageerror', e => errors.push(e.message))
    for (const path of routes) {
      if (path === '/admin/upstreams') {
        const user = { username: 'admin', password: 'test-password', nickname: 'Admin' }
        await page.request.post('/api/auth/setup', { data: user })
        expect((await page.request.post('/api/auth/login', { data: user })).ok()).toBe(true)
      }
      await page.goto(path)
      await expect(page.locator(path.startsWith('/login') ? 'h1' : '[data-page-title]').first()).toBeVisible()
      await expect(page.locator('html')).toHaveClass(theme === 'dark' ? /\bdark\b/ : /^(?!.*\bdark\b).*$/)
      for (const [width, height] of sizes) {
        await page.setViewportSize({ width, height })
        await page.evaluate(async () => { await document.fonts.ready; await new Promise<void>(r => requestAnimationFrame(() => requestAnimationFrame(() => r()))) })
        const overflow = await page.evaluate(() => Math.max(...[document.documentElement, ...document.querySelectorAll('.content-scroll')].map(el => el.scrollWidth - el.clientWidth)))
        expect.soft(overflow, `${theme} ${width} ${path}`).toBeLessThanOrEqual(1)
        await page.screenshot({ path: testInfo.outputPath(`${path.split('?')[0]!.replaceAll('/', '-')}-${width}.png`), animations: 'disabled' })
      }
    }
    expect(errors).toEqual([])
  })
}
