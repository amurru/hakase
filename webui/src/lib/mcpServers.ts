// Pure helpers for the MCP server timeout fields (timeout_ms and
// call_timeout_ms). The API accepts both as non-negative integers; the UI
// always sends explicit numeric values so an edit never relies on the
// server's omitted-field behavior.

export interface MCPTimeouts {
  timeout_ms: number
  call_timeout_ms: number
}

export type TimeoutParseResult =
  | { ok: true; value: number }
  | { ok: false; error: string }

// Largest millisecond value that fits in Go's time.Duration (math.MaxInt64 /
// time.Millisecond). Values above this overflow time.Duration(ms) * time.Millisecond.
export const MAX_MCP_TIMEOUT_MS = 9223372036854

// Initialization timeout_ms also feeds the tools-list budget, which adds a
// 2s padding before comparing; reserve that padding so the sum cannot overflow.
export const MAX_MCP_INIT_TIMEOUT_MS = MAX_MCP_TIMEOUT_MS - 2000

function maxTimeoutForField(fieldName: string): number {
  return fieldName === 'timeout_ms' ? MAX_MCP_INIT_TIMEOUT_MS : MAX_MCP_TIMEOUT_MS
}

function normalizeTimeout(v: unknown): number {
  return typeof v === 'number' && Number.isInteger(v) && v > 0 ? v : 0
}

// loadMCPTimeouts normalizes the timeout fields from a server config payload.
// Missing, zero, negative, non-integer, or non-number values become 0.
export function loadMCPTimeouts(config: unknown): MCPTimeouts {
  const cfg = config && typeof config === 'object' ? (config as Record<string, unknown>) : {}
  return {
    timeout_ms: normalizeTimeout(cfg.timeout_ms),
    call_timeout_ms: normalizeTimeout(cfg.call_timeout_ms),
  }
}

// mcpTimeoutInputValue renders a stored timeout for the form input: empty for
// 0 (default), the decimal digits for a positive whole number.
export function mcpTimeoutInputValue(n: number): string {
  return Number.isInteger(n) && n > 0 ? String(n) : ''
}

// parseTimeoutInput parses a timeout form input. Empty/undefined/null mean 0
// (default). Non-negative whole numbers and all-digit strings are accepted;
// everything else is rejected with a field-named error so the form can show
// which input is wrong.
export function parseTimeoutInput(value: unknown, fieldName: string): TimeoutParseResult {
  const maxValue = maxTimeoutForField(fieldName)
  if (value === undefined || value === null) return { ok: true, value: 0 }
  if (typeof value === 'string') {
    const trimmed = value.trim()
    if (trimmed === '') return { ok: true, value: 0 }
    if (!/^\d+$/.test(trimmed)) {
      return { ok: false, error: `${fieldName} must be a non-negative whole number` }
    }
    const parsed = Number(trimmed)
    if (!Number.isSafeInteger(parsed)) {
      return { ok: false, error: `${fieldName} must be a non-negative whole number` }
    }
    if (parsed > maxValue) {
      return { ok: false, error: `${fieldName} must not exceed ${maxValue}` }
    }
    return { ok: true, value: parsed }
  }
  if (typeof value === 'number') {
    if (!Number.isSafeInteger(value) || value < 0) {
      return { ok: false, error: `${fieldName} must be a non-negative whole number` }
    }
    if (value > maxValue) {
      return { ok: false, error: `${fieldName} must not exceed ${maxValue}` }
    }
    return { ok: true, value }
  }
  return { ok: false, error: `${fieldName} must be a non-negative whole number` }
}

export type MCPTimeoutPayloadResult =
  | { ok: true; value: MCPTimeouts }
  | { ok: false; error: string }

// buildMCPTimeoutPayload validates both timeout inputs together and always
// returns both keys as numbers on success. Both fields are validated before
// any request is issued; the first invalid field names the error.
export function buildMCPTimeoutPayload(
  timeoutInput: unknown,
  callTimeoutInput: unknown,
): MCPTimeoutPayloadResult {
  const timeout = parseTimeoutInput(timeoutInput, 'timeout_ms')
  if (!timeout.ok) return { ok: false, error: timeout.error }
  const callTimeout = parseTimeoutInput(callTimeoutInput, 'call_timeout_ms')
  if (!callTimeout.ok) return { ok: false, error: callTimeout.error }
  return {
    ok: true,
    value: {
      timeout_ms: timeout.value,
      call_timeout_ms: callTimeout.value,
    },
  }
}
