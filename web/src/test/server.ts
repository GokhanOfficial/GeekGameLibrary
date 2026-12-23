import { vi } from 'vitest'
import type { KratosFlow, KratosMessage, KratosNode } from '@/api/kratos'

export type Call = { method: string; path: string; body: Record<string, unknown> | null; init: RequestInit }
type Answer = { status?: number; json?: unknown; headers?: Record<string, string> }
type Handler = Answer | ((call: Call) => Answer | Promise<Answer>)

/**
 * Replaces fetch. Each route ("METHOD /path?query") answers with its list in
 * order and repeats the last entry; a request without a route fails the test.
 */
export function stubServer(routes: Record<string, Handler | Handler[]>) {
  const calls: Call[] = []
  const used = new Map<string, number>()
  vi.stubGlobal('fetch', async (input: string, init: RequestInit = {}) => {
    const method = init.method ?? 'GET'
    const call: Call = { method, path: input, body: typeof init.body === 'string' ? JSON.parse(init.body) : null, init }
    calls.push(call)
    const key = `${method} ${input}`
    const route = routes[key]
    if (!route) throw new Error(`unexpected request: ${key}`)
    const list = Array.isArray(route) ? route : [route]
    const n = used.get(key) ?? 0
    used.set(key, n + 1)
    const handler = list[Math.min(n, list.length - 1)]!
    const { status = 200, json, headers = {} } = typeof handler === 'function' ? await handler(call) : handler
    return new Response(json === undefined ? null : JSON.stringify(json), { status, headers: { 'Content-Type': 'application/json', ...headers } })
  })
  return {
    calls,
    count: (key: string) => used.get(key) ?? 0, 
    /** The nth request to a route; fails when there was none. */
    sent: (key: string, nth = 0): Call => {
      const call = calls.filter((c) => `${c.method} ${c.path}` === key)[nth]
      if (!call) throw new Error(`no request ${nth} to ${key}`)
      return call
    },
  }
}

const node = (group: string, name: string, type: string, value?: unknown): KratosNode => ({
  type: 'input',
  group,
  attributes: { name, type, value },
  messages: [],
})

const error = (id: number): KratosMessage => ({ id, type: 'error', text: `raw kratos text ${id}` })

function flow(id: string, nodes: KratosNode[], errorId?: number, expiresIn = 3_600_000): KratosFlow {
  return {
    id,
    expires_at: new Date(Date.now() + expiresIn).toISOString(),
    ui: {
      // Kratos names its own public URL here; the client must keep to its base.
      action: `https://id.example.com/self-service/login?flow=${id}`,
      nodes: [node('default', 'csrf_token', 'hidden', `csrf-${id}`), ...nodes],
      messages: errorId ? [error(errorId)] : [],
    },
  }
}

export const firstFlow = (id: string, errorId?: number, expiresIn?: number) =>
  flow(
    id,
    [
      node('default', 'identifier', 'text', ''),
      node('passkey', 'passkey_challenge', 'hidden', JSON.stringify({ publicKey: { challenge: btoa(id).replace(/=+$/, ''), rpId: 'example.com' } })),
      node('password', 'password', 'password'),
    ],
    errorId,
    expiresIn,
  )

export const secondFlow = (id: string, errorId?: number) =>
  flow(id, [node('totp', 'totp_code', 'text', ''), node('lookup_secret', 'lookup_secret', 'text', '')], errorId)

export const kratosError = (status: number, id?: string): Answer => ({ status, json: { error: { id, code: status, message: 'raw kratos text' } } })

export const me = {
  user: { id: 1, username: 'deniz', displayName: 'Deniz', role: 'user' },
  csrfToken: 'csrf-app',
}
