import type { ChartConfig } from '.'
import { isClient } from '@vueuse/core'
import { useId } from 'reka-ui'
import { h, render } from 'vue'

const MAX_TOOLTIP_CACHE_ENTRIES = 64
const cache = new Map<string, string>()

function serializeKey(key: Record<string, any>): string {
  return JSON.stringify(key, Object.keys(key).sort())
}

function getCached(key: string): string | undefined {
  const hit = cache.get(key)
  if (hit !== undefined) {
    // Refresh LRU order.
    cache.delete(key)
    cache.set(key, hit)
  }
  return hit
}

function setCached(key: string, value: string): void {
  if (cache.has(key)) {
    cache.delete(key)
  } else if (cache.size >= MAX_TOOLTIP_CACHE_ENTRIES) {
    const oldest = cache.keys().next().value
    if (oldest !== undefined) cache.delete(oldest)
  }
  cache.set(key, value)
}

interface Constructor<P = any> {
  __isFragment?: never
  __isTeleport?: never
  __isSuspense?: never
  new (...args: any[]): {
    $props: P
  }
}

export function componentToString<P>(config: ChartConfig, component: Constructor<P>, props?: P) {
  if (!isClient) return
  const id = useId()
  return (_data: any, x: number | Date) => {
    const data = 'data' in _data ? _data.data : _data
    const serializedKey = `${id}-${serializeKey(data)}`
    const cachedContent = getCached(serializedKey)
    if (cachedContent !== undefined) return cachedContent

    const vnode = h<unknown>(component, { ...props, payload: data, config, x })
    const div = document.createElement('div')
    try {
      render(vnode, div)
      const html = div.innerHTML
      setCached(serializedKey, html)
      return html
    } finally {
      // Unmount transient Vue subtree immediately to prevent detached reactive leaks.
      render(null, div)
    }
  }
}
