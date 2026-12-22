import { QueryClient } from '@tanstack/react-query'
import { afterEach, beforeEach, expect, it, vi } from 'vitest'
import { sessionState, setSessionState } from '@/lib/session-state'
import { me, stubServer } from '@/test/server'
import { get, setSessionHandler } from './client'
import { keys, meQuery } from './queries'

beforeEach(() => setSessionState('ok'))
afterEach(() => setSessionHandler(null))

it('reports a lost session instead of leaving the page', async () => {
  const handler = vi.fn()
  setSessionHandler(handler)
  const before = window.location.href
  stubServer({ 'GET /api/v1/libraries': { status: 401, json: { error: { code: 'unauthenticated', message: '' } } } })
  await expect(get('/libraries')).rejects.toMatchObject({ status: 401 })
  expect(handler).toHaveBeenCalledExactlyOnceWith('ended')
  expect(window.location.href).toBe(before)
})

it('tells an outage from a lost session', async () => {
  const handler = vi.fn()
  setSessionHandler(handler)
  stubServer({ 'GET /api/v1/libraries': { status: 503, json: { error: { code: 'auth_unavailable', message: '' } } } })
  await expect(get('/libraries')).rejects.toMatchObject({ status: 503 })
  vi.stubGlobal('fetch', () => Promise.reject(new TypeError('Failed to fetch')))
  await expect(get('/libraries')).rejects.toThrow()
  expect(handler.mock.calls).toEqual([['unreachable'], ['unreachable']])
})

it('keeps the last user on screen when the session ends', async () => {
  const qc = new QueryClient()
  stubServer({
    'GET /api/v1/auth/me': [{ json: me }, { status: 401, json: { error: { code: 'unauthenticated', message: '' } } }, { json: me }],
  })
  const read = () => qc.fetchQuery({ ...meQuery, staleTime: 0 })
  await read()
  await expect(read()).rejects.toMatchObject({ status: 401 })
  expect(qc.getQueryData(keys.me)).toEqual(me)
  expect(sessionState()).toBe('ended')
  await read()
  expect(sessionState()).toBe('ok')
})
