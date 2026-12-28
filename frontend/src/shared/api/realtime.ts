import { readonly, ref } from 'vue'

export interface RealtimeEvent {
  topic: string
  ts: number
  payload?: unknown
}

type Listener = (event: RealtimeEvent) => void

const connected = ref(false)
const lastEventAt = ref<number | null>(null)
const listeners = new Map<string, Set<Listener>>()

let source: EventSource | null = null
let reconnectTimer: number | undefined
let reconnectDelayMs = 1500
let activeRefCount = 0

function clearReconnectTimer() {
  if (reconnectTimer !== undefined) {
    window.clearTimeout(reconnectTimer)
    reconnectTimer = undefined
  }
}

function dispatch(topic: string, raw: string) {
  let parsed: RealtimeEvent = { topic, ts: Date.now() }
  try {
    const body = JSON.parse(raw) as Partial<RealtimeEvent>
    parsed = {
      topic: body.topic || topic,
      ts: typeof body.ts === 'number' ? body.ts : Date.now(),
      payload: body.payload,
    }
  } catch {
    // Keep minimal envelope if payload is plain text
  }
  lastEventAt.value = parsed.ts
  listeners.get(topic)?.forEach((fn) => fn(parsed))
  listeners.get('*')?.forEach((fn) => fn(parsed))
}

const KNOWN_TOPICS = [
  'keeper.status',
  'keeper.accounts',
  'collector.status',
  'alerts.updated',
  'usage.updated',
  'quota.updated',
]

function openStream() {
  if (typeof window === 'undefined' || typeof EventSource === 'undefined') return
  if (source || activeRefCount <= 0 || document.hidden) return

  clearReconnectTimer()
  const es = new EventSource('/api/events', { withCredentials: true })
  source = es

  es.addEventListener('connected', () => {
    connected.value = true
    reconnectDelayMs = 1500
  })

  for (const topic of KNOWN_TOPICS) {
    es.addEventListener(topic, (ev) => {
      dispatch(topic, (ev as MessageEvent<string>).data)
    })
  }

  es.onerror = () => {
    connected.value = false
    if (source === es) {
      es.close()
      source = null
    }
    if (activeRefCount > 0 && !document.hidden) {
      clearReconnectTimer()
      const delay = reconnectDelayMs
      reconnectDelayMs = Math.min(reconnectDelayMs * 2, 30000)
      reconnectTimer = window.setTimeout(openStream, delay)
    }
  }
}

function closeStream() {
  clearReconnectTimer()
  connected.value = false
  if (source) {
    source.close()
    source = null
  }
}

function handleVisibilityChange() {
  if (document.hidden) {
    closeStream()
  } else if (activeRefCount > 0) {
    reconnectDelayMs = 1500
    openStream()
  }
}

export function retainRealtimeStream(): () => void {
  if (activeRefCount === 0 && typeof document !== 'undefined') {
    document.addEventListener('visibilitychange', handleVisibilityChange)
  }
  activeRefCount += 1
  openStream()
  return () => {
    activeRefCount = Math.max(0, activeRefCount - 1)
    if (activeRefCount === 0) {
      if (typeof document !== 'undefined') {
        document.removeEventListener('visibilitychange', handleVisibilityChange)
      }
      closeStream()
    }
  }
}

export function subscribeRealtime(topic: string, listener: Listener): () => void {
  let set = listeners.get(topic)
  if (!set) {
    set = new Set()
    listeners.set(topic, set)
  }
  set.add(listener)
  return () => {
    set?.delete(listener)
    if (set && set.size === 0) {
      listeners.delete(topic)
    }
  }
}

export function useRealtimeState() {
  return {
    connected: readonly(connected),
    lastEventAt: readonly(lastEventAt),
  }
}
