import { describe, expect, it } from 'vitest'
import {
  MAX_MCP_INIT_TIMEOUT_MS,
  MAX_MCP_TIMEOUT_MS,
  buildMCPTimeoutPayload,
  loadMCPTimeouts,
  mcpTimeoutInputValue,
  parseTimeoutInput,
} from './mcpServers'

describe('loadMCPTimeouts', () => {
  it('loads positive integer timeouts', () => {
    expect(loadMCPTimeouts({ timeout_ms: 45000, call_timeout_ms: 60000 })).toEqual({
      timeout_ms: 45000,
      call_timeout_ms: 60000,
    })
  })

  it('normalizes missing, zero, negative, decimal, and invalid shapes to 0', () => {
    expect(loadMCPTimeouts(undefined)).toEqual({ timeout_ms: 0, call_timeout_ms: 0 })
    expect(loadMCPTimeouts(null)).toEqual({ timeout_ms: 0, call_timeout_ms: 0 })
    expect(loadMCPTimeouts({})).toEqual({ timeout_ms: 0, call_timeout_ms: 0 })
    expect(loadMCPTimeouts({ timeout_ms: 0, call_timeout_ms: 0 })).toEqual({
      timeout_ms: 0,
      call_timeout_ms: 0,
    })
    expect(loadMCPTimeouts({ timeout_ms: -5, call_timeout_ms: -1 })).toEqual({
      timeout_ms: 0,
      call_timeout_ms: 0,
    })
    expect(loadMCPTimeouts({ timeout_ms: 1.5, call_timeout_ms: 2.0 })).toEqual({
      timeout_ms: 0,
      call_timeout_ms: 2,
    })
    expect(
      loadMCPTimeouts({ timeout_ms: '45000', call_timeout_ms: Number.NaN }),
    ).toEqual({ timeout_ms: 0, call_timeout_ms: 0 })
    expect(loadMCPTimeouts({ timeout_ms: Number.POSITIVE_INFINITY, call_timeout_ms: true })).toEqual({
      timeout_ms: 0,
      call_timeout_ms: 0,
    })
    expect(loadMCPTimeouts('bogus')).toEqual({ timeout_ms: 0, call_timeout_ms: 0 })
  })
})

describe('mcpTimeoutInputValue', () => {
  it('renders empty for 0 and non-positive values, digits for positive values', () => {
    expect(mcpTimeoutInputValue(0)).toBe('')
    expect(mcpTimeoutInputValue(-10)).toBe('')
    expect(mcpTimeoutInputValue(45000)).toBe('45000')
    expect(mcpTimeoutInputValue(60000)).toBe('60000')
  })
})

describe('parseTimeoutInput', () => {
  const field = 'timeout_ms'

  it('accepts empty, undefined, null, and zero as 0', () => {
    expect(parseTimeoutInput('', field)).toEqual({ ok: true, value: 0 })
    expect(parseTimeoutInput('   ', field)).toEqual({ ok: true, value: 0 })
    expect(parseTimeoutInput(undefined, field)).toEqual({ ok: true, value: 0 })
    expect(parseTimeoutInput(null, field)).toEqual({ ok: true, value: 0 })
    expect(parseTimeoutInput(0, field)).toEqual({ ok: true, value: 0 })
    expect(parseTimeoutInput('0', field)).toEqual({ ok: true, value: 0 })
  })

  it('accepts positive whole numbers and numeric strings', () => {
    expect(parseTimeoutInput(45000, field)).toEqual({ ok: true, value: 45000 })
    expect(parseTimeoutInput('45000', field)).toEqual({ ok: true, value: 45000 })
    expect(parseTimeoutInput(' 60000 ', field)).toEqual({ ok: true, value: 60000 })
  })

  it('rejects negatives, decimals, non-numeric, NaN, and Infinity with a field-named error', () => {
    const invalid: unknown[] = [
      -1,
      '-1',
      -0.5,
      1.5,
      '1.5',
      '1.5.5',
      'abc',
      '12abc',
      '1e3',
      '0x10',
      Number.NaN,
      Number.POSITIVE_INFINITY,
      Number.NEGATIVE_INFINITY,
      true,
      {},
      [],
    ]
    for (const value of invalid) {
      const res = parseTimeoutInput(value, field)
      expect(res.ok).toBe(false)
      if (!res.ok) {
        expect(res.error).toContain(field)
      }
    }
  })

  it('rejects values beyond MAX_SAFE_INTEGER', () => {
    const cases: unknown[] = [
      '9007199254740992',
      '999999999999999999999',
      Number.MAX_SAFE_INTEGER + 1,
    ]
    for (const value of cases) {
      const res = parseTimeoutInput(value, field)
      expect(res.ok).toBe(false)
      if (!res.ok) expect(res.error).toContain(field)
    }
  })

  it('rejects values that overflow the downstream Go duration range', () => {
    const initOverflow = MAX_MCP_INIT_TIMEOUT_MS + 1
    const callOverflow = MAX_MCP_TIMEOUT_MS + 1
    for (const value of [String(initOverflow), initOverflow]) {
      const res = parseTimeoutInput(value, 'timeout_ms')
      expect(res.ok).toBe(false)
      if (!res.ok) expect(res.error).toContain('timeout_ms')
    }
    for (const value of [String(callOverflow), callOverflow]) {
      const res = parseTimeoutInput(value, 'call_timeout_ms')
      expect(res.ok).toBe(false)
      if (!res.ok) expect(res.error).toContain('call_timeout_ms')
    }
    // timeout_ms reserves the backend's 2s tools-list padding; call_timeout_ms
    // keeps the full duration boundary.
    expect(parseTimeoutInput(String(MAX_MCP_INIT_TIMEOUT_MS), 'timeout_ms')).toEqual({
      ok: true,
      value: MAX_MCP_INIT_TIMEOUT_MS,
    })
    expect(parseTimeoutInput(MAX_MCP_INIT_TIMEOUT_MS, 'timeout_ms')).toEqual({
      ok: true,
      value: MAX_MCP_INIT_TIMEOUT_MS,
    })
    expect(parseTimeoutInput(String(MAX_MCP_TIMEOUT_MS), 'call_timeout_ms')).toEqual({
      ok: true,
      value: MAX_MCP_TIMEOUT_MS,
    })
    expect(parseTimeoutInput(MAX_MCP_TIMEOUT_MS, 'call_timeout_ms')).toEqual({
      ok: true,
      value: MAX_MCP_TIMEOUT_MS,
    })
    expect(buildMCPTimeoutPayload(String(initOverflow), '0')).toEqual({
      ok: false,
      error: `timeout_ms must not exceed ${MAX_MCP_INIT_TIMEOUT_MS}`,
    })
    expect(buildMCPTimeoutPayload('0', callOverflow)).toEqual({
      ok: false,
      error: `call_timeout_ms must not exceed ${MAX_MCP_TIMEOUT_MS}`,
    })
    expect(buildMCPTimeoutPayload(String(MAX_MCP_INIT_TIMEOUT_MS), MAX_MCP_TIMEOUT_MS)).toEqual({
      ok: true,
      value: { timeout_ms: MAX_MCP_INIT_TIMEOUT_MS, call_timeout_ms: MAX_MCP_TIMEOUT_MS },
    })
  })

  it('names the given field in the error', () => {
    const res = parseTimeoutInput('bad', 'call_timeout_ms')
    expect(res.ok).toBe(false)
    if (!res.ok) expect(res.error).toContain('call_timeout_ms')
  })
})

describe('buildMCPTimeoutPayload', () => {
  it('always includes both keys as numbers', () => {
    expect(buildMCPTimeoutPayload('', '')).toEqual({
      ok: true,
      value: { timeout_ms: 0, call_timeout_ms: 0 },
    })
    expect(buildMCPTimeoutPayload('45000', '60000')).toEqual({
      ok: true,
      value: { timeout_ms: 45000, call_timeout_ms: 60000 },
    })
    expect(buildMCPTimeoutPayload(0, '30000')).toEqual({
      ok: true,
      value: { timeout_ms: 0, call_timeout_ms: 30000 },
    })
  })

  it('preserves loaded values on an unrelated edit (omitted-reset regression)', () => {
    const loaded = loadMCPTimeouts({ type: 'http', url: 'http://x', timeout_ms: 45000, call_timeout_ms: 60000 })
    const payload = buildMCPTimeoutPayload(
      mcpTimeoutInputValue(loaded.timeout_ms),
      mcpTimeoutInputValue(loaded.call_timeout_ms),
    )
    expect(payload).toEqual({
      ok: true,
      value: { timeout_ms: 45000, call_timeout_ms: 60000 },
    })
    if (payload.ok) {
      const body = JSON.parse(JSON.stringify(payload.value)) as Record<string, unknown>
      expect(body).toHaveProperty('timeout_ms', 45000)
      expect(body).toHaveProperty('call_timeout_ms', 60000)
    }
  })

  it('sends explicit 0 when an input is cleared (resets to default)', () => {
    expect(buildMCPTimeoutPayload('', '60000')).toEqual({
      ok: true,
      value: { timeout_ms: 0, call_timeout_ms: 60000 },
    })
    expect(buildMCPTimeoutPayload('45000', '')).toEqual({
      ok: true,
      value: { timeout_ms: 45000, call_timeout_ms: 0 },
    })
  })

  it('returns the first invalid field error and does not build a payload', () => {
    expect(buildMCPTimeoutPayload('abc', '-5')).toEqual({
      ok: false,
      error: 'timeout_ms must be a non-negative whole number',
    })
    expect(buildMCPTimeoutPayload('1000', '1.5')).toEqual({
      ok: false,
      error: 'call_timeout_ms must be a non-negative whole number',
    })
  })
})
