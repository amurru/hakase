// Pure row model, validation, key-status, and PUT serialization helpers for
// the fallback_providers chain editor in SettingsView.
//
// Backend contract (internal/web/handlers/config.go):
// - entries are legacy provider-name strings or structured objects
//   {provider, model_name, base_url, api_key, clear_api_key};
// - api_key is write-only: GET reports has_api_key only and blanks the value;
// - PUT preserves/clears keys by identity tuple (provider, model_name, base_url),
//   rejects unknown fields, empty api_key, and duplicate identity tuples.

export type FallbackProviderName = 'gemini' | 'openai' | 'openai-compatible'

export const FALLBACK_PROVIDER_NAMES: readonly FallbackProviderName[] = [
  'gemini',
  'openai',
  'openai-compatible',
]

export interface FallbackIdentity {
  provider: string
  model_name: string
  base_url: string
}

export interface FallbackChainRow {
  id: string
  provider: string
  model_name: string
  base_url: string
  legacy: boolean
  has_stored_key: boolean
  api_key_input: string
  clear_api_key: boolean
  original_identity: FallbackIdentity | null
}

export interface FallbackPutEntryObject {
  provider: string
  model_name?: string
  base_url?: string
  api_key?: string
  clear_api_key?: true
}

export type FallbackPutEntry = string | FallbackPutEntryObject

export interface FallbackChainPatch {
  include: boolean
  value?: FallbackPutEntry[]
}

export type FallbackKeyStatus = 'will-clear' | 'will-replace' | 'stored' | 'none'

function freshRowId(rows: FallbackChainRow[]): string {
  const used = new Set(rows.map((r) => r.id))
  let n = rows.length
  while (used.has(`row-${n}`)) n++
  return `row-${n}`
}

function isPlainObject(v: unknown): v is Record<string, unknown> {
  return typeof v === 'object' && v !== null && !Array.isArray(v)
}

function identityOf(row: FallbackChainRow): FallbackIdentity {
  if (row.legacy) {
    return { provider: row.provider.trim(), model_name: '', base_url: '' }
  }
  return {
    provider: row.provider.trim(),
    model_name: row.model_name.trim(),
    base_url: row.base_url.trim(),
  }
}

function identityKey(id: FallbackIdentity): string {
  return `${id.provider}\u0000${id.model_name}\u0000${id.base_url}`
}

// sameIdentity compares an already-normalized current identity against a
// stored identity without normalizing the latter: the server matches stored
// keys on the exact untrimmed tuple, so whitespace differences matter.
function sameIdentity(current: FallbackIdentity, original: FallbackIdentity): boolean {
  return (
    current.provider === original.provider &&
    current.model_name === original.model_name &&
    current.base_url === original.base_url
  )
}

// rowsFromConfig turns a raw fallback_providers response value into editor
// rows. String entries become legacy rows; object entries become structured
// rows carrying has_stored_key from has_api_key. Inputs are never mutated and
// unknown shapes yield [].
export function rowsFromConfig(raw: unknown): FallbackChainRow[] {
  if (!Array.isArray(raw)) return []
  const rows: FallbackChainRow[] = []
  for (const entry of raw) {
    if (typeof entry === 'string') {
      rows.push({
        id: `row-${rows.length}`,
        provider: entry,
        model_name: '',
        base_url: '',
        legacy: true,
        has_stored_key: false,
        api_key_input: '',
        clear_api_key: false,
        original_identity: null,
      })
    } else if (isPlainObject(entry)) {
      const provider = typeof entry.provider === 'string' ? entry.provider : ''
      const modelName = typeof entry.model_name === 'string' ? entry.model_name : ''
      const baseURL = typeof entry.base_url === 'string' ? entry.base_url : ''
      rows.push({
        id: `row-${rows.length}`,
        provider,
        model_name: modelName,
        base_url: baseURL,
        legacy: false,
        has_stored_key: entry.has_api_key === true,
        api_key_input: '',
        clear_api_key: false,
        // Keep the raw stored tuple: the server preserves keys by exact
        // (untrimmed) match, while serialization trims fields.
        original_identity: {
          provider,
          model_name: modelName,
          base_url: baseURL,
        },
      })
    }
  }
  return rows
}

export function addFallbackRow(rows: FallbackChainRow[]): FallbackChainRow[] {
  return [
    ...rows,
    {
      id: freshRowId(rows),
      provider: '',
      model_name: '',
      base_url: '',
      legacy: false,
      has_stored_key: false,
      api_key_input: '',
      clear_api_key: false,
      original_identity: null,
    },
  ]
}

export function removeFallbackRow(rows: FallbackChainRow[], id: string): FallbackChainRow[] {
  return rows.filter((r) => r.id !== id)
}

export function moveFallbackRow(
  rows: FallbackChainRow[],
  id: string,
  direction: -1 | 1,
): FallbackChainRow[] {
  const idx = rows.findIndex((r) => r.id === id)
  if (idx < 0) return [...rows]
  const target = idx + direction
  if (target < 0 || target >= rows.length) return [...rows]
  const next = [...rows]
  const [row] = next.splice(idx, 1)
  next.splice(target, 0, row)
  return next
}

export function convertFallbackRow(rows: FallbackChainRow[], id: string): FallbackChainRow[] {
  return rows.map((r) => {
    if (r.id !== id || !r.legacy) return r
    return {
      ...r,
      legacy: false,
      has_stored_key: false,
      api_key_input: '',
      clear_api_key: false,
      original_identity: null,
    }
  })
}

// validateFallbackRows mirrors the backend validation: provider must be one of
// the supported enum values and identity tuples (provider, model_name,
// base_url), compared with trimmed values, must be unique. Legacy strings and
// structured provider-only entries share the same identity tuple.
export function validateFallbackRows(rows: FallbackChainRow[]): string | null {
  const seen = new Map<string, number>()
  for (let i = 0; i < rows.length; i++) {
    const row = rows[i]
    const id = identityOf(row)
    if (id.provider === '') {
      return `Fallback entry ${i + 1}: provider is required`
    }
    if (!FALLBACK_PROVIDER_NAMES.includes(id.provider as FallbackProviderName)) {
      return `Fallback entry ${i + 1}: invalid provider "${id.provider}" (must be gemini, openai, or openai-compatible)`
    }
    const key = identityKey(id)
    const prev = seen.get(key)
    if (prev !== undefined) {
      return `Fallback entry ${i + 1}: duplicate entry for provider "${id.provider}" (matches entry ${prev + 1})`
    }
    seen.set(key, i)
  }
  return null
}

export function fallbackKeyStatus(row: FallbackChainRow): FallbackKeyStatus {
  if (row.clear_api_key) return 'will-clear'
  if (row.api_key_input.trim() !== '') return 'will-replace'
  if (row.has_stored_key) return 'stored'
  return 'none'
}

// fallbackKeyReentryWarning warns when editing a structured row that reports a
// stored key changes its identity tuple without supplying a new key or asking
// to clear: the server matches keys by tuple, so the old key would be dropped.
export function fallbackKeyReentryWarning(row: FallbackChainRow): string {
  if (row.legacy) return ''
  if (!row.has_stored_key) return ''
  if (row.clear_api_key) return ''
  if (row.api_key_input.trim() !== '') return ''
  if (!row.original_identity) return ''
  const entry = serializeFallbackEntry(row)
  if (typeof entry === 'string') return ''
  const sent: FallbackIdentity = {
    provider: entry.provider,
    model_name: entry.model_name ?? '',
    base_url: entry.base_url ?? '',
  }
  if (sameIdentity(sent, row.original_identity)) return ''
  return 'Provider, model name, or base URL changed: the stored key will be dropped unless you enter a new key or clear it.'
}

// preserveStoredField keeps the exact raw stored value when the field has not
// been edited so a full-array PUT preserves the backend's exact key-matching
// tuple. Edited fields and new rows are trimmed at the serialization boundary.
function preserveStoredField(raw: string, original: string | undefined): string {
  if (original !== undefined && raw === original) return raw
  return raw.trim()
}

// serializeFallbackEntry produces the PUT element for one row. Legacy rows
// stay plain provider strings; structured rows carry only non-empty fields
// (raw for untouched stored identities, trimmed for edits/new rows) and
// write-only key controls. clear_api_key wins over api_key, and has_api_key /
// has_stored_key / client-only fields are never emitted.
export function serializeFallbackEntry(row: FallbackChainRow): FallbackPutEntry {
  if (row.legacy) return row.provider.trim()
  const out: FallbackPutEntryObject = { provider: row.provider.trim() }
  const origin = row.original_identity
  const modelName = preserveStoredField(row.model_name, origin?.model_name)
  const baseURL = preserveStoredField(row.base_url, origin?.base_url)
  if (modelName !== '') out.model_name = modelName
  if (baseURL !== '') out.base_url = baseURL
  if (row.clear_api_key) {
    out.clear_api_key = true
  } else {
    const apiKey = row.api_key_input.trim()
    if (apiKey !== '') out.api_key = apiKey
  }
  return out
}

// fallbackBaselineFromSerialized returns a secret-free baseline for the
// fallback chain after a successful PUT: provider/model/base entry shape,
// without write-only api_key or client-only clear_api_key fields.
export function fallbackBaselineFromSerialized(entries: FallbackPutEntry[]): FallbackPutEntry[] {
  return entries.map((entry) => {
    if (typeof entry === 'string') return entry
    const out: FallbackPutEntryObject = { provider: entry.provider }
    if (entry.model_name !== undefined && entry.model_name !== '') {
      out.model_name = entry.model_name
    }
    if (entry.base_url !== undefined && entry.base_url !== '') {
      out.base_url = entry.base_url
    }
    return out
  })
}

// reconcileFallbackRowsAfterSave clears submitted key drafts and clear flags
// and refreshes key-presence/identity metadata to match what was PUT, so a
// failed post-save reload cannot leave completed key actions pending. Stored
// key presence is matched by exact identity tuple across the full pre-save
// chain (matching the backend), combining the previous config's has_api_key
// entries with current-row original identities, so deleting one keyed row and
// reusing its identity on another row retains the reported stored key.
export function reconcileFallbackRowsAfterSave(
  rows: FallbackChainRow[],
  previousRaw?: unknown,
): FallbackChainRow[] {
  const storedKeys = new Map<string, boolean>()
  const recordStored = (id: FallbackIdentity) => {
    storedKeys.set(identityKey(id), true)
  }
  if (Array.isArray(previousRaw)) {
    for (const entry of previousRaw) {
      if (!isPlainObject(entry) || entry.has_api_key !== true) continue
      recordStored({
        provider: typeof entry.provider === 'string' ? entry.provider : '',
        model_name: typeof entry.model_name === 'string' ? entry.model_name : '',
        base_url: typeof entry.base_url === 'string' ? entry.base_url : '',
      })
    }
  }
  for (const row of rows) {
    if (row.legacy || !row.has_stored_key) continue
    recordStored(row.original_identity ?? identityOf(row))
  }
  return rows.map((row) => {
    if (row.legacy) {
      return {
        ...row,
        has_stored_key: false,
        api_key_input: '',
        clear_api_key: false,
        original_identity: null,
      }
    }
    const entry = serializeFallbackEntry(row)
    const sent: FallbackIdentity =
      typeof entry === 'string'
        ? { provider: entry, model_name: '', base_url: '' }
        : {
            provider: entry.provider,
            model_name: entry.model_name ?? '',
            base_url: entry.base_url ?? '',
          }
    let stored = false
    if (row.clear_api_key) {
      stored = false
    } else if (row.api_key_input.trim() !== '') {
      stored = true
    } else {
      stored = storedKeys.get(identityKey(sent)) === true
    }
    return {
      ...row,
      has_stored_key: stored,
      api_key_input: '',
      clear_api_key: false,
      original_identity: sent,
    }
  })
}

function canonicalOriginalEntry(entry: unknown): FallbackPutEntry | null {
  if (typeof entry === 'string') return entry.trim()
  if (!isPlainObject(entry)) return null
  const out: FallbackPutEntryObject = {
    provider: typeof entry.provider === 'string' ? entry.provider.trim() : '',
  }
  // Keep raw stored model/base values to mirror serialization of untouched rows.
  const modelName = typeof entry.model_name === 'string' ? entry.model_name : ''
  const baseURL = typeof entry.base_url === 'string' ? entry.base_url : ''
  if (modelName !== '') out.model_name = modelName
  if (baseURL !== '') out.base_url = baseURL
  return out
}

function comparableEntry(entry: FallbackPutEntry): string {
  if (typeof entry === 'string') return `S:${entry}`
  return `O:${JSON.stringify([entry.provider, entry.model_name ?? '', entry.base_url ?? ''])}`
}

// fallbackChainPatch decides whether a config PUT should include
// fallback_providers. It is included when any row carries a key draft or
// pending clear, or when the canonical serialized rows differ structurally
// from the sanitized original array (including legacy-to-object conversion,
// order, and an empty chain clearing a non-empty original). Unchanged chains
// omit the key so unrelated saves preserve server-side keys and shape.
export function fallbackChainPatch(
  rows: FallbackChainRow[],
  originalRaw: unknown,
): FallbackChainPatch {
  // Legacy rows serialize to a plain string and never carry key controls, so
  // a stray draft/clear on a legacy row must not force a key-only include.
  const hasKeyAction = rows.some(
    (r) => !r.legacy && (r.clear_api_key || r.api_key_input.trim() !== ''),
  )
  const serialized = rows.map(serializeFallbackEntry)
  if (!hasKeyAction) {
    const original: FallbackPutEntry[] = []
    if (Array.isArray(originalRaw)) {
      for (const entry of originalRaw) {
        const canonical = canonicalOriginalEntry(entry)
        if (canonical !== null) original.push(canonical)
      }
    }
    if (
      original.length === serialized.length &&
      original.every((entry, i) => comparableEntry(entry) === comparableEntry(serialized[i]))
    ) {
      return { include: false }
    }
  }
  return { include: true, value: serialized }
}
