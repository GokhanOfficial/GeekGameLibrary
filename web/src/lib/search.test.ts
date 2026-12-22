import { expect, it } from 'vitest'
import { internalPath } from './search'

it.each(['/settings', '/library/all?q=a#top', '/invite/abc'])('keeps the internal path %s', (path) => {
  expect(internalPath(path)).toBe(path)
})

it.each(['https://evil.example.net/', '//evil.example.net', '/\\evil.example.net', '/x/..//evil.example.net', 'javascript:alert(1)', '/login?redirect=/', '/', '', 7, undefined])(
  'rejects %s',
  (raw) => {
    expect(internalPath(raw)).toBeNull()
  },
)
