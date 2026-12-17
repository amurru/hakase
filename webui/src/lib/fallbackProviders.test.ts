import { describe, expect, it } from 'vitest'
import {
  fallbackProviderSummaries,
  fallbackProvidersPatch,
  fallbackProvidersToText,
  hasStructuredFallbackProviders,
  normalizeFallbackProviders,
  parseFallbackListText,
} from './fallbackProviders'

describe('fallbackProviders helpers', () => {
  it('classifies all-string arrays as legacy', () => {
    expect(hasStructuredFallbackProviders(['openai', 'gemini'])).toBe(false)
    expect(hasStructuredFallbackProviders([])).toBe(false)
    expect(hasStructuredFallbackProviders(undefined)).toBe(false)
  })

  it('classifies arrays with any object entry as structured', () => {
    expect(hasStructuredFallbackProviders([{ provider: 'openai' }])).toBe(true)
    expect(hasStructuredFallbackProviders(['openai', { provider: 'gemini' }])).toBe(true)
  })

  it('preserves structured arrays exactly (no stringify, no PATCH)', () => {
    const original = [
      { provider: 'openai', model_name: 'gpt-4o', base_url: 'https://a.example/v1', has_api_key: true },
      'gemini',
    ]
    const normalized = normalizeFallbackProviders(original)
    expect(normalized).toEqual(original)
    expect(JSON.stringify(normalized)).toBe(JSON.stringify(original))
    expect(fallbackProvidersToText(original)).toBe('')
    const patch = fallbackProvidersPatch(original, 'anything')
    expect(patch).toEqual({ include: false })
    expect(patch.value).toBeUndefined()
  })

  it('keeps legacy comma editor serialization behavior', () => {
    expect(fallbackProvidersToText(['openai', 'gemini'])).toBe('openai, gemini')
    expect(parseFallbackListText(' openai, , gemini ')).toEqual(['openai', 'gemini'])
    expect(fallbackProvidersPatch(['openai', 'gemini'], 'openai, gemini')).toEqual({ include: false })
    expect(fallbackProvidersPatch(['openai', 'gemini'], 'openai, otherai')).toEqual({
      include: true,
      value: ['openai', 'otherai'],
    })
    expect(fallbackProvidersPatch(undefined, 'openai')).toEqual({
      include: true,
      value: ['openai'],
    })
  })

  it('summarizes structured and mixed entries for the read-only view', () => {
    const sums = fallbackProviderSummaries([
      { provider: 'openai', model_name: 'gpt-4o', base_url: 'https://a.example/v1', has_api_key: true },
      'gemini',
    ])
    expect(sums).toEqual([
      { provider: 'openai', model: 'gpt-4o', baseUrl: 'https://a.example/v1', hasKey: true, structured: true },
      { provider: 'gemini', model: '', baseUrl: '', hasKey: false, structured: false },
    ])
  })
})
