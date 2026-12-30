#!/usr/bin/env node
import { existsSync } from 'node:fs'
import { createRequire } from 'node:module'
import os from 'node:os'
import path from 'node:path'
import { fileURLToPath } from 'node:url'

const __filename = fileURLToPath(import.meta.url)
const __dirname = path.dirname(__filename)
const require = createRequire(import.meta.url)

function loadPlaywrightChromium() {
  const pkgPath = path.resolve(__dirname, '../frontend/node_modules/playwright-core')
  if (!existsSync(pkgPath)) {
    throw new Error(
      '未找到 frontend/node_modules/playwright-core，请先在 frontend 目录执行 npm ci。',
    )
  }
  const { chromium } = require(pkgPath)
  return chromium
}

export function detectBrowserExecutable(override) {
  if (override) return override
  const candidates = []
  if (process.platform === 'win32') {
    candidates.push(
      'C:\\Program Files\\Google\\Chrome\\Application\\chrome.exe',
      'C:\\Program Files (x86)\\Google\\Chrome\\Application\\chrome.exe',
      process.env.LOCALAPPDATA && path.join(process.env.LOCALAPPDATA, 'Google', 'Chrome', 'Application', 'chrome.exe'),
      'C:\\Program Files (x86)\\Microsoft\\Edge\\Application\\msedge.exe',
      'C:\\Program Files\\Microsoft\\Edge\\Application\\msedge.exe',
    )
  } else if (process.platform === 'darwin') {
    candidates.push(
      '/Applications/Google Chrome.app/Contents/MacOS/Google Chrome',
      '/Applications/Microsoft Edge.app/Contents/MacOS/Microsoft Edge',
    )
  } else {
    candidates.push(
      '/usr/bin/google-chrome',
      '/usr/bin/google-chrome-stable',
      '/usr/bin/chromium',
      '/usr/bin/chromium-browser',
      '/usr/bin/microsoft-edge',
    )
  }
  return candidates.find((p) => p && existsSync(p)) || undefined
}

export function parseCliArgs(argv) {
  const opts = {
    baseUrl: (process.env.CPA_HELPER_URL || 'https://aigateway.nigulas.top').replace(/\/+$/, ''),
    accounts: [],
    allRequired: false,
    watch: false,
    interval: 15,
    chrome: undefined,
    profileDir: path.join(os.homedir(), '.cpa-helper-reauth', 'admin-profile'),
    timeout: 540,
    help: false,
  }

  for (let i = 0; i < argv.length; i += 1) {
    const arg = argv[i]
    const next = () => {
      i += 1
      if (i >= argv.length) throw new Error(`参数 ${arg} 缺少取值`)
      return argv[i]
    }
    switch (arg) {
      case '-h':
      case '--help':
        opts.help = true
        break
      case '--base-url':
        opts.baseUrl = next().trim().replace(/\/+$/, '')
        break
      case '--account':
        opts.accounts.push(next().trim())
        break
      case '--all-required':
        opts.allRequired = true
        break
      case '--watch':
        opts.watch = true
        break
      case '--interval': {
        const val = Number.parseInt(next(), 10)
        if (!Number.isFinite(val) || val < 5) {
          throw new Error('--interval 必须为 >= 5 的整数秒')
        }
        opts.interval = val
        break
      }
      case '--chrome':
        opts.chrome = next().trim()
        break
      case '--profile-dir':
        opts.profileDir = path.resolve(next().trim())
        break
      case '--timeout': {
        const val = Number.parseInt(next(), 10)
        if (!Number.isFinite(val) || val < 30) {
          throw new Error('--timeout 必须为 >= 30 的整数秒')
        }
        opts.timeout = val
        break
      }
      default:
        throw new Error(`未知参数: ${arg}（使用 --help 查看用法）`)
    }
  }

  if (!opts.help && opts.accounts.length === 0 && !opts.allRequired && !opts.watch) {
    opts.allRequired = true
  }
  return opts
}

function printHelp() {
  console.log(`CPA-Helper Codex 有头浏览器重授权助手

用法:
  node scripts/codex-reauth-assistant.mjs [选项]

选项:
  --base-url <url>      Helper 地址（默认: https://aigateway.nigulas.top 或 $CPA_HELPER_URL）
  --account <名或邮箱>  指定要重授权的 Codex OAuth 凭证（可多次传入）
  --all-required        一次性处理所有状态为「待重授权」的 Codex OAuth 凭证（默认）
  --watch               持续监听并自动拉起「待重授权」凭证的重授权窗口
  --interval <秒>       --watch 轮询间隔，最小 5 秒（默认: 15）
  --chrome <路径>       指定本机 Chrome/Edge 可执行文件路径
  --profile-dir <目录>  管理员会话持久化目录（默认: ~/.cpa-helper-reauth/admin-profile）
  --timeout <秒>        单次 OAuth 授权超时时间，最小 30 秒（默认: 540）
  -h, --help            显示此帮助

说明:
  - 始终以可见（非无头）浏览器窗口运行，方便人机校验或邮箱验证码时手动接管。
  - 不会尝试绕过或破解任何 CAPTCHA / Cloudflare Turnstile / 反机器人校验。
  - 日志不会打印密码、2FA 种子、动态验证码或回调 code。`)
}

function maskEmail(raw) {
  const text = String(raw || '').trim()
  const at = text.indexOf('@')
  if (at <= 0) return text ? text.slice(0, 1) + '***' : 'unknown'
  return text.slice(0, 1) + '***' + text.slice(at)
}

function redactUrlForLog(raw) {
  try {
    const u = new URL(raw)
    return `${u.origin}${u.pathname}`
  } catch {
    return '[invalid-url]'
  }
}

function isSafeHttpUrl(raw) {
  try {
    const u = new URL(raw)
    return Boolean(u.host) && (u.protocol === 'http:' || u.protocol === 'https:')
  } catch {
    return false
  }
}

function sleep(ms) {
  return new Promise((resolve) => setTimeout(resolve, ms))
}

async function apiJson(request, method, url, body) {
  const options = { headers: { Accept: 'application/json' } }
  if (body !== undefined) {
    options.data = body
  }
  let response
  if (method === 'GET') response = await request.get(url, options)
  else if (method === 'POST') response = await request.post(url, options)
  else if (method === 'DELETE') response = await request.delete(url, options)
  else throw new Error(`Unsupported HTTP method: ${method}`)

  const text = await response.text()
  let data = null
  if (text) {
    try {
      data = JSON.parse(text)
    } catch {
      data = null
    }
  }
  if (!response.ok()) {
    const detail = data?.detail?.message || data?.message || data?.error || `HTTP ${response.status()}`
    const err = new Error(`${method} ${redactUrlForLog(url)} 失败: ${detail}`)
    err.status = response.status()
    throw err
  }
  return data
}

function accountPath(baseUrl, name) {
  return `${baseUrl}/api/codex-keeper/accounts/${encodeURIComponent(name)}`
}

export async function detectHumanChallenge(page) {
  try {
    const url = page.url().toLowerCase()
    if (url.includes('challenge-platform') || url.includes('cdn-cgi/challenge')) {
      return '人机校验页面'
    }
    const result = await page.evaluate(() => {
      const title = (document.title || '').toLowerCase()
      const text = (document.body?.innerText || '').toLowerCase()
      const hasTurnstile = Boolean(
        document.querySelector(
          '[class*="cf-turnstile"], [id*="cf-turnstile"], iframe[src*="challenges.cloudflare.com"], iframe[src*="recaptcha"], iframe[src*="hcaptcha"]',
        ),
      )
      return { title, text, hasTurnstile }
    })
    if (result.hasTurnstile) return '人机校验组件'
    const challengePhrases = [
      'verify you are human',
      'just a moment',
      'checking your browser',
      'attention required',
      '确认您是真人',
      '确认你是真人',
      '进行人机身份验证',
    ]
    if (challengePhrases.some((p) => result.title.includes(p) || result.text.includes(p))) {
      return '人机校验'
    }
    const emailOtpPhrases = [
      'check your email',
      'verification code sent to',
      'we sent a code',
      'we sent a verification code',
      '邮箱验证码',
      '已发送验证码',
    ]
    if (emailOtpPhrases.some((p) => result.text.includes(p))) {
      return '邮箱验证码'
    }
    return ''
  } catch {
    return ''
  }
}

async function firstVisible(page, selector) {
  const loc = page.locator(selector)
  const count = await loc.count()
  for (let i = 0; i < count; i += 1) {
    const candidate = loc.nth(i)
    if (await candidate.isVisible().catch(() => false)) {
      return candidate
    }
  }
  return null
}

async function clickSubmitButton(page, regex) {
  const submit = await firstVisible(page, 'button[type="submit"], input[type="submit"]')
  if (submit) {
    await submit.click()
    return true
  }
  const buttons = page.locator('button, [role="button"]')
  const count = await buttons.count()
  for (let i = 0; i < count; i += 1) {
    const btn = buttons.nth(i)
    if (!(await btn.isVisible().catch(() => false))) continue
    const label = ((await btn.innerText().catch(() => '')) || '').trim()
    if (regex.test(label)) {
      await btn.click()
      return true
    }
  }
  return false
}

function buildCallbackAckHtml() {
  return `<!doctype html>
<html lang="zh-CN">
<head><meta charset="utf-8"><title>CPA-Helper 授权回调</title></head>
<body style="font-family:system-ui,sans-serif;padding:40px;text-align:center;">
  <h2>授权回调已捕获</h2>
  <p>正在自动提交给 CPA-Helper 核验，请稍候（窗口将在核验完成后自动关闭）。</p>
</body>
</html>`
}

export async function runOAuthFlow({
  chromium,
  executablePath,
  baseUrl,
  account,
  cred,
  password,
  session,
  request,
  timeoutSeconds = 540,
  pollStatusFn,
  fetchCredFn,
  testHeadless = false,
  log = console.log,
}) {
  const label = `${account.name} (${maskEmail(account.email || cred?.email)})`
  const accBase = accountPath(baseUrl, account.name)
  const expectedState = (() => {
    try {
      return new URL(session.url).searchParams.get('state') || ''
    } catch {
      return ''
    }
  })()

  let capturedRedirectURL = ''
  let completed = false
  let browser

  try {
    browser = await chromium.launch({
      headless: Boolean(testHeadless),
      executablePath,
    })
    const context = await browser.newContext()

    const handlePotentialCallback = async (rawUrl) => {
      if (capturedRedirectURL) return false
      let parsed
      try {
        parsed = new URL(rawUrl)
      } catch {
        return false
      }
      if (parsed.protocol !== 'http:' && parsed.protocol !== 'https:') return false
      if (parsed.hostname !== 'localhost' && parsed.hostname !== '127.0.0.1') return false
      const code = parsed.searchParams.get('code')
      const state = parsed.searchParams.get('state')
      const err = parsed.searchParams.get('error')
      if (!code || !state || err) return false
      if (expectedState && state !== expectedState) return false
      capturedRedirectURL = rawUrl
      return true
    }

    await context.route(/^https?:\/\/(localhost|127\.0\.0\.1)(:\d+)?\//, async (route) => {
      const reqUrl = route.request().url()
      if (await handlePotentialCallback(reqUrl)) {
        log(`[回调] 已捕获 ${label} 的本地授权回调（${redactUrlForLog(reqUrl)}）`)
        await route.fulfill({
          status: 200,
          contentType: 'text/html; charset=utf-8',
          body: buildCallbackAckHtml(),
        })
        return
      }
      await route.continue()
    })

    const page = await context.newPage()

    // If no local TOTP seed exists but an online 2FA URL is bound, open it in a helper tab.
    if (!cred?.has_totp && cred?.twofa_url && isSafeHttpUrl(cred.twofa_url)) {
      log(`[提示] ${label} 未绑定本地 2FA 种子，已在新标签页打开在线 2FA 网站供人工查看。`)
      const helperTab = await context.newPage()
      await helperTab.goto(cred.twofa_url, { waitUntil: 'domcontentloaded' }).catch(() => {})
      await page.bringToFront()
    }

    log(`[开始] 打开授权页：${label} -> ${redactUrlForLog(session.url)}`)
    await page.goto(session.url, { waitUntil: 'domcontentloaded' })

    const deadline = Math.min(
      Date.now() + timeoutSeconds * 1000,
      session.expires_at ? Number(session.expires_at) : Date.now() + timeoutSeconds * 1000,
    )
    const email = (cred?.email || account.email || '').trim()
    let lastEmailUrl = ''
    let lastPasswordUrl = ''
    let lastConsentUrl = ''
    let lastSubmittedTotp = ''
    let pausedReason = ''
    let lastStatusCheck = 0

    const pollStatus =
      pollStatusFn || (() => apiJson(request, 'GET', `${accBase}/reauthorize/${encodeURIComponent(session.id)}`))
    const fetchCred = fetchCredFn || (() => apiJson(request, 'GET', `${accBase}/login-credential`))

    while (!capturedRedirectURL && Date.now() < deadline) {
      if (page.isClosed()) {
        throw new Error(`浏览器窗口已关闭，中止 ${label} 重授权`)
      }

      const challenge = await detectHumanChallenge(page)
      if (challenge) {
        if (pausedReason !== challenge) {
          pausedReason = challenge
          log(`[暂停] ${label} 检测到${challenge}，请在弹出浏览器窗口中手动完成，完成后脚本将自动继续…`)
        }
        await sleep(1000)
        continue
      }
      if (pausedReason) {
        log(`[继续] ${label} 验证已通过，继续自动流程…`)
        pausedReason = ''
      }

      const currentUrl = page.url()
      const passwordInput = await firstVisible(page, 'input[type="password"]')
      const otpInput = await firstVisible(
        page,
        'input[autocomplete="one-time-code"], input[name="code"], input[name="totp"], input[inputmode="numeric"]',
      )
      const emailInput = await firstVisible(
        page,
        'input[type="email"], input[name="email"], input[name="username"], input[autocomplete="email"], input[autocomplete="username"]',
      )

      if (passwordInput && password && lastPasswordUrl !== currentUrl) {
        await passwordInput.fill(password)
        lastPasswordUrl = currentUrl
        log(`[填表] 已填写 ${label} 密码`)
        const clicked = await clickSubmitButton(page, /^(continue|next|sign in|log in|submit|继续|下一步|登录|提交)$/i)
        if (!clicked) await passwordInput.press('Enter').catch(() => {})
        await sleep(1200)
        continue
      }

      if (otpInput && cred?.has_totp) {
        let fresh = await fetchCred()
        let totp = fresh?.totp
        if (totp && typeof totp.remaining_seconds === 'number' && totp.remaining_seconds <= 4) {
          await sleep((totp.remaining_seconds + 1) * 1000)
          fresh = await fetchCred()
          totp = fresh?.totp
        }
        if (totp?.code && totp.code !== lastSubmittedTotp) {
          await otpInput.fill(totp.code)
          lastSubmittedTotp = totp.code
          log(`[填表] 已填写 ${label} 本地 2FA 动态码`)
          const clicked = await clickSubmitButton(page, /^(continue|verify|next|submit|继续|验证|下一步|提交)$/i)
          if (!clicked) await otpInput.press('Enter').catch(() => {})
          await sleep(1500)
          continue
        }
      } else if (!passwordInput && !otpInput && emailInput && email && lastEmailUrl !== currentUrl) {
        await emailInput.fill(email)
        lastEmailUrl = currentUrl
        log(`[填表] 已填写 ${label} 邮箱`)
        const clicked = await clickSubmitButton(page, /^(continue|next|sign in|log in|submit|继续|下一步|登录|提交)$/i)
        if (!clicked) await emailInput.press('Enter').catch(() => {})
        await sleep(1200)
        continue
      } else if (!passwordInput && !otpInput && !emailInput && lastConsentUrl !== currentUrl) {
        const clicked = await clickSubmitButton(page, /^(continue|allow|authorize|accept|agree|继续|允许|授权|同意)$/i)
        if (clicked) {
          lastConsentUrl = currentUrl
          log(`[确认] 已点击 ${label} 授权确认按钮`)
          await sleep(1200)
          continue
        }
      }

      // Check Helper in case automatic callback succeeded server-side without hitting localhost route.
      if (Date.now() - lastStatusCheck > 5000) {
        lastStatusCheck = Date.now()
        try {
          const statusRes = await pollStatus()
          if (statusRes?.status === 'ok') {
            completed = true
            log(`[完成] ${label} 重授权已核验通过！`)
            return { status: 'ok' }
          }
          if (statusRes?.status === 'failed') {
            throw new Error(`Helper 报告授权失败：${label}`)
          }
        } catch (err) {
          if (err.message?.startsWith('Helper 报告授权失败')) throw err
        }
      }

      await sleep(1000)
    }

    if (!capturedRedirectURL) {
      throw new Error(`等待 ${label} 授权回调超时`)
    }

    log(`[提交] 正在将回调提交至 Helper 核验：${label}`)
    await apiJson(request, 'POST', `${accBase}/reauthorize/${encodeURIComponent(session.id)}/callback`, {
      redirect_url: capturedRedirectURL,
    })

    while (Date.now() < deadline) {
      const statusRes = await pollStatus()
      if (statusRes?.status === 'ok') {
        completed = true
        log(`[完成] ${label} 重授权已核验通过并恢复凭证！`)
        return { status: 'ok' }
      }
      if (statusRes?.status === 'failed') {
        throw new Error(`Helper 核验失败或账号不匹配：${label}`)
      }
      await sleep(2000)
    }

    throw new Error(`等待 Helper 核验 ${label} 超时`)
  } finally {
    if (browser) {
      await browser.close().catch(() => {})
    }
    if (!completed && session?.id && request) {
      await apiJson(request, 'DELETE', `${accBase}/reauthorize/${encodeURIComponent(session.id)}`).catch(() => {})
    }
  }
}

async function ensureAdminSession(adminContext, baseUrl) {
  const check = async () => {
    try {
      const res = await adminContext.request.get(`${baseUrl}/api/auth/me`, {
        headers: { Accept: 'application/json' },
      })
      if (!res.ok()) return false
      const me = await res.json()
      return me?.is_admin === true
    } catch {
      return false
    }
  }

  if (await check()) return

  const page = adminContext.pages()[0] || (await adminContext.newPage())
  await page.goto(`${baseUrl}/admin/credential-mgmt`, { waitUntil: 'domcontentloaded' })
  console.log(`[登录] 请在打开的浏览器窗口中登录 CPA-Helper 管理员账号（${baseUrl}），登录完成后脚本将自动继续…`)

  const deadline = Date.now() + 5 * 60 * 1000
  while (Date.now() < deadline) {
    if (await check()) {
      console.log('[登录] 已确认管理员会话，开始检查待重授权凭证。')
      return
    }
    await sleep(2000)
  }
  throw new Error('等待管理员登录超时（5 分钟）')
}

function selectTargets(accountsData, healthData, opts) {
  const items = Array.isArray(accountsData?.items) ? accountsData.items : []
  const eligible = items.filter(
    (acc) =>
      String(acc.provider || '').toLowerCase() === 'codex' &&
      !acc.runtime_only &&
      String(acc.account_type || '').toLowerCase() !== 'api_key' &&
      Boolean(acc.auth_index),
  )

  if (opts.accounts.length > 0) {
    const selected = []
    for (const selector of opts.accounts) {
      const lower = selector.toLowerCase()
      const matches = eligible.filter(
        (acc) => acc.name === selector || String(acc.email || '').toLowerCase() === lower,
      )
      if (matches.length === 0) {
        console.warn(`[跳过] 未找到匹配的 Codex OAuth 凭证: ${selector}`)
      } else if (matches.length > 1) {
        console.warn(`[跳过] ${selector} 匹配到多条凭证（${matches.map((m) => m.name).join(', ')}），请指定具体文件名`)
      } else if (!selected.some((s) => s.name === matches[0].name)) {
        selected.push(matches[0])
      }
    }
    return selected
  }

  const healthMap = healthData?.accounts || {}
  return eligible.filter((acc) => healthMap[acc.name]?.state?.auth === 'required')
}

async function processAccount({ chromium, executablePath, baseUrl, request, account, timeoutSeconds }) {
  const accBase = accountPath(baseUrl, account.name)
  const cred = await apiJson(request, 'GET', `${accBase}/login-credential`)
  let password = ''
  if (cred?.has_password && !cred?.decrypt_error) {
    const pwRes = await apiJson(request, 'POST', `${accBase}/login-credential/password`)
    password = pwRes?.password || ''
  }
  const session = await apiJson(request, 'POST', `${accBase}/reauthorize`, {
    auth_index: account.auth_index,
  })
  return runOAuthFlow({
    chromium,
    executablePath,
    baseUrl,
    account,
    cred,
    password,
    session,
    request,
    timeoutSeconds,
  })
}

async function main() {
  const opts = parseCliArgs(process.argv.slice(2))
  if (opts.help) {
    printHelp()
    return
  }

  const chromium = loadPlaywrightChromium()
  const executablePath = detectBrowserExecutable(opts.chrome)
  if (executablePath) {
    console.log(`[浏览器] 使用本机浏览器: ${executablePath}`)
  } else {
    console.log('[浏览器] 未指定 --chrome，将使用 Playwright 默认 Chromium')
  }

  const adminContext = await chromium.launchPersistentContext(opts.profileDir, {
    headless: false,
    executablePath,
  })

  let stopping = false
  const onStop = () => {
    stopping = true
    console.log('\n[停止] 正在退出并清理会话…')
  }
  process.on('SIGINT', onStop)
  process.on('SIGTERM', onStop)

  const cooldownUntil = new Map()
  const failureCooldownMs = 10 * 60 * 1000

  try {
    await ensureAdminSession(adminContext, opts.baseUrl)
    const request = adminContext.request

    do {
      const [accountsData, healthData] = await Promise.all([
        apiJson(request, 'GET', `${opts.baseUrl}/api/codex-keeper/accounts`),
        apiJson(request, 'GET', `${opts.baseUrl}/api/codex-keeper/health`),
      ])
      const targets = selectTargets(accountsData, healthData, opts)
      const now = Date.now()
      const runnable = targets.filter((acc) => (cooldownUntil.get(acc.name) || 0) <= now)

      if (runnable.length === 0) {
        if (!opts.watch) {
          console.log('[完成] 当前没有需要重新授权的 Codex OAuth 凭证。')
          break
        }
      } else {
        for (const account of runnable) {
          if (stopping) break
          try {
            await processAccount({
              chromium,
              executablePath,
              baseUrl: opts.baseUrl,
              request,
              account,
              timeoutSeconds: opts.timeout,
            })
            cooldownUntil.delete(account.name)
          } catch (err) {
            console.error(`[失败] ${account.name}: ${err.message}`)
            if (opts.watch) {
              cooldownUntil.set(account.name, Date.now() + failureCooldownMs)
              console.log(`[冷却] ${account.name} 将在 10 分钟后允许再次尝试。`)
            }
          }
        }
      }

      if (!opts.watch || stopping) break
      await sleep(opts.interval * 1000)
    } while (!stopping)
  } finally {
    process.off('SIGINT', onStop)
    process.off('SIGTERM', onStop)
    await adminContext.close().catch(() => {})
  }
}

const isDirectRun = Boolean(process.argv[1] && path.resolve(process.argv[1]) === __filename)
if (isDirectRun) {
  main().catch((err) => {
    console.error(`[错误] ${err.message}`)
    process.exitCode = 1
  })
}
