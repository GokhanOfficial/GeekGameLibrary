import { expect, it } from 'vitest'
import settingsSource from '../../../internal/settings/settings.go?raw'
import en from './locales/en.json'
import tr from './locales/tr.json'

const paths = (node: unknown, prefix = ''): string[] =>
  typeof node === 'object' && node !== null ? Object.entries(node).flatMap(([k, v]) => paths(v, `${prefix}${k}.`)) : [prefix]

// Plural forms differ per language, so only the part before the suffix counts.
const keysOf = (locale: unknown) => [...new Set(paths(locale).map((p) => p.replace(/_(one|other)\.$/, '.')))].sort()

it('English and Turkish cover the same texts', () => {
  expect(keysOf(tr)).toEqual(keysOf(en))
})

it('describes every runtime setting the server reports', () => {
  const keys = [...settingsSource.matchAll(/^\s*Key\w+\s*=\s*"([^"]+)"/gm)].map((m) => m[1]!)
  expect(keys).toContain('giveaway.sources')
  const text = (locale: unknown, path: string) =>
    path.split('.').reduce<unknown>((node, key) => (node as Record<string, unknown> | undefined)?.[key], locale)
  for (const [name, locale] of Object.entries({ en, tr })) {
    for (const key of keys) {
      for (const part of ['label', 'desc']) {
        expect(text(locale.admin.settings.keys, `${key}.${part}`), `${name}: ${key}.${part}`).toEqual(expect.stringMatching(/\S/))
      }
    }
  }
})
