const BASE32_ALPHABET = 'ABCDEFGHIJKLMNOPQRSTUVWXYZ234567'
const TOTP_PERIOD_SECONDS = 30

export interface TotpCode {
  code: string
  period: number
  remaining_seconds: number
  expires_at: number
}

export interface ParsedLoginCredentialLine {
  email: string
  password: string
  totpSecret: string
  twofaUrl: string
}

function rotl(value: number, bits: number): number {
  return ((value << bits) | (value >>> (32 - bits))) >>> 0
}

function sha1(message: Uint8Array): Uint8Array {
  const bitLen = message.length * 8
  const paddedLen = Math.ceil((message.length + 9) / 64) * 64
  const padded = new Uint8Array(paddedLen)
  padded.set(message)
  padded[message.length] = 0x80

  const view = new DataView(padded.buffer)
  const highBits = Math.floor(bitLen / 0x100000000)
  const lowBits = bitLen >>> 0
  view.setUint32(paddedLen - 8, highBits, false)
  view.setUint32(paddedLen - 4, lowBits, false)

  let h0 = 0x67452301
  let h1 = 0xefcdab89
  let h2 = 0x98badcfe
  let h3 = 0x10325476
  let h4 = 0xc3d2e1f0

  const w = new Uint32Array(80)
  for (let offset = 0; offset < paddedLen; offset += 64) {
    for (let i = 0; i < 16; i += 1) {
      w[i] = view.getUint32(offset + i * 4, false)
    }
    for (let i = 16; i < 80; i += 1) {
      w[i] = rotl(w[i - 3]! ^ w[i - 8]! ^ w[i - 14]! ^ w[i - 16]!, 1)
    }

    let a = h0
    let b = h1
    let c = h2
    let d = h3
    let e = h4

    for (let i = 0; i < 80; i += 1) {
      let f = 0
      let k = 0
      if (i < 20) {
        f = (b & c) | (~b & d)
        k = 0x5a827999
      } else if (i < 40) {
        f = b ^ c ^ d
        k = 0x6ed9eba1
      } else if (i < 60) {
        f = (b & c) | (b & d) | (c & d)
        k = 0x8f1bbcdc
      } else {
        f = b ^ c ^ d
        k = 0xca62c1d6
      }
      const temp = (rotl(a, 5) + f + e + k + w[i]!) >>> 0
      e = d
      d = c
      c = rotl(b, 30)
      b = a
      a = temp
    }

    h0 = (h0 + a) >>> 0
    h1 = (h1 + b) >>> 0
    h2 = (h2 + c) >>> 0
    h3 = (h3 + d) >>> 0
    h4 = (h4 + e) >>> 0
  }

  const out = new Uint8Array(20)
  const outView = new DataView(out.buffer)
  outView.setUint32(0, h0, false)
  outView.setUint32(4, h1, false)
  outView.setUint32(8, h2, false)
  outView.setUint32(12, h3, false)
  outView.setUint32(16, h4, false)
  return out
}

function hmacSha1(key: Uint8Array, message: Uint8Array): Uint8Array {
  const blockSize = 64
  const normalizedKey = new Uint8Array(blockSize)
  if (key.length > blockSize) {
    normalizedKey.set(sha1(key))
  } else {
    normalizedKey.set(key)
  }

  const ipad = new Uint8Array(blockSize + message.length)
  const opad = new Uint8Array(blockSize + 20)
  for (let i = 0; i < blockSize; i += 1) {
    const keyByte = normalizedKey[i] ?? 0
    ipad[i] = keyByte ^ 0x36
    opad[i] = keyByte ^ 0x5c
  }
  ipad.set(message, blockSize)
  const inner = sha1(ipad)
  opad.set(inner, blockSize)
  return sha1(opad)
}

export function normalizeTotpSecret(raw: string): string {
  let text = raw.trim()
  if (!text) {
    throw new Error('2FA 密钥为空')
  }
  if (text.toLowerCase().startsWith('otpauth://')) {
    let parsed: URL
    try {
      parsed = new URL(text)
    } catch {
      throw new Error('otpauth 链接格式无效')
    }
    if (parsed.protocol.toLowerCase() !== 'otpauth:') {
      throw new Error('otpauth 链接格式无效')
    }
    text = (parsed.searchParams.get('secret') || '').trim()
    if (!text) {
      throw new Error('otpauth 链接缺少 secret 参数')
    }
  }
  const clean = text.replace(/[\s-]+/g, '').toUpperCase().replace(/=+$/, '')
  if (!clean) {
    throw new Error('2FA 密钥为空')
  }
  if (!/^[A-Z2-7]+$/.test(clean)) {
    throw new Error('2FA 密钥不是有效的 Base32 格式')
  }
  return clean
}

function decodeBase32(normalized: string): Uint8Array {
  let bits = 0
  let value = 0
  const bytes: number[] = []
  for (let i = 0; i < normalized.length; i += 1) {
    const ch = normalized.charAt(i)
    const idx = BASE32_ALPHABET.indexOf(ch)
    if (idx === -1) {
      throw new Error('2FA 密钥不是有效的 Base32 格式')
    }
    value = (value << 5) | idx
    bits += 5
    if (bits >= 8) {
      bits -= 8
      bytes.push((value >>> bits) & 0xff)
    }
  }
  if (bytes.length === 0) {
    throw new Error('2FA 密钥无效')
  }
  return new Uint8Array(bytes)
}

export function generateTotp(rawSecret: string, nowMs = Date.now()): TotpCode {
  const normalized = normalizeTotpSecret(rawSecret)
  const key = decodeBase32(normalized)
  const unixSec = Math.floor(nowMs / 1000)
  const step = Math.floor(unixSec / TOTP_PERIOD_SECONDS)

  const counter = new Uint8Array(8)
  const counterView = new DataView(counter.buffer)
  counterView.setUint32(0, Math.floor(step / 0x100000000), false)
  counterView.setUint32(4, step >>> 0, false)

  const digest = hmacSha1(key, counter)
  const offset = (digest[digest.length - 1] ?? 0) & 0x0f
  const binary =
    (((digest[offset] ?? 0) & 0x7f) << 24) |
    (((digest[offset + 1] ?? 0) & 0xff) << 16) |
    (((digest[offset + 2] ?? 0) & 0xff) << 8) |
    ((digest[offset + 3] ?? 0) & 0xff)
  const code = String(binary % 1_000_000).padStart(6, '0')
  const remaining = TOTP_PERIOD_SECONDS - (((unixSec % TOTP_PERIOD_SECONDS) + TOTP_PERIOD_SECONDS) % TOTP_PERIOD_SECONDS)

  return {
    code,
    period: TOTP_PERIOD_SECONDS,
    remaining_seconds: remaining,
    expires_at: (step + 1) * TOTP_PERIOD_SECONDS * 1000,
  }
}

export function normalizeTwoFaUrl(raw: string): string {
  const text = raw.trim()
  if (!text) return ''
  if (text.length > 2048) {
    throw new Error('在线 2FA 网址过长')
  }
  for (let i = 0; i < text.length; i += 1) {
    const code = text.charCodeAt(i)
    if (code < 0x20 || code === 0x7f) {
      throw new Error('在线 2FA 网址包含无效字符')
    }
  }
  let parsed: URL
  try {
    parsed = new URL(text)
  } catch {
    throw new Error('在线 2FA 网址必须以 http:// 或 https:// 开头')
  }
  if (!parsed.host || (parsed.protocol !== 'http:' && parsed.protocol !== 'https:')) {
    throw new Error('在线 2FA 网址必须以 http:// 或 https:// 开头')
  }
  return text
}

export function parseLoginCredentialLine(raw: string): ParsedLoginCredentialLine {
  const line = raw.replace(/\r?\n/g, '').trim()
  if (!line) {
    throw new Error('凭据行为空')
  }
  const parts = line.split('----')
  if (parts.length < 2 || parts.length > 3) {
    throw new Error('格式应为 账号----密码 或 账号----密码----2FA')
  }
  const email = (parts[0] ?? '').trim()
  const password = parts[1] ?? ''
  if (!email) {
    throw new Error('账号邮箱不能为空')
  }
  if (!password) {
    throw new Error('密码不能为空')
  }
  let totpSecret = ''
  let twofaUrl = ''
  const rawThird = (parts[2] ?? '').trim()
  if (parts.length === 3 && rawThird) {
    const lower = rawThird.toLowerCase()
    if (lower.startsWith('http://') || lower.startsWith('https://')) {
      twofaUrl = normalizeTwoFaUrl(rawThird)
    } else {
      totpSecret = normalizeTotpSecret(rawThird)
    }
  }
  return { email, password, totpSecret, twofaUrl }
}
