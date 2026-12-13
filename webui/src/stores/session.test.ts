import { describe, it, expect, vi, beforeEach } from 'vitest'
import { setActivePinia, createPinia } from 'pinia'
import { useSessionStore } from './session'
import { apiFetch } from '@/lib/api'

vi.mock('@/lib/api', () => ({
  apiFetch: vi.fn(),
}))

describe('session store search', () => {
  beforeEach(() => {
    setActivePinia(createPinia())
    vi.mocked(apiFetch).mockReset()
  })

  it('ignores an obsolete search response that resolves last', async () => {
    const pending: Array<(value: unknown) => void> = []
    const mocked = vi.mocked(apiFetch) as unknown as {
      mockImplementation: (fn: () => Promise<unknown>) => void
    }
    mocked.mockImplementation(() => new Promise((resolve) => pending.push(resolve)))

    const store = useSessionStore()
    const first = store.fetchSessions('ham')
    const second = store.fetchSessions('hamster')

    // Newer request resolves first, the older one afterwards.
    pending[1]!([{ id: 'newest', title: 'hamster', updated_at: '', message_count: 1 }])
    await second
    pending[0]!([{ id: 'older', title: 'ham', updated_at: '', message_count: 1 }])
    await first

    expect(store.sessions.map((s) => s.id)).toEqual(['newest'])
    expect(store.loading).toBe(false)
  })
})
