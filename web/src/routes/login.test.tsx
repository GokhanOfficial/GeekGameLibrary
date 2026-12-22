import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { render, screen, waitFor } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { beforeEach, describe, expect, it, vi } from 'vitest'
import { firstFlow, kratosError, me, secondFlow, stubServer } from '@/test/server'
import { LoginCard } from './login'

const START = 'GET /_auth/self-service/login/browser'
const START_2FA = 'GET /_auth/self-service/login/browser?aal=aal2'
const submitTo = (flow: string) => `POST /_auth/self-service/login?flow=${flow}`
const ME = 'GET /api/v1/auth/me'
const signedOut = { status: 401, json: { error: { code: 'unauthenticated', message: '' } } }
const app = {
  'GET /api/v1/auth/config': { json: { kratosPublicUrl: '/_auth', portalSettingsUrl: null, inviteSignup: true } },
  [ME]: [signedOut, { json: me }],
}
const accepted = { json: { session: { active: true } } }

function open() {
  const onSignedIn = vi.fn()
  const qc = new QueryClient({ defaultOptions: { queries: { retry: false } } })
  render(
    <QueryClientProvider client={qc}>
      <LoginCard onSignedIn={onSignedIn} />
    </QueryClientProvider>,
  )
  return { onSignedIn, user: userEvent.setup() }
}

type User = ReturnType<typeof userEvent.setup>

async function usePassword(user: User, password = 'correct horse') {
  await user.click(await screen.findByRole('tab', { name: 'Password' }))
  await user.type(screen.getByRole('textbox'), 'deniz')
  await user.type(document.querySelector('input[type=password]')!, `${password}{Enter}`)
}

const bytes = (text: string) => new TextEncoder().encode(text).buffer
const assertion = {
  id: 'cred',
  rawId: bytes('cred'),
  type: 'public-key',
  response: { authenticatorData: bytes('a'), clientDataJSON: bytes('c'), signature: bytes('s'), userHandle: bytes('u') },
}
let getCredential: ReturnType<typeof vi.fn>

beforeEach(() => {
  getCredential = vi.fn().mockResolvedValue(assertion)
  vi.stubGlobal('PublicKeyCredential', class {})
  Object.defineProperty(navigator, 'credentials', { configurable: true, value: { get: getCredential } })
})

describe('first step', () => {
  it('opens on the passkey tab and signs in with a passkey', async () => {
    const server = stubServer({ ...app, [START]: { json: firstFlow('f1') }, [submitTo('f1')]: accepted })
    const { user, onSignedIn } = open()

    expect(await screen.findByRole('tab', { name: 'Passkey' })).toHaveAttribute('aria-selected', 'true')
    expect(server.sent(START).init).toMatchObject({ credentials: 'include', headers: { Accept: 'application/json' } })
    expect(getCredential).not.toHaveBeenCalled()

    await user.click(screen.getByRole('button', { name: /passkey/i }))
    await waitFor(() => expect(onSignedIn).toHaveBeenCalledOnce())
    const { body } = server.sent(submitTo('f1'))
    expect(body).toMatchObject({ method: 'passkey', csrf_token: 'csrf-f1' })
    expect(JSON.parse(body!.passkey_login as string)).toMatchObject({ id: 'cred', response: { signature: 'cw' } })
  })

  it('reports a cancelled passkey prompt and stays usable', async () => {
    getCredential.mockRejectedValueOnce(new DOMException('no', 'NotAllowedError'))
    const server = stubServer({ ...app, [START]: { json: firstFlow('f1') }, [submitTo('f1')]: accepted })
    const { user, onSignedIn } = open()
    const button = await screen.findByRole('button', { name: /passkey/i })
    await user.click(button)
    expect(await screen.findByRole('alert')).toBeVisible()
    expect(server.count(submitTo('f1'))).toBe(0)
    await user.click(button)
    await waitFor(() => expect(onSignedIn).toHaveBeenCalledOnce())
  })

  it('shows only the password form without passkey support', async () => {
    vi.stubGlobal('PublicKeyCredential', undefined)
    stubServer({ ...app, [START]: { json: firstFlow('f1') } })
    open()
    expect(await screen.findByRole('textbox')).toBeVisible()
    expect(screen.queryByRole('tab')).toBeNull()
  })

  it('signs in with a password', async () => {
    const server = stubServer({ ...app, [START]: { json: firstFlow('f1') }, [submitTo('f1')]: accepted })
    const { user, onSignedIn } = open()
    await usePassword(user)
    await waitFor(() => expect(onSignedIn).toHaveBeenCalledOnce())
    expect(server.sent(submitTo('f1')).body).toEqual({
      method: 'password',
      identifier: 'deniz',
      password: 'correct horse',
      csrf_token: 'csrf-f1',
    })
  })

  it('shows a wrong password in the card, in our own words', async () => {
    stubServer({ ...app, [START]: { json: firstFlow('f1') }, [submitTo('f1')]: { status: 400, json: firstFlow('f1', 4000006) } })
    const { user, onSignedIn } = open()
    await usePassword(user, 'nope')
    const alert = await screen.findByRole('alert')
    expect(alert).not.toHaveTextContent('raw kratos text')
    expect(alert.textContent).not.toMatch(/kratos\./)
    expect(screen.getByRole('textbox')).toHaveValue('deniz')
    expect(onSignedIn).not.toHaveBeenCalled()
  })

  it('says so when the account is switched off', async () => {
    stubServer({ ...app, [START]: { json: firstFlow('f1') }, [submitTo('f1')]: kratosError(401) })
    const { user } = open()
    await usePassword(user)
    expect(await screen.findByRole('alert')).toHaveTextContent(/disabled/i)
  })
})

describe('expired flows', () => {
  it.each([
    ['410', kratosError(410, 'self_service_flow_expired')],
    ['404', kratosError(404)],
  ])('renews the flow and submits the password again after %s', async (_status, gone) => {
    const server = stubServer({
      ...app,
      [START]: [{ json: firstFlow('f1') }, { json: firstFlow('f2') }],
      [submitTo('f1')]: gone,
      [submitTo('f2')]: accepted,
    })
    const { user, onSignedIn } = open()
    await usePassword(user)
    await waitFor(() => expect(onSignedIn).toHaveBeenCalledOnce())
    expect(server.sent(submitTo('f2')).body).toMatchObject({ identifier: 'deniz', password: 'correct horse', csrf_token: 'csrf-f2' })
    expect(screen.queryByRole('alert')).toBeNull()
  })

  it('renews before submitting when the flow is known to have run out', async () => {
    const server = stubServer({
      ...app,
      [START]: [{ json: firstFlow('f1', undefined, -1000) }, { json: firstFlow('f2') }],
      [submitTo('f2')]: accepted,
    })
    const { user, onSignedIn } = open()
    await usePassword(user)
    await waitFor(() => expect(onSignedIn).toHaveBeenCalledOnce())
    expect(server.count(START)).toBe(2)
  })

  it('gives up after one renewal', async () => {
    const server = stubServer({
      ...app,
      [START]: [{ json: firstFlow('f1') }, { json: firstFlow('f2') }],
      [submitTo('f1')]: kratosError(410, 'self_service_flow_expired'),
      [submitTo('f2')]: kratosError(410, 'self_service_flow_expired'),
    })
    const { user, onSignedIn } = open()
    await usePassword(user)
    expect(await screen.findByRole('alert')).toBeVisible()
    expect(server.count(submitTo('f2'))).toBe(1)
    expect(onSignedIn).not.toHaveBeenCalled()
  })

  it('asks for the passkey again, signing the new challenge', async () => {
    stubServer({
      ...app,
      [START]: [{ json: firstFlow('f1') }, { json: firstFlow('f2') }],
      [submitTo('f1')]: kratosError(410, 'self_service_flow_expired'),
      [submitTo('f2')]: accepted,
    })
    const { user, onSignedIn } = open()
    await user.click(await screen.findByRole('button', { name: /passkey/i }))
    expect(await screen.findByRole('alert')).toBeVisible()
    expect(onSignedIn).not.toHaveBeenCalled()
    await user.click(screen.getByRole('button', { name: /passkey/i }))
    await waitFor(() => expect(onSignedIn).toHaveBeenCalledOnce())
    const challenge = getCredential.mock.calls[1]![0].publicKey.challenge as ArrayBuffer
    expect(new TextDecoder().decode(challenge)).toBe('f2')
  })
})

describe('second step', () => {
  const needsSecond = {
    status: 422,
    json: { error: { id: 'browser_location_change_required' }, redirect_browser_to: 'https://id.example.com/self-service/login/browser?aal=aal2' },
  }

  it('asks for the authenticator code', async () => {
    const server = stubServer({
      ...app,
      [START]: { json: firstFlow('f1') },
      [submitTo('f1')]: needsSecond,
      [START_2FA]: { json: secondFlow('s1') },
      [submitTo('s1')]: [{ status: 400, json: secondFlow('s1', 4000008) }, accepted],
    })
    const { user, onSignedIn } = open()
    await usePassword(user)
    const code = await screen.findByRole('textbox')
    await waitFor(() => expect(code).toHaveAttribute('name', 'totp'))
    await user.type(code, '000000{Enter}')
    expect(await screen.findByRole('alert')).toBeVisible()
    expect(onSignedIn).not.toHaveBeenCalled()
    await user.clear(screen.getByRole('textbox'))
    await user.type(screen.getByRole('textbox'), '123 456{Enter}')
    await waitFor(() => expect(onSignedIn).toHaveBeenCalledOnce())
    expect(server.sent(submitTo('s1'), 1).body).toMatchObject({ method: 'totp', totp_code: '123456' })
  })

  it('accepts a recovery code, also when the app is what asks for the second step', async () => {
    const server = stubServer({
      ...app,
      [ME]: [signedOut, { status: 403, json: { error: { code: 'second_factor_required', message: '' } } }, { json: me }],
      [START]: { json: firstFlow('f1') },
      [submitTo('f1')]: accepted,
      [START_2FA]: { json: secondFlow('s1') },
      [submitTo('s1')]: accepted,
    })
    const { user, onSignedIn } = open()
    await usePassword(user)
    await user.click(await screen.findByRole('button', { name: /recovery code/i }))
    await user.type(screen.getByRole('textbox'), 'abcd1234{Enter}')
    await waitFor(() => expect(onSignedIn).toHaveBeenCalledOnce())
    expect(server.sent(submitTo('s1')).body).toMatchObject({ method: 'lookup_secret', lookup_secret: 'abcd1234' })
  })
})

describe('refused accounts and outages', () => {
  it.each(['account_disabled', 'account_link_conflict'])('explains %s and offers another account', async (code) => {
    const server = stubServer({
      ...app,
      [ME]: [{ status: 403, json: { error: { code, message: 'raw' } } }, signedOut],
      'GET /_auth/self-service/logout/browser': { json: { logout_token: 'lt' } },
      'POST /api/v1/auth/logout': { status: 204 },
      'GET /_auth/self-service/logout?token=lt': { status: 204 },
      [START]: { json: firstFlow('f1') },
    })
    const { user } = open()
    expect(await screen.findByRole('alert')).toBeVisible()
    await user.click(screen.getByRole('button'))
    expect(await screen.findByRole('tab', { name: 'Passkey' })).toBeVisible()
    expect(server.count('GET /_auth/self-service/logout?token=lt')).toBe(1)
  })

  it('offers a retry when Kratos is unreachable', async () => {
    stubServer({ ...app, [START]: [kratosError(503), { json: firstFlow('f1') }] })
    const { user } = open()
    expect(await screen.findByRole('alert')).toBeVisible()
    await user.click(screen.getByRole('button'))
    expect(await screen.findByRole('tab', { name: 'Passkey' })).toBeVisible()
  })
})
