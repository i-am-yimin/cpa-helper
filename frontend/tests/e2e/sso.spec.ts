import { createHash, generateKeyPairSync, randomUUID, sign } from 'node:crypto'
import { createServer, type Server } from 'node:http'
import { expect, test, type Page } from '@playwright/test'

async function admin(page: Page) {
  await page.addInitScript(() => localStorage.setItem('cpa-helper-language', 'zh'))
  await page.request.post('/api/auth/setup', { data: { username: 'admin', password: 'test-password', nickname: 'Admin' } })
  expect((await page.request.post('/api/auth/login', { data: { username: 'admin', password: 'test-password' } })).ok()).toBeTruthy()
}

async function provider(username: string) {
  const { privateKey, publicKey } = generateKeyPairSync('rsa', { modulusLength: 2048 })
  const codes = new Map<string, { nonce: string, challenge: string }>()
  const authorizationPrompts: string[] = []
  const pendingLogins = new Map<string, URL>()
  const sessions = new Set<string>()
  const invalidatedSessions: string[] = []
  let silentError = ''
  let origin = ''
  const server: Server = createServer(async (request, response) => {
    const url = new URL(request.url ?? '/', origin)
    const session = /(?:^|;\s*)cas_session=([^;]+)/.exec(request.headers.cookie ?? '')?.[1] ?? ''
    const json = (data: unknown) => {
      response.setHeader('Content-Type', 'application/json')
      response.end(JSON.stringify(data))
    }
    const completeAuthorization = (authorization: URL) => {
      const code = randomUUID()
      codes.set(code, { nonce: authorization.searchParams.get('nonce') ?? '', challenge: authorization.searchParams.get('code_challenge') ?? '' })
      const callback = new URL(authorization.searchParams.get('redirect_uri')!)
      callback.searchParams.set('code', code)
      callback.searchParams.set('state', authorization.searchParams.get('state')!)
      response.writeHead(302, { Location: callback.toString() }).end()
    }
    if (url.pathname === '/.well-known/openid-configuration') {
      return json({ issuer: origin, authorization_endpoint: origin + '/authorize', token_endpoint: origin + '/token',
        jwks_uri: origin + '/keys', end_session_endpoint: origin + '/logout', id_token_signing_alg_values_supported: ['RS256'] })
    }
    if (url.pathname === '/keys') return json({ keys: [{ ...publicKey.export({ format: 'jwk' }), kid: 'test', alg: 'RS256', use: 'sig' }] })
    if (url.pathname === '/authorize') {
      authorizationPrompts.push(url.searchParams.get('prompt') ?? '')
      if (url.searchParams.get('prompt') === 'none' && (silentError || !sessions.has(session))) {
        const callback = new URL(url.searchParams.get('redirect_uri')!)
        callback.searchParams.set('state', url.searchParams.get('state')!)
        callback.searchParams.set('error', silentError || 'login_required')
        response.writeHead(302, { Location: callback.toString() }).end()
        return
      }
      // Reproduce the deployed CAS compatibility case: an existing central
      // session can authorize even with prompt=login. Logout must destroy it.
      if (!sessions.has(session)) {
        const ticket = randomUUID()
        pendingLogins.set(ticket, url)
        response.setHeader('Content-Type', 'text/html; charset=utf-8')
        response.end(`<h1>CAS 登录</h1><form action="/confirm-login"><input type="hidden" name="ticket" value="${ticket}"><button>重新登录 CAS</button></form>`)
        return
      }
      return completeAuthorization(url)
    }
    if (url.pathname === '/confirm-login') {
      const ticket = url.searchParams.get('ticket') ?? ''
      const authorization = pendingLogins.get(ticket)
      pendingLogins.delete(ticket)
      if (!authorization) { response.writeHead(400).end(); return }
      const newSession = randomUUID()
      sessions.add(newSession)
      response.setHeader('Set-Cookie', `cas_session=${newSession}; Path=/; HttpOnly; SameSite=Lax`)
      return completeAuthorization(authorization)
    }
    if (url.pathname === '/token') {
      const chunks: Buffer[] = []
      for await (const chunk of request) chunks.push(Buffer.from(chunk))
      const form = new URLSearchParams(Buffer.concat(chunks).toString())
      const state = codes.get(form.get('code') ?? '')
      codes.delete(form.get('code') ?? '')
      if (!state || createHash('sha256').update(form.get('code_verifier') ?? '').digest('base64url') !== state.challenge) {
        response.writeHead(400).end()
        return
      }
      const head = Buffer.from(JSON.stringify({ alg: 'RS256', kid: 'test' })).toString('base64url')
      const payload = Buffer.from(JSON.stringify({
        iss: origin, aud: 'helper-e2e', sub: 'member-subject', preferred_username: username,
        name: 'SSO browser member', email: 'sso@example.test', picture: '',
        exp: Math.floor(Date.now() / 1000) + 300, nonce: state.nonce,
      })).toString('base64url')
      const unsigned = head + '.' + payload
      return json({ access_token: 'test-access', token_type: 'Bearer',
        id_token: unsigned + '.' + sign('RSA-SHA256', Buffer.from(unsigned), privateKey).toString('base64url') })
    }
    if (url.pathname === '/logout') {
      if (sessions.delete(session)) invalidatedSessions.push(session)
      response.setHeader('Set-Cookie', 'cas_session=; Path=/; HttpOnly; SameSite=Lax; Max-Age=0')
      const callback = new URL(url.searchParams.get('post_logout_redirect_uri')!)
      callback.searchParams.set('state', url.searchParams.get('state')!)
      response.writeHead(302, { Location: callback.toString() }).end()
      return
    }
    response.writeHead(404).end()
  })
  await new Promise<void>((resolve) => server.listen(0, '127.0.0.1', resolve))
  const address = server.address()
  if (!address || typeof address === 'string') throw new Error('No provider address')
  origin = 'http://127.0.0.1:' + address.port
  return { origin, authorizationPrompts, invalidatedSessions,
    establishSession: async (page: Page) => {
      const session = randomUUID()
      sessions.add(session)
      await page.context().addCookies([{ name: 'cas_session', value: session, url: origin, httpOnly: true, sameSite: 'Lax' }])
    },
    setSilentError: (error: string) => { silentError = error },
    close: () => new Promise<void>((resolve, reject) => server.close(error => error ? reject(error) : resolve())) }
}

test('OIDC sign-in, forced redirect, local bypass, profile and logout work in the browser', async ({ page, baseURL }) => {
  await admin(page)
  const original = await (await page.request.get('/api/settings')).json()
  const identityProvider = await provider('oidc-browser-' + Date.now())
  try {
    const settings = await page.request.put('/api/settings', { data: {
      cas_enabled: true, cas_base_url: 'https://cas.example.test/cas/app', cas_public_url: baseURL,
      sso_default_login: 'oidc', oidc_enabled: true, oidc_issuer: identityProvider.origin,
      oidc_client_id: 'helper-e2e', oidc_client_secret: 'fake-secret', oidc_public_url: baseURL,
      oidc_username_claim: 'preferred_username', oidc_auto_create_users: true,
    } })
    expect(settings.ok()).toBeTruthy()
    const settingsJSON = await settings.json()
    expect(settingsJSON.oidc_client_secret).toBeUndefined()
    expect(settingsJSON.oidc_client_secret_set).toBe(true)
    await page.goto('/admin/settings')
    await page.getByRole('tab', { name: '认证配置', exact: true }).click()
    await expect(page.getByLabel('强制登录方式')).toContainText('OIDC')
    await expect(page.getByLabel('Client Secret', { exact: true })).toHaveValue('')
    await expect(page.getByLabel('登录回调地址', { exact: true })).toHaveValue(baseURL + '/oidc/callback')
    await expect(page.getByText('默认使用 CAS 登录', { exact: true })).toHaveCount(0)
    await page.screenshot({ path: 'test-results/oidc-settings.png', fullPage: true })

    await page.context().clearCookies()
    await identityProvider.establishSession(page)
    await page.goto('/login?skipsso=true')
    await expect(page.getByLabel('账号', { exact: true })).toBeVisible()
    await expect(page.getByRole('link', { name: '使用 OIDC 登录' })).toBeVisible()
    await expect(page.getByRole('link', { name: '使用 CAS 登录' })).toBeVisible()
    await page.screenshot({ path: 'test-results/oidc-login.png', fullPage: true })

    await page.goto('/login?redirect=%2Faccount%2Fprofile')
    await expect(page).toHaveURL(/\/account\/profile$/)
    await expect(page.getByText('OIDC 已绑定', { exact: true })).toBeVisible()
    const me = await (await page.request.get('/api/auth/me')).json()
    expect(me.oidc_bound).toBe(true)
    expect(me.cas_bound).toBe(false)
    expect(me.can_change_password).toBe(false)
    expect(me.is_admin).toBe(false)
    const loginAttemptsBeforeLogout = identityProvider.authorizationPrompts.length
    // Use the actual sidebar action, including clearing client-side identity.
    await page.locator('.user-menu-button').click()
    await page.getByRole('menuitem', { name: '退出登录', exact: true }).click()
    await expect(page).toHaveURL(url => url.origin === identityProvider.origin && url.pathname === '/authorize' && url.searchParams.get('prompt') === 'login')
    await expect(page.getByRole('heading', { name: 'CAS 登录', exact: true })).toBeVisible()
    expect(identityProvider.invalidatedSessions).toHaveLength(1)
    expect((await page.context().cookies(identityProvider.origin)).some(cookie => cookie.name === 'cas_session')).toBe(false)
    expect((await page.request.get('/api/auth/me')).status()).toBe(401)
    await page.reload()
    await expect(page.getByRole('heading', { name: 'CAS 登录', exact: true })).toBeVisible()
    expect(identityProvider.authorizationPrompts.slice(loginAttemptsBeforeLogout)).toEqual(['login', 'login'])
    // Returning to the ordinary gateway entry must also respect explicit logout.
    await page.goto(baseURL + '/login')
    await expect(page.getByRole('heading', { name: 'CAS 登录', exact: true })).toBeVisible()
    expect(identityProvider.authorizationPrompts.slice(loginAttemptsBeforeLogout)).toEqual(['login', 'login', 'login'])
    // The central session was destroyed; a new login needs user interaction.
    await page.getByRole('button', { name: '重新登录 CAS', exact: true }).click()
    await expect(page).toHaveURL(url => url.pathname === '/account/usage')
    expect(identityProvider.authorizationPrompts).toHaveLength(loginAttemptsBeforeLogout + 3)
  } finally {
    await admin(page)
    expect((await page.request.put('/api/settings', { data: {
      ...original, sso_default_login: original.sso_default_login || '', oidc_enabled: false, oidc_client_secret: '',
    } })).ok()).toBeTruthy()
    await identityProvider.close()
  }
})

test('stale OIDC callbacks recover silently or show a reason before returning to login after three seconds', async ({ page, baseURL }) => {
  await admin(page)
  const original = await (await page.request.get('/api/settings')).json()
  const identityProvider = await provider('oidc-recovery-' + Date.now())
  try {
    expect((await page.request.put('/api/settings', { data: {
      sso_default_login: 'oidc', oidc_enabled: true, oidc_issuer: identityProvider.origin,
      oidc_client_id: 'helper-e2e', oidc_client_secret: 'fake-secret', oidc_public_url: baseURL,
      oidc_username_claim: 'preferred_username', oidc_auto_create_users: true,
    } })).ok()).toBeTruthy()
    await page.context().clearCookies()
    await identityProvider.establishSession(page)
    const navigations: { url: string, time: number }[] = []
    page.on('request', request => {
      if (request.isNavigationRequest()) navigations.push({ url: request.url(), time: Date.now() })
    })
    await page.goto('/oidc/callback?state=expired&code=expired-code')
    await expect(page).toHaveURL(url => url.pathname === '/account/usage')
    expect(identityProvider.authorizationPrompts).toEqual(['none'])
    expect(navigations.some(({ url }) => new URL(url).pathname === '/login')).toBe(false)
    expect((await page.request.get('/api/auth/me')).ok()).toBeTruthy()

    await page.goto('/oidc/callback?state=expired&code=expired-code')
    await expect(page).toHaveURL(url => url.pathname === '/account/usage')
    await expect(page.locator('[data-page-title]')).toBeVisible()
    expect(identityProvider.authorizationPrompts).toEqual(['none'])

    identityProvider.setSilentError('login_required')
    await page.context().clearCookies()
    const response = await page.goto('/oidc/callback?state=expired&code=expired-code')
    expect(response?.status()).toBe(401)
    const shownAt = Date.now()
    await expect(page.getByRole('alert')).toHaveText('身份服务登录会话已过期，需要重新登录')
    await expect(page.getByText('3 秒后自动跳转到登录页面')).toBeVisible()
    await expect(page.getByRole('link', { name: '立即前往登录' })).toHaveAttribute('href', '/login?skipsso=true')
    await page.screenshot({ path: 'test-results/oidc-recovery-error.png' })
    await expect(page).toHaveURL(/\/login\?skipsso=true$/, { timeout: 7000 })
    const loginNavigation = navigations.find(({ url }) => new URL(url).pathname === '/login')
    expect(loginNavigation).toBeDefined()
    expect(loginNavigation!.time - shownAt).toBeGreaterThanOrEqual(2700)
    await expect(page.getByLabel('账号', { exact: true })).toBeVisible()
    expect(identityProvider.authorizationPrompts).toEqual(['none', 'none'])

    // Expired logout callbacks must not silently sign the user back in.
    await page.goto('/oidc/logged-out?state=expired')
    await expect(page.getByRole('alert')).toHaveText('OIDC 登录状态无效或已过期，请重新登录')
    await page.getByRole('link', { name: '立即前往登录' }).click()
    await expect(page).toHaveURL(/\/login\?skipsso=true$/)
    expect(identityProvider.authorizationPrompts).toEqual(['none', 'none'])
  } finally {
    await admin(page)
    expect((await page.request.put('/api/settings', { data: {
      ...original, sso_default_login: original.sso_default_login || '', oidc_enabled: false, oidc_client_secret: '',
    } })).ok()).toBeTruthy()
    await identityProvider.close()
  }
})

test('CAS automatic redirect still works without flashing the local login form', async ({ page }) => {
  await page.route('**/api/auth/setup', route => route.fulfill({ json: {
    setup_required: false, cas_enabled: true, cas_default_login: true, oidc_enabled: true, sso_default_login: 'cas',
  } }))
  await page.route('**/cas/login?**', route => route.fulfill({ contentType: 'text/html', body: '<h1>CAS redirect target</h1>' }))
  await page.goto('/login?redirect=%2Faccount%2Fquota')
  await expect(page).toHaveURL(/\/cas\/login\?returnTo=%2Faccount%2Fquota$/)
  await expect(page.getByRole('heading', { name: 'CAS redirect target' })).toBeVisible()
  await expect(page.getByLabel('账号', { exact: true })).toHaveCount(0)
})

test('OIDC linking requires admin review and retains the original local account', async ({ page, browser, baseURL }) => {
  await admin(page)
  const original = await (await page.request.get('/api/settings')).json()
  const username = 'oidc-link-' + Date.now()
  const identityProvider = await provider(username)
  const member = await browser.newPage({ baseURL })
  try {
    const created = await page.request.post('/api/users', { data: { username, nickname: 'Local member', password: randomUUID(), is_admin: false } })
    expect(created.ok()).toBeTruthy()
    const local = await created.json()
    expect((await page.request.put('/api/settings', { data: {
      cas_enabled: false, sso_default_login: 'oidc', oidc_enabled: true, oidc_issuer: identityProvider.origin,
      oidc_client_id: 'helper-e2e', oidc_client_secret: 'fake-secret', oidc_public_url: baseURL,
      oidc_username_claim: 'preferred_username', oidc_auto_create_users: true,
    } })).ok()).toBeTruthy()
    await identityProvider.establishSession(member)
    expect((await member.goto('/oidc/login'))?.status()).toBe(409)
    const code = await member.locator('main strong').innerText()
    expect(code).toMatch(/^[A-F0-9]{16}$/)
    expect((await member.request.get('/api/auth/me')).status()).toBe(401)
    await page.goto('/admin/users')
    await page.getByRole('row').filter({ hasText: username }).getByRole('button', { name: '审核 OIDC 绑定' }).click()
    const dialog = page.getByRole('dialog')
    await expect(dialog.getByText('member-subject')).toBeVisible()
    await dialog.getByLabel('用户登录页显示的绑定码').fill(code)
    const submit = dialog.getByRole('button', { name: '确认绑定' })
    await expect(submit).toBeDisabled()
    await dialog.getByRole('checkbox').click()
    await submit.click()
    await expect(dialog).not.toBeVisible()
    await member.getByRole('link', { name: '管理员确认后重新登录' }).click()
    await expect(member).toHaveURL(url => url.pathname === '/account/usage')
    expect(await (await member.request.get('/api/auth/me')).json()).toMatchObject({ id: local.id, username, oidc_bound: true, cas_bound: false, is_admin: false })
  } finally {
    await member.close()
    await page.request.put('/api/settings', { data: {
      ...original, sso_default_login: original.sso_default_login || '', oidc_enabled: false, oidc_client_secret: '',
    } })
    await identityProvider.close()
  }
})
