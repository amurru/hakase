import { describe, expect, it } from 'vitest'
import {
  addFallbackRow,
  convertFallbackRow,
  fallbackChainPatch,
  fallbackKeyReentryWarning,
  fallbackKeyStatus,
  moveFallbackRow,
  removeFallbackRow,
  rowsFromConfig,
  serializeFallbackEntry,
  validateFallbackRows,
  type FallbackChainRow,
} from './fallbackProviders'

function makeRow(overrides: Partial<FallbackChainRow> = {}): FallbackChainRow {
  return {
    id: 'row-0',
    provider: 'openai',
    model_name: '',
    base_url: '',
    legacy: false,
    has_stored_key: false,
    api_key_input: '',
    clear_api_key: false,
    original_identity: { provider: 'openai', model_name: '', base_url: '' },
    ...overrides,
  }
}

describe('rowsFromConfig', () => {
  it('loads mixed legacy and structured entries into rows', () => {
    const rows = rowsFromConfig([
      'gemini',
      {
        provider: 'openai',
        model_name: 'gpt-4o',
        base_url: 'https://a.example/v1',
        has_api_key: true,
      },
      { provider: 'openai-compatible', model_name: 'llama3' },
    ])
    expect(rows).toEqual([
      {
        id: 'row-0',
        provider: 'gemini',
        model_name: '',
        base_url: '',
        legacy: true,
        has_stored_key: false,
        api_key_input: '',
        clear_api_key: false,
        original_identity: null,
      },
      {
        id: 'row-1',
        provider: 'openai',
        model_name: 'gpt-4o',
        base_url: 'https://a.example/v1',
        legacy: false,
        has_stored_key: true,
        api_key_input: '',
        clear_api_key: false,
        original_identity: {
          provider: 'openai',
          model_name: 'gpt-4o',
          base_url: 'https://a.example/v1',
        },
      },
      {
        id: 'row-2',
        provider: 'openai-compatible',
        model_name: 'llama3',
        base_url: '',
        legacy: false,
        has_stored_key: false,
        api_key_input: '',
        clear_api_key: false,
        original_identity: {
          provider: 'openai-compatible',
          model_name: 'llama3',
          base_url: '',
        },
      },
    ])
    expect(rows[1]).not.toHaveProperty('has_api_key')
  })

  it('treats has_api_key strictly as true and defaults missing fields', () => {
    const rows = rowsFromConfig([
      { provider: 'openai', has_api_key: 'yes' },
      { has_api_key: true },
      { provider: 'gemini', model_name: 42 },
    ])
    expect(rows[0]).toMatchObject({
      provider: 'openai',
      model_name: '',
      base_url: '',
      has_stored_key: false,
      legacy: false,
    })
    expect(rows[1]).toMatchObject({ provider: '', has_stored_key: true })
    expect(rows[2]).toMatchObject({ provider: 'gemini', model_name: '' })
  })

  it('preserves the raw untrimmed stored tuple in original_identity', () => {
    const raw = [
      {
        provider: 'openai',
        model_name: ' gpt-4o ',
        base_url: ' https://a.example/v1 ',
        has_api_key: true,
      },
    ]
    const rows = rowsFromConfig(raw)
    expect(rows[0].original_identity).toEqual({
      provider: 'openai',
      model_name: ' gpt-4o ',
      base_url: ' https://a.example/v1 ',
    })
    // Serialization trims, so the stored key tuple would no longer match:
    // the editor must warn, while unrelated saves still omit the chain.
    expect(fallbackKeyReentryWarning(rows[0])).not.toBe('')
    expect(fallbackChainPatch(rows, raw)).toEqual({ include: false })
  })

  it('returns [] for non-array or unknown input and skips invalid elements', () => {
    expect(rowsFromConfig(undefined)).toEqual([])
    expect(rowsFromConfig('openai')).toEqual([])
    expect(rowsFromConfig({ provider: 'openai' })).toEqual([])
    expect(rowsFromConfig([null, 123, true, [], { provider: 'openai' }])).toHaveLength(1)
  })

  it('does not mutate the original config array or entries', () => {
    const original = [
      { provider: 'openai', model_name: 'gpt-4o', base_url: 'https://a.example/v1', has_api_key: true },
      'gemini',
    ]
    const snapshot = JSON.parse(JSON.stringify(original)) as unknown
    const rows = rowsFromConfig(original)
    expect(original).toEqual(snapshot)
    const rowsBeforeEdit = JSON.parse(JSON.stringify(rows)) as unknown
    rows[0].api_key_input = 'typed-key'
    rows[0].model_name = 'changed'
    expect(original).toEqual(snapshot)
    expect(rows).not.toEqual(rowsBeforeEdit)
  })
})

describe('row operations', () => {
  it('appends a blank structured row with a fresh unique id', () => {
    const rows = rowsFromConfig(['gemini'])
    const next = addFallbackRow(rows)
    expect(next).toHaveLength(2)
    expect(next[0]).toBe(rows[0])
    expect(next[1]).toEqual({
      id: 'row-1',
      provider: '',
      model_name: '',
      base_url: '',
      legacy: false,
      has_stored_key: false,
      api_key_input: '',
      clear_api_key: false,
      original_identity: null,
    })
    expect(new Set(next.map((r) => r.id)).size).toBe(next.length)
    expect(rows).toHaveLength(1)
    const third = addFallbackRow(next)
    expect(third[2].id).not.toBe(next[1].id)
  })

  it('removes a row by id without mutating the source array', () => {
    const rows = rowsFromConfig(['gemini', 'openai', 'openai-compatible'])
    const next = removeFallbackRow(rows, 'row-1')
    expect(next.map((r) => r.provider)).toEqual(['gemini', 'openai-compatible'])
    expect(rows).toHaveLength(3)
    expect(removeFallbackRow(rows, 'missing')).not.toBe(rows)
    expect(removeFallbackRow(rows, 'missing')).toHaveLength(3)
  })

  it('moves rows up and down and preserves order at boundaries', () => {
    const rows = rowsFromConfig(['gemini', 'openai', 'openai-compatible'])
    const up = moveFallbackRow(rows, 'row-1', -1)
    expect(up.map((r) => r.id)).toEqual(['row-1', 'row-0', 'row-2'])
    const down = moveFallbackRow(rows, 'row-1', 1)
    expect(down.map((r) => r.id)).toEqual(['row-0', 'row-2', 'row-1'])
    expect(moveFallbackRow(rows, 'row-0', -1).map((r) => r.id)).toEqual(['row-0', 'row-1', 'row-2'])
    expect(moveFallbackRow(rows, 'row-2', 1).map((r) => r.id)).toEqual(['row-0', 'row-1', 'row-2'])
    expect(rows.map((r) => r.id)).toEqual(['row-0', 'row-1', 'row-2'])
  })

  it('converts a legacy row to structured without changing provider or id', () => {
    const rows = rowsFromConfig(['openai', 'gemini'])
    const converted = convertFallbackRow(rows, 'row-0')
    expect(converted[0]).toMatchObject({
      id: 'row-0',
      provider: 'openai',
      legacy: false,
      has_stored_key: false,
      original_identity: null,
    })
    expect(converted[1]).toBe(rows[1])
    expect(rows[0].legacy).toBe(true)
    const structured = rowsFromConfig([{ provider: 'openai' }])
    expect(convertFallbackRow(structured, 'row-0')[0]).toBe(structured[0])
  })
})

describe('validateFallbackRows', () => {
  it('accepts an empty chain and valid entries', () => {
    expect(validateFallbackRows([])).toBeNull()
    expect(
      validateFallbackRows([
        ...rowsFromConfig(['gemini']),
        makeRow({ id: 'row-1', provider: 'openai', model_name: 'gpt-4o' }),
        makeRow({
          id: 'row-2',
          provider: 'openai-compatible',
          model_name: 'llama3',
          base_url: 'http://localhost:11434/v1',
        }),
      ]),
    ).toBeNull()
  })

  it('rejects empty and unknown providers', () => {
    expect(validateFallbackRows([makeRow({ provider: '' })])).toContain('provider')
    expect(validateFallbackRows([makeRow({ provider: '   ' })])).toContain('provider')
    expect(validateFallbackRows([makeRow({ provider: 'anthropic' })])).toContain('anthropic')
    expect(validateFallbackRows(rowsFromConfig(['other']))).toContain('other')
  })

  it('rejects duplicate identity tuples using trimmed values', () => {
    const dupStructured = [
      makeRow({ id: 'a', provider: 'openai', model_name: 'gpt-4o', base_url: 'https://x/v1' }),
      makeRow({ id: 'b', provider: ' openai ', model_name: ' gpt-4o ', base_url: ' https://x/v1 ' }),
    ]
    expect(validateFallbackRows(dupStructured)).toContain('duplicate')

    const dupLegacyStructured = [
      ...rowsFromConfig(['openai']),
      makeRow({ id: 'row-1', provider: 'openai', model_name: '', base_url: '' }),
    ]
    expect(validateFallbackRows(dupLegacyStructured)).toContain('duplicate')

    const distinctModels = [
      makeRow({ id: 'a', provider: 'openai', model_name: 'gpt-4o' }),
      makeRow({ id: 'b', provider: 'openai', model_name: 'gpt-4o-mini' }),
    ]
    expect(validateFallbackRows(distinctModels)).toBeNull()
  })
})

describe('fallbackKeyStatus', () => {
  it('reports precedence clear > draft > stored > none', () => {
    expect(
      fallbackKeyStatus(
        makeRow({ clear_api_key: true, api_key_input: 'draft', has_stored_key: true }),
      ),
    ).toBe('will-clear')
    expect(fallbackKeyStatus(makeRow({ api_key_input: ' draft ', has_stored_key: true }))).toBe(
      'will-replace',
    )
    expect(fallbackKeyStatus(makeRow({ api_key_input: '   ' }))).toBe('none')
    expect(fallbackKeyStatus(makeRow({ has_stored_key: true }))).toBe('stored')
    expect(fallbackKeyStatus(makeRow())).toBe('none')
    expect(fallbackKeyStatus(rowsFromConfig(['openai'])[0])).toBe('none')
  })
})

describe('fallbackKeyReentryWarning', () => {
  it('warns when a keyed structured row changes identity without a new key or clear', () => {
    const row = makeRow({
      has_stored_key: true,
      model_name: 'gpt-4o-mini',
      original_identity: { provider: 'openai', model_name: 'gpt-4o', base_url: '' },
    })
    expect(fallbackKeyReentryWarning(row)).not.toBe('')
    for (const changed of [
      { provider: 'gemini' },
      { base_url: 'https://other/v1' },
      { model_name: 'gpt-4o-mini' },
    ]) {
      expect(
        fallbackKeyReentryWarning(
          makeRow({
            has_stored_key: true,
            model_name: 'gpt-4o',
            original_identity: { provider: 'openai', model_name: 'gpt-4o', base_url: '' },
            ...changed,
          }),
        ),
      ).not.toBe('')
    }
  })

  it('does not warn for unchanged identity, legacy, keyless, clear, draft, or no original', () => {
    const base = makeRow({
      has_stored_key: true,
      model_name: 'gpt-4o',
      original_identity: { provider: 'openai', model_name: 'gpt-4o', base_url: '' },
    })
    expect(fallbackKeyReentryWarning(base)).toBe('')
    expect(
      fallbackKeyReentryWarning({
        ...base,
        original_identity: { provider: 'openai', model_name: 'gpt-4o', base_url: '' },
        model_name: '  gpt-4o  ',
      }),
    ).toBe('')
    expect(fallbackKeyReentryWarning({ ...base, legacy: true, provider: 'gemini' })).toBe('')
    expect(fallbackKeyReentryWarning({ ...base, has_stored_key: false })).toBe('')
    expect(
      fallbackKeyReentryWarning({ ...base, clear_api_key: true, model_name: 'other' }),
    ).toBe('')
    expect(
      fallbackKeyReentryWarning({ ...base, api_key_input: 'new', model_name: 'other' }),
    ).toBe('')
    expect(
      fallbackKeyReentryWarning({ ...base, original_identity: null, model_name: 'other' }),
    ).toBe('')
  })
})

describe('serializeFallbackEntry', () => {
  it('keeps legacy rows as plain provider strings', () => {
    const legacy = rowsFromConfig([' gemini '])[0]
    expect(serializeFallbackEntry(legacy)).toBe('gemini')
    expect(typeof serializeFallbackEntry(legacy)).toBe('string')
  })

  it('emits only non-empty trimmed structured fields and never client/response fields', () => {
    const row = makeRow({
      provider: 'openai',
      model_name: '  gpt-4o  ',
      base_url: '  https://a.example/v1  ',
      has_stored_key: true,
      original_identity: { provider: 'openai', model_name: 'gpt-4o', base_url: '' },
    })
    const entry = serializeFallbackEntry(row)
    expect(entry).toEqual({
      provider: 'openai',
      model_name: 'gpt-4o',
      base_url: 'https://a.example/v1',
    })
    const json = JSON.stringify(entry)
    expect(json).not.toContain('has_api_key')
    expect(json).not.toContain('has_stored_key')
    expect(json).not.toContain('clear_api_key')
    expect(json).not.toContain('original_identity')
    expect(json).not.toContain('api_key')
    expect(json).not.toContain('api_key_input')
  })

  it('omits empty model_name, base_url, and api_key', () => {
    const row = makeRow({ provider: 'openai', model_name: '  ', base_url: '', api_key_input: '   ' })
    const entry = serializeFallbackEntry(row)
    expect(entry).toEqual({ provider: 'openai' })
    expect(JSON.stringify(entry)).not.toContain('api_key')
  })

  it('sends only trimmed api_key when a draft exists', () => {
    const entry = serializeFallbackEntry(
      makeRow({ provider: 'openai', api_key_input: '  sk-new  ', has_stored_key: true }),
    )
    expect(entry).toEqual({ provider: 'openai', api_key: 'sk-new' })
    expect(JSON.stringify(entry)).not.toContain('clear_api_key')
  })

  it('sends only clear_api_key: true when clearing, even if a draft is present', () => {
    const entry = serializeFallbackEntry(
      makeRow({
        provider: 'openai',
        api_key_input: 'sk-new',
        clear_api_key: true,
        has_stored_key: true,
      }),
    )
    expect(entry).toEqual({ provider: 'openai', clear_api_key: true })
    const json = JSON.stringify(entry)
    expect(json).not.toContain('"api_key"')
    expect(json).not.toContain('"clear_api_key":false')
  })
})

describe('fallbackChainPatch', () => {
  const original = [
    { provider: 'openai', model_name: 'gpt-4o', base_url: 'https://a.example/v1', has_api_key: true },
    { provider: 'gemini', model_name: 'gemini-2.5-flash' },
  ]

  it('omits the key for an unchanged structured chain (order and shape preserved)', () => {
    const rows = rowsFromConfig(original)
    expect(fallbackChainPatch(rows, original)).toEqual({ include: false })
  })

  it('omits the key for an unchanged legacy-only chain', () => {
    const rows = rowsFromConfig(['gemini', 'openai'])
    expect(fallbackChainPatch(rows, ['gemini', 'openai'])).toEqual({ include: false })
    expect(fallbackChainPatch(rows, ['gemini', 'openai', 'extra']).include).toBe(true)
  })

  it('omits the key when both sides are empty or absent', () => {
    expect(fallbackChainPatch([], undefined)).toEqual({ include: false })
    expect(fallbackChainPatch([], [])).toEqual({ include: false })
    expect(fallbackChainPatch(rowsFromConfig([]), [])).toEqual({ include: false })
  })

  it('includes the full array on add, remove, reorder, and field edit', () => {
    const rows = rowsFromConfig(['gemini', 'openai'])

    const added = addFallbackRow(rows)
    added[2].provider = 'openai-compatible'
    added[2].model_name = 'llama3'
    const addPatch = fallbackChainPatch(added, ['gemini', 'openai'])
    expect(addPatch).toEqual({
      include: true,
      value: ['gemini', 'openai', { provider: 'openai-compatible', model_name: 'llama3' }],
    })

    const removed = removeFallbackRow(rows, 'row-0')
    expect(fallbackChainPatch(removed, ['gemini', 'openai'])).toEqual({
      include: true,
      value: ['openai'],
    })

    const reordered = moveFallbackRow(rows, 'row-1', -1)
    expect(fallbackChainPatch(reordered, ['gemini', 'openai'])).toEqual({
      include: true,
      value: ['openai', 'gemini'],
    })

    const structuredRows = rowsFromConfig(original)
    const edited = structuredRows.map((r) =>
      r.id === 'row-1' ? { ...r, model_name: 'gemini-2.5-pro' } : r,
    )
    expect(fallbackChainPatch(edited, original)).toEqual({
      include: true,
      value: [
        { provider: 'openai', model_name: 'gpt-4o', base_url: 'https://a.example/v1' },
        { provider: 'gemini', model_name: 'gemini-2.5-pro' },
      ],
    })
  })

  it('includes the key on legacy conversion even when fields are unchanged', () => {
    const rows = convertFallbackRow(rowsFromConfig(['openai']), 'row-0')
    expect(fallbackChainPatch(rows, ['openai'])).toEqual({
      include: true,
      value: [{ provider: 'openai' }],
    })
  })

  it('includes the key when a key is set or cleared', () => {
    const rows = rowsFromConfig(original)
    const keySet = rows.map((r) =>
      r.id === 'row-1' ? { ...r, api_key_input: '  sk-new  ' } : r,
    )
    expect(fallbackChainPatch(keySet, original)).toEqual({
      include: true,
      value: [
        { provider: 'openai', model_name: 'gpt-4o', base_url: 'https://a.example/v1' },
        { provider: 'gemini', model_name: 'gemini-2.5-flash', api_key: 'sk-new' },
      ],
    })

    const cleared = rows.map((r) =>
      r.id === 'row-0' ? { ...r, clear_api_key: true } : r,
    )
    expect(fallbackChainPatch(cleared, original)).toEqual({
      include: true,
      value: [
        {
          provider: 'openai',
          model_name: 'gpt-4o',
          base_url: 'https://a.example/v1',
          clear_api_key: true,
        },
        { provider: 'gemini', model_name: 'gemini-2.5-flash' },
      ],
    })
  })

  it('reordering keyed rows emits no api_key so the server preserves keys by tuple', () => {
    const rows = rowsFromConfig(original)
    const reordered = moveFallbackRow(rows, 'row-1', -1)
    const patch = fallbackChainPatch(reordered, original)
    expect(patch.include).toBe(true)
    expect(patch.value).toEqual([
      { provider: 'gemini', model_name: 'gemini-2.5-flash' },
      { provider: 'openai', model_name: 'gpt-4o', base_url: 'https://a.example/v1' },
    ])
    const json = JSON.stringify(patch.value)
    expect(json).not.toContain('api_key')
    expect(json).not.toContain('has_api_key')
    expect(json).not.toContain('has_stored_key')
    expect(json).not.toContain('clear_api_key')
  })

  it('never forces a key-only include from draft or clear fields on legacy rows', () => {
    const legacy = rowsFromConfig(['openai'])
    expect(legacy[0].legacy).toBe(true)
    const withDraft = [{ ...legacy[0], api_key_input: 'sk-ignored' }]
    expect(fallbackChainPatch(withDraft, ['openai'])).toEqual({ include: false })
    const withClear = [{ ...legacy[0], clear_api_key: true }]
    expect(fallbackChainPatch(withClear, ['openai'])).toEqual({ include: false })
    // A structural change still includes the array, with the row serialized as a string.
    const withProviderEdit = [{ ...legacy[0], provider: 'gemini', api_key_input: 'sk-ignored' }]
    expect(fallbackChainPatch(withProviderEdit, ['openai'])).toEqual({
      include: true,
      value: ['gemini'],
    })
  })

  it('sends [] when all rows are removed from a non-empty chain', () => {
    const originalRows = rowsFromConfig(['gemini', 'openai'])
    expect(fallbackChainPatch([], originalRows.length ? ['gemini', 'openai'] : [])).toEqual({
      include: true,
      value: [],
    })
  })

  it('does not mutate rows or originalRaw', () => {
    const raw = JSON.parse(JSON.stringify(original)) as unknown
    const rows = rowsFromConfig(original)
    fallbackChainPatch(moveFallbackRow(rows, 'row-1', -1), original)
    expect(original).toEqual(raw)
    expect(rows[0].provider).toBe('openai')
  })
})
