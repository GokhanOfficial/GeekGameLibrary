// Mock of the Kratos flows the SPA uses, served under /_auth.
// Sign in with any name and password. Password "wrong" is refused; name "2fa"
// asks for the second factor (code 123456, recovery code "backup1").
import type { KratosMessage, KratosNode, KratosSession } from '../kratos'
import { type Body, type Result } from './http'

type Deps = { signedIn: () => boolean; setSession: (v: boolean) => void }

const HOUR = 3_600_000
const input = (group: string, name: string, type: string, value?: unknown, extra: Partial<KratosNode> = {}): KratosNode => ({
  type: 'input',
  group,
  attributes: { name, type, value },
  messages: [],
  ...extra,
})
const failure = (id: number): KratosMessage => ({ id, type: 'error', text: 'mock' })
const kratosError = (status: number, id: string): Result => ({ status, json: { error: { id, code: status } } })
const challenge = JSON.stringify({ publicKey: { challenge: 'bW9jay1jaGFsbGVuZ2U', timeout: 60_000, rpId: 'localhost', userVerification: 'preferred' } })
const creation = JSON.stringify({
  publicKey: {
    challenge: 'bW9jay1jaGFsbGVuZ2U',
    rp: { id: 'localhost', name: 'GeekGameLibrary' },
    user: { id: 'bW9jaw', name: 'deniz@example.com', displayName: 'deniz@example.com' },
    pubKeyCredParams: [{ type: 'public-key', alg: -7 }, { type: 'public-key', alg: -257 }],
  },
})

export function kratosMock({ signedIn, setSession }: Deps) {
  let flows = 0
  let awaitingSecond = false
  let totp = false
  let recovery: string[] | null = null
  let shown: string[] | null = null
  const passkeys = [{ id: 'aa01', name: 'Demo laptop', added: new Date(Date.now() - 200 * HOUR).toISOString() }]
  const session = (id: string, hours: number, agent: string): KratosSession => ({
    id,
    active: true,
    authenticated_at: new Date(Date.now() - hours * HOUR).toISOString(),
    devices: [{ user_agent: agent }],
  })
  let others = [
    session('s2', 140, 'Mozilla/5.0 (Android 15; Mobile; rv:132.0) Gecko/132.0 Firefox/132.0'),
    session('s3', 480, 'Mozilla/5.0 (Macintosh; Intel Mac OS X 10_15_7) AppleWebKit/605.1.15 (KHTML, like Gecko) Version/18.0 Safari/605.1.15'),
  ]

  const flow = (kind: 'login' | 'settings', nodes: KratosNode[], messages: KratosMessage[] = []) => {
    const id = `mock-${++flows}`
    return {
      id,
      expires_at: new Date(Date.now() + HOUR).toISOString(),
      ui: { action: `${location.origin}/_auth/self-service/${kind}?flow=${id}`, nodes: [input('default', 'csrf_token', 'hidden', 'mock'), ...nodes], messages },
    }
  }
  const loginFlow = (messages?: KratosMessage[], refresh = false) =>
    flow(
      'login',
      [
        input('default', 'identifier', refresh ? 'hidden' : 'text', refresh ? 'deniz' : ''),
        input('passkey', 'passkey_challenge', 'hidden', challenge),
        input('password', 'password', 'password'),
      ],
      messages,
    )
  const secondFlow = (messages?: KratosMessage[]) =>
    flow('login', [input('totp', 'totp_code', 'text'), input('lookup_secret', 'lookup_secret', 'text')], messages)
  const settingsFlow = (messages?: KratosMessage[]) =>
    flow(
      'settings',
      [
        input('password', 'password', 'password'),
        input('passkey', 'passkey_create_data', 'hidden', creation),
        ...passkeys.map((p) =>
          input('passkey', 'passkey_remove', 'submit', p.id, {
            meta: { label: { id: 1050020, type: 'info', text: 'Remove', context: { display_name: p.name, added_at: p.added } } },
          }),
        ),
        ...(totp
          ? [input('totp', 'totp_unlink', 'submit', 'true')]
          : [
              { type: 'text', group: 'totp', attributes: { id: 'totp_secret_key', text: { id: 1050006, type: 'info', text: 'MOCKSECRETKEY234' } }, messages: [] },
              input('totp', 'totp_code', 'text'),
            ]),
        ...(shown
          ? [
              {
                type: 'text',
                group: 'lookup_secret',
                attributes: { id: 'lookup_secret_codes', text: { id: 1050015, type: 'info', text: '', context: { secrets: shown.map((secret) => ({ context: { secret } })) } } },
                messages: [],
              },
              ...(recovery ? [] : [input('lookup_secret', 'lookup_secret_confirm', 'submit', 'true')]),
            ]
          : []),
        input('lookup_secret', 'lookup_secret_regenerate', 'submit', 'true'),
        ...(recovery ? [input('lookup_secret', 'lookup_secret_reveal', 'submit', 'true'), input('lookup_secret', 'lookup_secret_disable', 'submit', 'true')] : []),
      ],
      messages,
    )

  const login = (body: Body): Result => {
    if (body.method === 'password' && body.password === 'wrong') return { status: 400, json: loginFlow([failure(4000006)]) }
    if (body.method === 'password' && body.identifier === '2fa') {
      awaitingSecond = true
      return { status: 422, json: { error: { id: 'browser_location_change_required' }, redirect_browser_to: `${location.origin}/_auth/self-service/login/browser?aal=aal2` } }
    }
    if (body.method === 'totp' && body.totp_code !== '123456') return { status: 400, json: secondFlow([failure(4000008)]) }
    if (body.method === 'lookup_secret' && body.lookup_secret !== 'backup1') return { status: 400, json: secondFlow([failure(4000016)]) }
    awaitingSecond = false
    setSession(true)
    return { json: { session: { active: true } } }
  }

  const change = (body: Body): Result => {
    if (body.method === 'password') {
      const short = String(body.password ?? '').length < 10
      return short
        ? { status: 400, json: settingsFlow([{ ...failure(4000032), context: { min_length: 10 } }]) }
        : { json: settingsFlow() }
    }
    if (body.method === 'totp') {
      if (!body.totp_unlink && body.totp_code !== '123456') return { status: 400, json: settingsFlow([failure(4000008)]) }
      totp = !body.totp_unlink
    }
    if (body.method === 'passkey') {
      if (body.passkey_remove) passkeys.splice(passkeys.findIndex((p) => p.id === body.passkey_remove), 1)
      else passkeys.push({ id: `aa${passkeys.length + 10}`, name: 'New passkey', added: new Date().toISOString() })
    }
    if (body.method === 'lookup_secret') {
      if (body.lookup_secret_regenerate) {
        recovery = null
        shown = Array.from({ length: 12 }, () => Math.random().toString(36).slice(2, 10))
      } else if (body.lookup_secret_confirm) {
        recovery = shown
        shown = null
      } else if (body.lookup_secret_reveal) shown = recovery
      else if (body.lookup_secret_disable) recovery = shown = null
    }
    return { json: settingsFlow() }
  }

  return (method: string, path: string, query: URLSearchParams, body: Body): Result => {
    const route = `${method} ${path}`
    if (route === 'GET /self-service/login/browser') {
      if (query.get('aal') === 'aal2') return awaitingSecond ? { json: secondFlow() } : kratosError(401, 'session_aal1_required')
      if (query.get('refresh') === 'true') return { json: loginFlow(undefined, true) }
      return signedIn() ? kratosError(400, 'session_already_available') : { json: loginFlow() }
    }
    if (route === 'POST /self-service/login') return login(body)
    if (!signedIn() && !awaitingSecond) return kratosError(401, 'session_inactive')
    switch (route) {
      case 'GET /self-service/settings/browser':
        return { json: settingsFlow() }
      case 'POST /self-service/settings':
        return change(body)
      case 'GET /self-service/logout/browser':
        return { json: { logout_token: 'mock' } }
      case 'GET /self-service/logout':
        awaitingSecond = false
        setSession(false)
        return { status: 204 }
      case 'GET /sessions/whoami':
        return { json: session('s1', 0.1, navigator.userAgent) }
      case 'GET /sessions':
        return { json: others }
      case 'DELETE /sessions':
        others = []
        return { json: { count: 2 } }
    }
    if (method === 'DELETE' && path.startsWith('/sessions/')) {
      others = others.filter((s) => s.id !== path.slice('/sessions/'.length))
      return { status: 204 }
    }
    return { status: 404, json: { error: { code: 404 } } }
  }
}
