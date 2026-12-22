import { expect, it } from 'vitest'
import en from './locales/en.json'
import tr from './locales/tr.json'

const paths = (node: unknown, prefix = ''): string[] =>
  typeof node === 'object' && node !== null ? Object.entries(node).flatMap(([k, v]) => paths(v, `${prefix}${k}.`)) : [prefix]

// Plural forms differ per language, so only the part before the suffix counts.
const keysOf = (locale: unknown) => [...new Set(paths(locale).map((p) => p.replace(/_(one|other)\.$/, '.')))].sort()

it('English and Turkish cover the same texts', () => {
  expect(keysOf(tr)).toEqual(keysOf(en))
})
