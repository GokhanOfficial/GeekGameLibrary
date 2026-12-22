import { describe, expect, it, vi } from 'vitest'
import { firstFlow, kratosError, stubServer } from '@/test/server'
import { endKratosSession, startFlow, submitFlow } from './kratos'

const CENTRAL = 'https://id.example.com'

describe('endKratosSession', () => {
  it('drops the session from the backend before Kratos ends it', async () => {
    const order: string[] = []
    const step = (name: string, answer: { status?: number; json?: unknown }) => () => (order.push(name), answer)
    stubServer({
      [`GET ${CENTRAL}/self-service/logout/browser`]: step('token', { json: { logout_token: 'a/b' } }),
      [`GET ${CENTRAL}/self-service/logout?token=a%2Fb`]: step('kratos', { status: 204 }),
    })
    await endKratosSession(CENTRAL, async () => void order.push('backend'))
    expect(order).toEqual(['token', 'backend', 'kratos'])
  })

  it('is done when there is no session', async () => {
    const before = vi.fn()
    stubServer({ [`GET ${CENTRAL}/self-service/logout/browser`]: kratosError(401, 'session_inactive') })
    await endKratosSession(CENTRAL, before)
    expect(before).not.toHaveBeenCalled()
  })

  it('fails when Kratos does not end the session', async () => {
    stubServer({
      'GET /_auth/self-service/logout/browser': { json: { logout_token: 't' } },
      'GET /_auth/self-service/logout?token=t': kratosError(500),
    })
    await expect(endKratosSession('/_auth')).rejects.toMatchObject({ code: 'auth_unavailable' })
  })
})

describe('flows', () => {
  it('never posts to a host named by the flow', async () => {
    const flow = firstFlow('f1')
    flow.ui.action = 'https://evil.example.net/self-service/login?flow=f1'
    const server = stubServer({ 'POST /_auth/self-service/login?flow=f1': { json: {} } })
    await submitFlow('/_auth', flow, { method: 'password' })
    expect(server.calls).toHaveLength(1)
  })

  it.each([
    [kratosError(410, 'self_service_flow_expired'), 'flow_expired'],
    [kratosError(403, 'security_csrf_violation'), 'flow_expired'],
    [kratosError(429), 'rate_limited'],
    [kratosError(502), 'auth_unavailable'],
    [kratosError(400, 'session_already_available'), 'session_already_available'],
    [{ status: 429, json: { error: { code: 'rate_limited', message: '' } } }, 'rate_limited'],
  ])('maps an error reply to a local code (%#)', async (answer, code) => {
    stubServer({ 'GET /_auth/self-service/login/browser': answer })
    await expect(startFlow('/_auth', 'login')).rejects.toMatchObject({ code, message: '' })
  })
})
