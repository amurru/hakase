// Helpers for the minimal lossless fallback_providers handling in SettingsView.
// Legacy configs store string provider names; structured entries are objects
// {provider, model_name, base_url, has_api_key}. Structured arrays are kept as
// the exact original raw array and are never stringified or PATCHed until the
// dedicated fallback-chain editor lane lands.

export type FallbackProviderObject = {
  provider?: string
  model_name?: string
  base_url?: string
  has_api_key?: boolean
  [key: string]: unknown
}

export type FallbackProviderEntry = string | FallbackProviderObject

export interface FallbackProviderSummary {
  provider: string
  model: string
  baseUrl: string
  hasKey: boolean
  structured: boolean
}

export interface FallbackProvidersPatch {
  include: boolean
  value?: string[]
}

// normalizeFallbackProviders returns a shallow-cloned array of the raw entries
// (object entries cloned) so form state never shares mutable references with
// the original config, while preserving the exact shape and order.
export function normalizeFallbackProviders(raw: unknown): FallbackProviderEntry[] {
  if (!Array.isArray(raw)) return []
  return raw.map((entry) => {
    if (entry && typeof entry === 'object' && !Array.isArray(entry)) {
      return { ...(entry as FallbackProviderObject) }
    }
    return entry as FallbackProviderEntry
  })
}

// hasStructuredFallbackProviders reports whether any entry is not a plain
// string. Non-arrays and all-string arrays are legacy.
export function hasStructuredFallbackProviders(raw: unknown): boolean {
  return Array.isArray(raw) && raw.some((entry) => typeof entry !== 'string')
}

// fallbackProvidersToText renders an all-string chain as the legacy
// comma-separated editor value. Structured arrays return '' (never stringified).
export function fallbackProvidersToText(raw: unknown): string {
  if (!Array.isArray(raw)) return ''
  if (raw.some((entry) => typeof entry !== 'string')) return ''
  return (raw as string[]).join(', ')
}

// parseFallbackListText parses the legacy comma-separated editor value.
export function parseFallbackListText(text: string): string[] {
  return text
    .split(',')
    .map((x) => x.trim())
    .filter(Boolean)
}

// fallbackProvidersPatch decides whether buildPayload should include
// fallback_providers. Structured arrays are never included (preserved exactly
// via the partial PUT); legacy all-string chains include only when the comma
// editor text changed.
export function fallbackProvidersPatch(originalRaw: unknown, editedText: string): FallbackProvidersPatch {
  if (hasStructuredFallbackProviders(originalRaw)) {
    return { include: false }
  }
  const original = normalizeFallbackProviders(originalRaw)
  if (editedText === fallbackProvidersToText(original)) {
    return { include: false }
  }
  return { include: true, value: parseFallbackListText(editedText) }
}

// fallbackProviderSummaries builds the read-only summary rows for structured
// or mixed arrays.
export function fallbackProviderSummaries(raw: unknown): FallbackProviderSummary[] {
  return normalizeFallbackProviders(raw).map((entry) => {
    if (typeof entry === 'string') {
      return { provider: entry, model: '', baseUrl: '', hasKey: false, structured: false }
    }
    const obj = entry as FallbackProviderObject
    return {
      provider: typeof obj.provider === 'string' ? obj.provider : '',
      model: typeof obj.model_name === 'string' ? obj.model_name : '',
      baseUrl: typeof obj.base_url === 'string' ? obj.base_url : '',
      hasKey: obj.has_api_key === true,
      structured: true,
    }
  })
}
