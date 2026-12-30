import assert from 'node:assert/strict'
import { createRequire } from 'node:module'
import http from 'node:http'
import path from 'node:path'
import { fileURLToPath } from 'node:url'

import {
  detectBrowserExecutable,
  detectHumanChallenge,
  parseCliArgs,
  runOAuthFlow,
} from './codex-reauth-assistant.mjs'

const __filename = fileURLToPath(import.meta.url)
const __dirname = path.dirname(__filename)
const require = createRequire(import.meta.url)
const { chromium } = require(path.resolve(__dirname, '../frontend/node_modules/playwright-core'))

const executablePath = detectBrowserExecutable()

function testParseCliArgs() {
  const defaults = parseCliArgs([])
  assert.equal(defaults.baseUrl, (process.env.CPA_HELPER_URL || 'https://aigateway.nigulas.top').replace(/\/+$/, ''))
  assert.equal(defaults.allRequired, true)
  assert.equal(defaults.watch, false)
  assert.equal(defaults.interval, 15)

  const custom = parseCliArgs([
    '--base-url',
    'https://helper.example.test/',
    '--account',
    'a.json',
    '--account',
    'b@example.test',
    '--watch',
    '--interval',
    '10',
    '--timeout',
    '120',
  ])
  assert.equal(custom.baseUrl, 'https://helper.example.test')
  assert.deepEqual(custom.accounts, ['a.json', 'b@example.test'])
  assert.equal(custom.watch, true)
  assert.equal(custom.allRequired, false)
  assert.equal(custom.interval, 10)
  assert.equal(custom.timeout, 120)

  assert.throws(() => parseCliArgs(['--interval', '2']))
  assert.throws(() => parseCliArgs(['--headless']))
  console.log('ok: parseCliArgs')
}

function startMockOAuthServer() {
  const state = {
    submittedEmail: '',
    submittedPassword: '',
    submittedCode: '',
    consentClicked: false,
    challengeClicks: 0,
  }

  const server = http.createServer((req, res) => {
    const reqUrl = new URL(req.url, 'http://127.0.0.1')
    const pathname = reqUrl.pathname

    const readBody = () =>
      new Promise((resolve) => {
        let raw = ''
        req.on('data', (chunk) => {
          raw += chunk
        })
        req.on('end', () => resolve(new URLSearchParams(raw)))
      })

    if (pathname === '/oauth/authorize' && req.method === 'GET') {
      const oauthState = reqUrl.searchParams.get('state') || ''
      res.writeHead(200, { 'Content-Type': 'text/html; charset=utf-8' })
      res.end(`<!doctype html><html><body>
        <h1>Sign in</h1>
        <form method="POST" action="/oauth/email?state=${encodeURIComponent(oauthState)}">
          <input type="email" name="email" autocomplete="email" />
          <button type="submit">Continue</button>
        </form>
      </body></html>`)
      return
    }

    if (pathname === '/oauth/email' && req.method === 'POST') {
      const oauthState = reqUrl.searchParams.get('state') || ''
      readBody().then((form) => {
        state.submittedEmail = form.get('email') || ''
        res.writeHead(200, { 'Content-Type': 'text/html; charset=utf-8' })
        res.end(`<!doctype html><html><body>
          <h1>Enter password</h1>
          <form method="POST" action="/oauth/password?state=${encodeURIComponent(oauthState)}">
            <input type="password" name="password" />
            <button type="submit">Continue</button>
          </form>
        </body></html>`)
      })
      return
    }

    if (pathname === '/oauth/password' && req.method === 'POST') {
      const oauthState = reqUrl.searchParams.get('state') || ''
      readBody().then((form) => {
        state.submittedPassword = form.get('password') || ''
        res.writeHead(200, { 'Content-Type': 'text/html; charset=utf-8' })
        res.end(`<!doctype html><html><body>
          <h1>Authenticator app</h1>
          <p>Enter the 6-digit code from your authenticator app.</p>
          <form method="POST" action="/oauth/totp?state=${encodeURIComponent(oauthState)}">
            <input type="text" name="code" autocomplete="one-time-code" inputmode="numeric" />
            <button type="submit">Verify</button>
          </form>
        </body></html>`)
      })
      return
    }

    if (pathname === '/oauth/totp' && req.method === 'POST') {
      const oauthState = reqUrl.searchParams.get('state') || ''
      readBody().then((form) => {
        state.submittedCode = form.get('code') || ''
        res.writeHead(200, { 'Content-Type': 'text/html; charset=utf-8' })
        res.end(`<!doctype html><html><body>
          <h1>Authorize Codex</h1>
          <form method="POST" action="/oauth/consent?state=${encodeURIComponent(oauthState)}">
            <button type="submit">Allow</button>
          </form>
        </body></html>`)
      })
      return
    }

    if (pathname === '/oauth/consent' && req.method === 'POST') {
      const oauthState = reqUrl.searchParams.get('state') || ''
      state.consentClicked = true
      res.writeHead(302, {
        Location: `http://localhost:1455/auth/callback?code=mock-oauth-code-xyz&state=${encodeURIComponent(oauthState)}`,
      })
      res.end()
      return
    }

    if (pathname === '/challenge' && req.method === 'GET') {
      res.writeHead(200, { 'Content-Type': 'text/html; charset=utf-8' })
      res.end(`<!doctype html><html><head><title>Just a moment...</title></head><body>
        <h1>Verify you are human</h1>
        <div class="cf-turnstile">
          <button type="button" onclick="fetch('/challenge-clicked',{method:'POST'})">I am human</button>
        </div>
      </body></html>`)
      return
    }

    if (pathname === '/challenge-clicked' && req.method === 'POST') {
      state.challengeClicks += 1
      res.writeHead(200).end('clicked')
      return
    }

    res.writeHead(404).end('not found')
  })

  return new Promise((resolve) => {
    server.listen(0, '127.0.0.1', () => {
      const { port } = server.address()
      resolve({ server, baseUrl: `http://127.0.0.1:${port}`, state })
    })
  })
}

async function testHappyPathAndNoSecretLeak() {
  const { server, baseUrl, state } = await startMockOAuthServer()
  try {
    const logs = []
    let submittedCallback = ''
    let deletedSession = false
    const secretPassword = 'mock-super-secret-password-987'
    const secretTotp = '654321'

    const mockRequest = {
      async get(url) {
        if (url.endsWith('/login-credential')) {
          return {
            ok: () => true,
            status: () => 200,
            text: async () =>
              JSON.stringify({
                has_totp: true,
                totp: { code: secretTotp, period: 30, remaining_seconds: 25, expires_at: Date.now() + 25000 },
              }),
          }
        }
        return {
          ok: () => true,
          status: () => 200,
          text: async () => JSON.stringify({ status: submittedCallback ? 'ok' : 'waiting' }),
        }
      },
      async post(url, opts) {
        if (url.endsWith('/callback')) {
          submittedCallback = opts.data.redirect_url
        }
        return { ok: () => true, status: () => 200, text: async () => JSON.stringify({ status: 'submitted' }) }
      },
      async delete() {
        deletedSession = true
        return { ok: () => true, status: () => 200, text: async () => JSON.stringify({ status: 'cancelled' }) }
      },
    }

    const result = await runOAuthFlow({
      chromium,
      executablePath,
      baseUrl: 'https://helper.example.test',
      account: { name: 'codex-test.json', email: 'demo@example.invalid', auth_index: 'idx-1' },
      cred: { email: 'demo@example.invalid', has_totp: true, has_password: true },
      password: secretPassword,
      session: {
        id: 'sess-1',
        url: `${baseUrl}/oauth/authorize?state=test-state-123`,
        expires_at: Date.now() + 30_000,
      },
      request: mockRequest,
      timeoutSeconds: 30,
      testHeadless: true,
      log: (line) => logs.push(String(line)),
    })

    assert.equal(result.status, 'ok')
    assert.equal(state.submittedEmail, 'demo@example.invalid')
    assert.equal(state.submittedPassword, secretPassword)
    assert.equal(state.submittedCode, secretTotp)
    assert.equal(state.consentClicked, true)
    assert.equal(deletedSession, false)
    assert.equal(
      submittedCallback,
      'http://localhost:1455/auth/callback?code=mock-oauth-code-xyz&state=test-state-123',
    )

    const joinedLogs = logs.join('\n')
    assert.equal(joinedLogs.includes(secretPassword), false, 'logs must not contain password')
    assert.equal(joinedLogs.includes(secretTotp), false, 'logs must not contain TOTP code')
    assert.equal(joinedLogs.includes('mock-oauth-code-xyz'), false, 'logs must not contain OAuth code')
    console.log('ok: happy-path OAuth flow & no secret leak')
  } finally {
    server.close()
  }
}

async function testPausesOnHumanChallenge() {
  const { server, baseUrl, state } = await startMockOAuthServer()
  let browser
  try {
    browser = await chromium.launch({ headless: true, executablePath })
    const page = await browser.newPage()
    await page.goto(`${baseUrl}/challenge`)
    const detected = await detectHumanChallenge(page)
    assert.ok(detected, 'expected human challenge to be detected')
    await browser.close()
    browser = null

    const logs = []
    let cancelled = false
    const mockRequest = {
      async get() {
        return { ok: () => true, status: () => 200, text: async () => JSON.stringify({ status: 'waiting' }) }
      },
      async post() {
        return { ok: () => true, status: () => 200, text: async () => JSON.stringify({ status: 'submitted' }) }
      },
      async delete() {
        cancelled = true
        return { ok: () => true, status: () => 200, text: async () => JSON.stringify({ status: 'cancelled' }) }
      },
    }

    await assert.rejects(() =>
      runOAuthFlow({
        chromium,
        executablePath,
        baseUrl: 'https://helper.example.test',
        account: { name: 'codex-challenge.json', email: 'c@example.invalid', auth_index: 'idx-2' },
        cred: { email: 'c@example.invalid', has_totp: false, has_password: true },
        password: 'pw',
        session: {
          id: 'sess-2',
          url: `${baseUrl}/challenge`,
          expires_at: Date.now() + 2500,
        },
        request: mockRequest,
        timeoutSeconds: 30,
        testHeadless: true,
        log: (line) => logs.push(String(line)),
      }),
    )

    assert.equal(state.challengeClicks, 0, 'assistant must NEVER click human challenge elements')
    assert.equal(cancelled, true, 'unfinished session should be cancelled on exit')
    assert.ok(logs.some((line) => line.includes('[暂停]')), 'expected pause log message')
    console.log('ok: pauses cleanly on human challenge without clicking')
  } finally {
    if (browser) await browser.close().catch(() => {})
    server.close()
  }
}

testParseCliArgs()
await testHappyPathAndNoSecretLeak()
await testPausesOnHumanChallenge()
console.log('All codex-reauth-assistant self-tests passed.')
