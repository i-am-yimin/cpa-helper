// Safe HTML sanitization helpers for admin-authored Markdown tutorials.
// Blocks executable elements, event handler attributes, and dangerous URI schemes
// while preserving clean typography, tables, code blocks, links, and responsive images.

const ALLOWED_TAGS = new Set([
  'a', 'abbr', 'b', 'blockquote', 'br', 'caption', 'code', 'col', 'colgroup',
  'dd', 'del', 'details', 'div', 'dl', 'dt', 'em', 'figcaption', 'figure',
  'h1', 'h2', 'h3', 'h4', 'h5', 'h6', 'hr', 'i', 'img', 'ins', 'kbd', 'li',
  'mark', 'ol', 'p', 'pre', 'q', 's', 'samp', 'small', 'span', 'strong',
  'sub', 'summary', 'sup', 'table', 'tbody', 'td', 'tfoot', 'th', 'thead',
  'tr', 'u', 'ul', 'var', 'wbr',
])

const BLOCKED_SUBTREE_TAGS = new Set([
  'script', 'style', 'iframe', 'object', 'embed', 'applet', 'form',
  'input', 'button', 'select', 'textarea', 'svg', 'math', 'template',
  'meta', 'link', 'base', 'title',
])

const GLOBAL_ALLOWED_ATTRS = new Set(['class', 'title', 'dir', 'lang', 'aria-label', 'aria-hidden'])

const TAG_ALLOWED_ATTRS: Record<string, ReadonlySet<string>> = {
  a: new Set(['href', 'target', 'rel']),
  img: new Set(['src', 'alt', 'width', 'height', 'loading', 'decoding']),
  code: new Set(['class']),
  pre: new Set(['class']),
  th: new Set(['colspan', 'rowspan', 'scope', 'align']),
  td: new Set(['colspan', 'rowspan', 'align']),
  ol: new Set(['start', 'type', 'reversed']),
  details: new Set(['open']),
}

export function isBlockedSubtreeTag(tag: string): boolean {
  return BLOCKED_SUBTREE_TAGS.has(tag.toLowerCase())
}

export function isAllowedHtmlTag(tag: string): boolean {
  return ALLOWED_TAGS.has(tag.toLowerCase())
}

export function isSafeUrl(raw: string, allowDataImage = false): boolean {
  const value = raw.trim()
  if (!value) return false
  if (value.startsWith('#') || (value.startsWith('/') && !value.startsWith('//'))) {
    return true
  }
  // Strip ASCII control chars & whitespace before protocol inspection.
  const normalized = Array.from(value)
    .filter((ch) => ch.charCodeAt(0) > 32)
    .join('')
    .toLowerCase()
  if (normalized.startsWith('https:') || normalized.startsWith('http:') || normalized.startsWith('mailto:')) {
    return true
  }
  if (allowDataImage && /^data:image\/(?:png|jpeg|jpg|gif|webp|avif);base64,/i.test(normalized)) {
    return true
  }
  return false
}

export function sanitizeElementAttrs(tag: string, element: Element): Record<string, string> {
  const lowerTag = tag.toLowerCase()
  const tagAttrs = TAG_ALLOWED_ATTRS[lowerTag]
  const safe: Record<string, string> = {}

  for (const attr of Array.from(element.attributes)) {
    const name = attr.name.toLowerCase()
    if (name.startsWith('on') || name === 'style' || name === 'srcdoc') {
      continue
    }
    if (!GLOBAL_ALLOWED_ATTRS.has(name) && !(tagAttrs && tagAttrs.has(name))) {
      continue
    }
    const value = attr.value
    if (name === 'href') {
      if (!isSafeUrl(value, false)) continue
    } else if (name === 'src') {
      if (!isSafeUrl(value, lowerTag === 'img')) continue
    } else if (name === 'target') {
      if (value !== '_blank' && value !== '_self') continue
    }
    safe[name] = value
  }

  if (lowerTag === 'a') {
    safe.target = '_blank'
    safe.rel = 'noopener noreferrer nofollow'
  }
  if (lowerTag === 'img') {
    safe.loading ??= 'lazy'
    safe.decoding ??= 'async'
  }
  return safe
}
