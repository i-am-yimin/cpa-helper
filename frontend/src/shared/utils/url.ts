/**
 * Validates and normalizes an internal redirect target path.
 * Prevents open-redirect bypasses such as `//evil.com`, `/\evil.com`, or absolute URLs.
 */
export function sanitizeRedirectPath(redirect: unknown, fallback = '/'): string {
  if (typeof redirect !== 'string') {
    return fallback
  }
  const trimmed = redirect.trim()
  if (
    !trimmed
    || trimmed.length > 2048
    || !trimmed.startsWith('/')
    || trimmed.startsWith('//')
    || trimmed.includes('\\')
    || Array.from(trimmed).some((ch) => ch.charCodeAt(0) < 32)
  ) {
    return fallback
  }
  return trimmed
}

export function buildSsoLoginPath(method: 'cas' | 'oidc', redirect: unknown): string {
  const returnTo = sanitizeRedirectPath(redirect, '/')
  return `/${method}/login?returnTo=${encodeURIComponent(returnTo)}`
}
