import { describe, expect, it } from 'vitest'
import { act, renderHook } from '@testing-library/react'
import i18n from '@/i18n'
import { ApiError } from '@/api/client'
import { accountCode, accountProblem, needsAction } from '@/lib/accounts'
import { errorText, syncErrorText } from '@/lib/errors'
import { formatCountdown, formatDuration, formatPlaytime } from '@/lib/format'
import { byClaimOrder, destinationStore, isActive, isMissing, isOwned, otherOwners, timeLeft } from '@/lib/giveaways'
import { initialOf, railInitials, railLabel, gameColor } from '@/lib/members'
import { linkCodeMessage } from '@/lib/link-errors'
import { internalPath, stringifySearch, validateLibrarySearch, validateAccountsSearch } from '@/lib/search'
import { setSessionState, useSessionState } from '@/lib/session-state'
import { trLocative, trPossessive } from '@/lib/turkish'
import type { Giveaway, StoreAccount } from '@/api/types'

const t = i18n.t.bind(i18n)
const account = (patch: Partial<StoreAccount> = {}): StoreAccount => ({
  id: 1, store: 'steam', displayName: 'Player', status: 'ok', statusCode: null, lastError: null,
  lastSyncAt: null, lastSuccessAt: null, syncing: false, itemCount: 0, manualSyncAvailableAt: null,
  hasOwnApiKey: false, ...patch,
})
const giveaway = (patch: Partial<Giveaway> = {}): Giveaway => ({
  id: 1, source: 'epic', redeemStore: 'epic', requires: null, title: 'Game', shop: { id: null, name: 'Epic Games Store', store: 'epic' },
  url: 'https://example.com/claim', detailsUrl: 'https://example.com/details', mature: false, publishedAt: 10, expiresAt: 100,
  note: null, games: [{ itadId: null, title: 'Game', type: null, drmFree: false, boxart: null, banner: null, gameId: 1, ownedByMe: false, owners: [] }], ...patch,
})

describe('account and error messages', () => {
  it('prefers a detailed account status code and flags unhealthy states', () => {
    const a = account({ status: 'warning', statusCode: 'private_profile' })
    expect(accountCode(a)).toBe('private_profile')
    expect(needsAction(a)).toBe(true)
    expect(accountProblem(t, a)?.title).toBe(t('accounts.codes.private_profile.title'))
    expect(accountProblem(t, account())).toBeNull()
  })
  it('maps known API errors locally and handles the sync cooldown specially', () => {
    const err = new ApiError(429, 'sync_cooldown', 'safe')
    expect(errorText(t, err)).toBe(t('errors.sync_cooldown'))
    expect(syncErrorText(t, err)).toBe(t('errors.sync_cooldown'))
    expect(errorText(t, new Error('unsafe'))).toBe(t('errors.network'))
    expect(linkCodeMessage(t, 'invalid_input', 'epic', 'authorization_code')).toBe(t('accounts.link.hint.authorization_code.invalid'))
  })
})

describe('formatting and Turkish text helpers', () => {
  it('formats playtime, durations and countdown boundaries', () => {
    expect(formatPlaytime(null, t, 'en')).toBeNull()
    expect(formatPlaytime(61, t, 'en')).toBe(t('time.hours', { count: 1, formatted: '1' }))
    expect(formatDuration(90, t, 'en')).toBe(t('time.minutes', { count: 2 }))
    expect(formatDuration(5400, t, 'en')).toBe(t('time.hours', { count: 1.5, formatted: '1.5' }))
    expect(formatCountdown(-1)).toBe('0:00')
    expect(formatCountdown(61_001)).toBe('1:02')
  })
  it('chooses Turkish locative and count suffixes, including ambiguous names', () => {
    expect(trLocative('Ayşe')).toBe('de')
    expect(trLocative('Mert')).toBe('te')
    expect(trLocative('')).toBeNull()
    expect([1, 2, 3, 10, 20, 100].map(trPossessive)).toEqual(["i", "si", "ü", "u", "si", "ü"])
  })
})

describe('giveaway and member helpers', () => {
  it('computes ownership, active state, destination and claim order', () => {
    const owned = giveaway({ id: 2, expiresAt: null, games: [{ ...giveaway().games[0]!, ownedByMe: true }] })
    expect(isMissing(giveaway())).toBe(true)
    expect(isOwned(owned)).toBe(true)
    expect(isActive(giveaway(), 100_000)).toBe(false)
    expect(destinationStore(giveaway())).toBe('epic')
    expect(byClaimOrder(giveaway(), owned)).toBeLessThan(0)
    expect(timeLeft(200, 100_000)).toEqual({ unit: 'minutes', count: 1, soon: true })
    expect(otherOwners([{ ...giveaway().games[0]!, owners: [{ userId: 7, displayName: 'A', avatarHue: 2 }, { userId: 7, displayName: 'A', avatarHue: 2 }] }], 1)).toHaveLength(1)
  })
  it('creates stable member initials, labels and colors', () => {
    expect(initialOf('  deniz')).toBe('D')
    expect(railInitials('Friday Night Club')).toBe('FN')
    expect(railInitials('  ')).toBe('?')
    expect(railLabel('Friday Night')).toBe('Friday')
    expect(gameColor(42)).toBe(gameColor(42))
  })
})

describe('search and session state', () => {
  it('sanitizes URL values and rejects external login redirects', () => {
    expect(validateLibrarySearch({ own: 'missing', stores: 'steam,bogus', owners: '2,-1', q: '  cats  ', sort: 'recent' })).toEqual({ own: 'missing', stores: ['steam'], owners: [2], q: 'cats', sort: 'recent' })
    expect(validateAccountsSearch({ link: 'epic', error: 'bad-code!', fix: '3' })).toEqual({ fix: 3, link: 'epic' })
    expect(internalPath('/l/me?q=a#game')).toBe('/l/me?q=a#game')
    expect(internalPath('//evil.example.com')).toBeNull()
    expect(internalPath('/login')).toBeNull()
    expect(stringifySearch({ stores: ['steam', 'gog'], blank: '', page: 0 })).toBe('?stores=steam%2Cgog&page=0')
  })
  it('notifies subscribers only when the session state changes', () => {
    const { result } = renderHook(() => useSessionState())
    expect(result.current).toBe('ok')
    act(() => setSessionState('unreachable'))
    expect(result.current).toBe('unreachable')
    act(() => setSessionState('ok'))
    expect(result.current).toBe('ok')
  })
})
