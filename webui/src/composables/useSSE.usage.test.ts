import { describe, it, expect, vi, beforeEach, afterEach } from 'vitest'
import { setActivePinia, createPinia } from 'pinia'
import { useSSE } from './useSSE'
import { useAppStore } from '@/stores/app'

vi.mock('@/lib/api', () => ({
  apiFetch: vi.fn().mockResolvedValue({}),
  apiGet: vi.fn().mockResolvedValue({}),
  ApiError: class ApiError extends Error {},
}))

// Dispatchable EventSource stub: connect() registers the listeners, emit()
// drives them like the browser would.
class StubEventSource {
  static CLOSED = 2
  static instances: StubEventSource[] = []
  readyState = 1
  url: string
  listeners = new Map<string, Array<(e: { data: string }) => void>>()
  onopen: (() => void) | null = null
  onerror: ((e: unknown) => void) | null = null

  constructor(url: string) {
    this.url = url
    StubEventSource.instances.push(this)
  }

  addEventListener(name: string, fn: (e: { data: string }) => void) {
    const list = this.listeners.get(name) ?? []
    list.push(fn)
    this.listeners.set(name, list)
  }

  removeEventListener() {}

  close() {
    this.readyState = StubEventSource.CLOSED
  }

  emit(name: string, payload: unknown) {
    for (const fn of this.listeners.get(name) ?? []) fn({ data: JSON.stringify(payload) })
  }
}

function connect() {
  const sse = useSSE(() => 'sid-1')
  sse.connect('sid-1')
  return StubEventSource.instances[StubEventSource.instances.length - 1]!
}

describe('usage event context fill', () => {
  beforeEach(() => {
    setActivePinia(createPinia())
    StubEventSource.instances = []
    ;(globalThis as unknown as { EventSource: unknown }).EventSource = StubEventSource
  })

  afterEach(() => {
    delete (globalThis as unknown as { EventSource?: unknown }).EventSource
  })

  it('uses context_window as the denominator for context fill', () => {
    const store = useAppStore()
    const es = connect()

    es.emit('usage', { tokens: 50_000, cached: 0, percent: 0, context_window: 200_000 })

    expect(store.contextUsage).toBe(50_000)
    expect(store.contextMax).toBe(200_000)
    expect(store.contextPercent).toBe(25)
    // Live events bump the revision history seeds use to detect staleness.
    expect(store.liveUsageSeq).toBe(1)
  })

  it('ignores the legacy percent field', () => {
    const store = useAppStore()
    const es = connect()

    // Old payload: percent carried the (dead) legacy slot. With no
    // context_window the fallback window stays, and tokens is untouched.
    es.emit('usage', { tokens: 64_000, percent: 42 })

    expect(store.contextUsage).toBe(64_000)
    expect(store.contextMax).toBe(128_000)
    expect(store.contextPercent).toBe(50)
  })

  it('keeps the last known window when a later event omits context_window', () => {
    const store = useAppStore()
    const es = connect()

    es.emit('usage', { tokens: 10_000, context_window: 200_000 })
    es.emit('usage', { tokens: 20_000 })

    expect(store.contextMax).toBe(200_000)
    expect(store.contextPercent).toBe(10)
  })

  it('never divides by a zero or negative window', () => {
    const store = useAppStore()
    store.setContextUsage(1_000, 0)
    expect(store.contextMax).toBe(128_000)
    store.setContextUsage(1_000, -5)
    expect(store.contextMax).toBe(128_000)
    expect(store.contextPercent).toBe(1)
  })

  it('clamps context fill at 100%', () => {
    const store = useAppStore()
    store.setContextUsage(300_000, 200_000)
    expect(store.contextPercent).toBe(100)
  })

  it('resetContextUsage clears the used tokens but keeps the window', () => {
    const store = useAppStore()
    store.setContextUsage(50_000, 200_000)
    expect(store.contextPercent).toBe(25)

    store.resetContextUsage()

    expect(store.contextUsage).toBe(0)
    expect(store.contextMax).toBe(200_000)
    expect(store.contextPercent).toBe(0)
  })
})
