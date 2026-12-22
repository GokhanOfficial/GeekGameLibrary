// Mock routes for groups, invites, admin, sessions and account linking.
// State lives in memory for the page's lifetime; the in-browser shim in index.ts mounts these routes.
//
// Demo hints (mock only):
// - Paste flows accept: Epic = 32 hex characters or JSON containing "authorizationCode";
//   GOG = a URL containing "code="; Amazon = a URL containing "authorization_code=".
//   Include "expired" or "taken" anywhere in the input to simulate link_expired / account_linked_elsewhere.
// - Steam's redirect flow returns to /accounts?linked=steam (or ?error=account_linked_elsewhere with ?mock=steamfail).
// - Steam API key: any 32 hex characters; one starting with 0000 is rejected.
import type {
  AdminSettings,
  AdminSyncAccount,
  AdminUser,
  Group,
  GroupJoinRequest,
  GroupMember,
  Invite,
  InviteKind,
  InviteKindFilter,
  InviteStatus,
  LinkStart,
  Store,
  StoreAccount,
  User,
} from '../types'
import { MOCK_MEMBERS, MOCK_OTHER_ACCOUNTS, ME_ID, type MockGroup } from './fixtures'
import { DAY, HOUR, fail, noContent, notFound, randomToken, type Route } from './http'

type InviteRecord = {
  id: number
  token: string
  maxUses: number
  useCount: number
  expiresAt: string
  revokedAt: string | null
  createdAt: string
  createdBy: string
  /** Instance invites create accounts; group invites add the newcomer to `groupId`. */
  kind: InviteKind
  groupId: number | null
  groupName: string | null
}

type Deps = {
  me: User
  groups: MockGroup[]
  accounts: StoreAccount[]
  flag: string
  /** Starts the fake "syncing" phase of an account. */
  simulateSync: (account: StoreAccount) => void
  nextAccountId: () => number
}

const STEAM_PENDING_KEY = 'ggl.mock.pendingSteam'

const LINK_URL: Record<Exclude<Store, 'steam'>, { url: string; hint: string }> = {
  epic: { url: 'https://www.epicgames.com/id/login', hint: 'epic.authorization_code' },
  gog: { url: 'https://auth.gog.com/auth', hint: 'gog.redirect_url' },
  amazon: { url: 'https://www.amazon.com/ap/signin', hint: 'amazon.redirect_url' },
}

const userOf = (id: number) => MOCK_MEMBERS.find((m) => m.id === id)
const iso = (ms: number) => new Date(ms).toISOString()

function inviteStatus(inv: InviteRecord, now: number): InviteStatus {
  if (inv.revokedAt) return 'revoked'
  if (inv.useCount >= inv.maxUses) return 'used'
  if (Date.parse(inv.expiresAt) <= now) return 'expired'
  return 'active'
}

function toInvite(inv: InviteRecord): Invite {
  return {
    id: inv.id,
    status: inviteStatus(inv, Date.now()),
    maxUses: inv.maxUses,
    useCount: inv.useCount,
    expiresAt: inv.expiresAt,
    revokedAt: inv.revokedAt,
    createdAt: inv.createdAt,
    createdBy: inv.createdBy,
    kind: inv.kind,
    groupId: inv.groupId,
    groupName: inv.groupName,
  }
}

/** Parses "12h", "90m" or "1h30m" into minutes; null when malformed. */
function durationMinutes(value: string): number | null {
  const parts = [...value.matchAll(/(\d+(?:\.\d+)?)([hms])/g)]
  if (parts.length === 0 || parts.map((p) => p[0]).join('') !== value) return null
  return parts.reduce((total, p) => {
    const n = Number(p[1])
    return total + (p[2] === 'h' ? n * 60 : p[2] === 'm' ? n : n / 60)
  }, 0)
}

export function communityRoutes(deps: Deps): Route[] {
  const { me, groups, accounts, flag } = deps
  const now0 = Date.now()
  let inviteSeq = 10

  // ---------- groups ----------
  const groupInvites = new Map<number, InviteRecord[]>([
    [
      1,
      [
        {
          id: 1,
          token: randomToken(),
          maxUses: 5,
          useCount: 2,
          expiresAt: iso(now0 + 5 * DAY),
          revokedAt: null,
          createdAt: iso(now0 - 2 * DAY),
          createdBy: 'deniz',
          kind: 'group',
          groupId: 1,
          groupName: 'Cuma Gecesi',
        },
      ],
    ],
  ])
  const instanceInvites: InviteRecord[] = [
    { id: 2, token: randomToken(), maxUses: 1, useCount: 0, expiresAt: iso(now0 + 6 * DAY), revokedAt: null, createdAt: iso(now0 - DAY), createdBy: 'deniz', kind: 'instance', groupId: null, groupName: null },
    { id: 3, token: randomToken(), maxUses: 1, useCount: 1, expiresAt: iso(now0 + 2 * DAY), revokedAt: null, createdAt: iso(now0 - 9 * DAY), createdBy: 'deniz', kind: 'instance', groupId: null, groupName: null },
    { id: 4, token: randomToken(), maxUses: 3, useCount: 0, expiresAt: iso(now0 - 3 * DAY), revokedAt: null, createdAt: iso(now0 - 10 * DAY), createdBy: 'deniz', kind: 'instance', groupId: null, groupName: null },
  ]
  let nextGroupId = 3
  const pendingRequests: GroupJoinRequest[] = []
  if (flag !== 'empty') {
    const invitedGroupId = nextGroupId++
    const invitedGroup: MockGroup = {
      id: invitedGroupId,
      name: 'Hafta Sonu Co-op',
      ownerId: 2,
      memberIds: [2, 3],
      createdAt: iso(now0 - 12 * DAY),
      joinedAt: { 2: iso(now0 - 12 * DAY), 3: iso(now0 - 10 * DAY) },
    }
    groups.push(invitedGroup)
    const inviter = userOf(2)
    pendingRequests.push({
      id: 1,
      groupId: invitedGroup.id,
      groupName: invitedGroup.name,
      invitedBy: {
        userId: 2,
        displayName: inviter?.displayName ?? 'Ali',
        avatarHue: inviter?.hue ?? 255,
      },
      createdAt: iso(now0 - 3 * HOUR),
    })
  }

  const myGroups = () => groups.filter((g) => g.memberIds.includes(ME_ID))
  const groupById = (raw: string | undefined) => groups.find((g) => g.id === Number(raw))
  const roleOf = (g: MockGroup, userId: number): 'owner' | 'member' => (g.ownerId === userId ? 'owner' : 'member')

  const members = (g: MockGroup): GroupMember[] =>
    g.memberIds.map((id) => {
      const u = userOf(id)
      return {
        userId: id,
        displayName: u?.displayName ?? 'Unknown',
        avatarHue: u?.hue ?? 0,
        role: roleOf(g, id),
        joinedAt: g.joinedAt[id] ?? g.createdAt,
      }
    })

  const toGroup = (g: MockGroup, withMembers: boolean): Group => ({
    id: g.id,
    name: g.name,
    role: roleOf(g, ME_ID),
    memberCount: g.memberIds.length,
    createdAt: g.createdAt,
    joinedAt: g.joinedAt[ME_ID] ?? g.createdAt,
    ...(withMembers ? { members: members(g) } : {}),
  })

  /** D4: when my default group disappears, fall back to the earliest-joined remaining one. */
  const fixDefaultGroup = () => {
    const mine = myGroups()
    if (me.defaultGroupId !== null && mine.some((g) => g.id === me.defaultGroupId)) return
    const next = [...mine].sort((a, b) => (a.joinedAt[ME_ID] ?? '').localeCompare(b.joinedAt[ME_ID] ?? ''))[0]
    me.defaultGroupId = next?.id ?? null
  }

  const removeGroup = (g: MockGroup) => {
    groups.splice(groups.indexOf(g), 1)
    groupInvites.delete(g.id)
    fixDefaultGroup()
  }

  const validName = (raw: unknown): string | null => {
    const name = typeof raw === 'string' ? raw.trim() : ''
    return name.length >= 1 && name.length <= 64 ? name : null
  }

  /** Loads a group I belong to; non-members get 404 and members who are not the owner 403 for owner actions. */
  function withGroup(
    raw: string | undefined,
    ownerOnly: boolean,
    run: (g: MockGroup) => ReturnType<Route[2]>,
  ): ReturnType<Route[2]> {
    const g = groupById(raw)
    if (!g || !g.memberIds.includes(ME_ID)) return fail(404, 'not_found', 'The requested resource was not found.')
    if (ownerOnly && g.ownerId !== ME_ID) return fail(403, 'forbidden', 'Only the group owner can do that.')
    return run(g)
  }

  const createInvite = (
    list: InviteRecord[],
    kind: InviteKind,
    group: MockGroup | null,
    body: Record<string, unknown>,
  ) => {
    const maxUses = Number(body.maxUses)
    const hours = Number(body.expiresInHours)
    if (!Number.isInteger(maxUses) || maxUses < 1 || maxUses > 50) {
      return fail(400, 'invite_max_uses_invalid', 'maxUses must be 1 to 50.')
    }
    if (!Number.isInteger(hours) || hours < 1 || hours > 720) {
      return fail(400, 'invite_expiry_invalid', 'expiresInHours must be 1 to 720.')
    }
    const rec: InviteRecord = {
      id: inviteSeq++,
      token: randomToken(),
      maxUses,
      useCount: 0,
      expiresAt: iso(Date.now() + hours * HOUR),
      revokedAt: null,
      createdAt: iso(Date.now()),
      createdBy: me.username,
      kind,
      groupId: group?.id ?? null,
      groupName: group?.name ?? null,
    }
    list.unshift(rec)
    return { status: 201, json: { url: `${location.origin}/invite/${rec.token}`, invite: toInvite(rec) } }
  }

  const groupRoutes: Route[] = [
    ['GET', /^\/groups$/, () => ({ json: { groups: myGroups().map((g) => toGroup(g, false)) } })],
    [
      'POST',
      /^\/groups$/,
      ({ body }) => {
        const name = validName(body.name)
        if (!name) return fail(400, 'group_name_length', 'Group name must be 1 to 64 characters.')
        const stamp = iso(Date.now())
        const g: MockGroup = { id: nextGroupId++, name, ownerId: ME_ID, memberIds: [ME_ID], createdAt: stamp, joinedAt: { [ME_ID]: stamp } }
        groups.push(g)
        if (me.defaultGroupId === null) me.defaultGroupId = g.id
        return { status: 201, json: { group: toGroup(g, true) } }
      },
    ],
    ['GET', /^\/groups\/(\d+)$/, ({ params }) => withGroup(params[0], false, (g) => ({ json: { group: toGroup(g, true) } }))],
    [
      'PATCH',
      /^\/groups\/(\d+)$/,
      ({ params, body }) =>
        withGroup(params[0], true, (g) => {
          const name = validName(body.name)
          if (!name) return fail(400, 'group_name_length', 'Group name must be 1 to 64 characters.')
          g.name = name
          return { json: { group: toGroup(g, true) } }
        }),
    ],
    [
      'DELETE',
      /^\/groups\/(\d+)$/,
      ({ params }) =>
        withGroup(params[0], true, (g) => {
          removeGroup(g)
          return noContent()
        }),
    ],
    [
      'POST',
      /^\/groups\/(\d+)\/members$/,
      ({ params, body }) =>
        withGroup(params[0], true, () => {
          const username = String(body.username ?? '').trim()
          if (username.length < 3 || username.length > 32) {
            return fail(400, 'username_length', 'Username must be 3 to 32 characters.')
          }
          if (!/^[A-Za-z0-9_.-]+$/.test(username)) {
            return fail(400, 'username_chars', 'Username contains invalid characters.')
          }
          // Consent-based + anti-enumeration: uniform 202 without adding directly.
          return { status: 202, json: { status: 'sent' } }
        }),
    ],
    ['GET', /^\/group-requests$/, () => ({ json: { requests: [...pendingRequests] } })],
    [
      'POST',
      /^\/group-requests\/(\d+)\/accept$/,
      ({ params }) => {
        const idx = pendingRequests.findIndex((r) => r.id === Number(params[0]))
        if (idx < 0) return notFound()
        const [req] = pendingRequests.splice(idx, 1)
        const g = groups.find((x) => x.id === req?.groupId)
        if (!g) return notFound()
        if (!g.memberIds.includes(ME_ID)) {
          g.memberIds.push(ME_ID)
          g.joinedAt[ME_ID] = iso(Date.now())
        }
        if (me.defaultGroupId === null) me.defaultGroupId = g.id
        return { json: { group: toGroup(g, false) } }
      },
    ],
    [
      'POST',
      /^\/group-requests\/(\d+)\/decline$/,
      ({ params }) => {
        const idx = pendingRequests.findIndex((r) => r.id === Number(params[0]))
        if (idx < 0) return notFound()
        pendingRequests.splice(idx, 1)
        return noContent()
      },
    ],
    [
      'DELETE',
      /^\/groups\/(\d+)\/members\/(\d+)$/,
      ({ params }) =>
        withGroup(params[0], false, (g) => {
          const userId = Number(params[1])
          const self = userId === ME_ID
          if (!self && g.ownerId !== ME_ID) return fail(403, 'forbidden', 'Only the group owner can do that.')
          if (!g.memberIds.includes(userId)) return fail(404, 'member_not_found', 'That user is not a member.')
          if (self && g.ownerId === ME_ID) {
            if (g.memberIds.length > 1) return fail(409, 'owner_must_transfer', 'Transfer ownership before leaving.')
            removeGroup(g)
            return noContent()
          }
          g.memberIds = g.memberIds.filter((id) => id !== userId)
          delete g.joinedAt[userId]
          if (self) fixDefaultGroup()
          return noContent()
        }),
    ],
    [
      'POST',
      /^\/groups\/(\d+)\/owner$/,
      ({ params, body }) =>
        withGroup(params[0], true, (g) => {
          const userId = Number(body.userId)
          if (!g.memberIds.includes(userId)) return fail(404, 'member_not_found', 'That user is not a member.')
          if (g.ownerId === userId) return fail(409, 'already_owner', 'That user already owns the group.')
          g.ownerId = userId
          return { json: { group: toGroup(g, true) } }
        }),
    ],
    [
      'GET',
      /^\/groups\/(\d+)\/invites$/,
      ({ params }) => withGroup(params[0], true, (g) => ({ json: { invites: (groupInvites.get(g.id) ?? []).map(toInvite) } })),
    ],
    [
      'POST',
      /^\/groups\/(\d+)\/invites$/,
      ({ params, body }) =>
        withGroup(params[0], true, (g) => {
          const list = groupInvites.get(g.id) ?? []
          groupInvites.set(g.id, list)
          return createInvite(list, 'group', g, body)
        }),
    ],
    [
      'DELETE',
      /^\/groups\/(\d+)\/invites\/(\d+)$/,
      ({ params }) =>
        withGroup(params[0], true, (g) => {
          const rec = groupInvites.get(g.id)?.find((i) => i.id === Number(params[1]))
          if (rec && !rec.revokedAt) rec.revokedAt = iso(Date.now())
          return noContent()
        }),
    ],
  ]

  // ---------- admin ----------
  const roles = new Map<number, 'admin' | 'user'>(MOCK_MEMBERS.map((m) => [m.id, m.id === ME_ID ? 'admin' : 'user']))
  const disabled = new Set<number>([6])
  const adminUsers = (): AdminUser[] =>
    MOCK_MEMBERS.filter((m) => !removedUsers.has(m.id)).map((m) => ({
      id: m.id,
      username: m.username,
      displayName: m.id === ME_ID ? me.displayName : m.displayName,
      role: roles.get(m.id) ?? 'user',
      avatarHue: m.id === ME_ID ? me.avatarHue : m.hue,
      invitedBy: m.id === ME_ID ? null : ME_ID,
      createdAt: iso(now0 - (60 - m.id * 7) * DAY),
      disabled: disabled.has(m.id),
      disabledAt: disabled.has(m.id) ? iso(now0 - 4 * DAY) : null,
      groupCount: groups.filter((g) => g.memberIds.includes(m.id)).length,
    }))
  const removedUsers = new Set<number>()
  const enabledAdmins = () => MOCK_MEMBERS.filter((m) => !removedUsers.has(m.id) && roles.get(m.id) === 'admin' && !disabled.has(m.id))

  const settings: AdminSettings = {
    'sync.interval': { value: '12h', locked: flag === 'envsync', source: flag === 'envsync' ? 'env' : 'default' },
    'igdb.client_id': { value: 'example-client-id', locked: true, source: 'env' },
    'igdb.client_secret': { value: { set: true }, locked: true, source: 'env' },
    'steam.api_key': { value: { set: false }, locked: true, source: 'default' },
    'itad.api_key': { value: { set: flag !== 'itadoff' }, locked: true, source: flag === 'itadoff' ? 'default' : 'env' },
  }

  const adminRoutes: Route[] = [
    ['GET', /^\/admin\/users$/, () => ({ json: { users: adminUsers() } })],
    [
      'PATCH',
      /^\/admin\/users\/(\d+)$/,
      ({ params, body }) => {
        const id = Number(params[0])
        const target = adminUsers().find((u) => u.id === id)
        if (!target) return fail(404, 'not_found', 'The requested resource was not found.')
        const losesAdmin = body.disabled === true && target.role === 'admin' && !target.disabled
        if (body.disabled === true && id === ME_ID) return fail(409, 'cannot_disable_self', 'You cannot disable your own account.')
        if (losesAdmin && enabledAdmins().length <= 1 && enabledAdmins()[0]?.id === id) {
          return fail(409, 'last_admin', 'This is the last enabled administrator.')
        }
        if (typeof body.disabled === 'boolean') {
          if (body.disabled) disabled.add(id)
          else disabled.delete(id)
        }
        return { json: { user: adminUsers().find((u) => u.id === id) } }
      },
    ],
    [
      'DELETE',
      /^\/admin\/users\/(\d+)$/,
      ({ params }) => {
        const id = Number(params[0])
        const target = adminUsers().find((u) => u.id === id)
        if (!target) return fail(404, 'not_found', 'The requested resource was not found.')
        if (id === ME_ID) return fail(409, 'cannot_delete_self', 'You cannot delete your own account.')
        if (target.role === 'admin' && enabledAdmins().length <= 1) return fail(409, 'last_admin', 'This is the last enabled administrator.')
        for (const g of [...groups]) {
          if (!g.memberIds.includes(id)) continue
          g.memberIds = g.memberIds.filter((m) => m !== id)
          if (g.ownerId === id) {
            const next = [...g.memberIds].sort((a, b) => (g.joinedAt[a] ?? '').localeCompare(g.joinedAt[b] ?? ''))[0]
            if (next === undefined) removeGroup(g)
            else g.ownerId = next
          }
        }
        removedUsers.add(id)
        return noContent()
      },
    ],
    [
      'GET',
      /^\/admin\/invites$/,
      ({ query }) => {
        const kind = (query.get('kind') || 'instance') as InviteKindFilter
        if (kind !== 'all' && kind !== 'instance' && kind !== 'group') {
          return fail(400, 'invite_kind_invalid', 'Kind must be one of: all, instance, group.')
        }
        const groupList = [...groupInvites.values()].flat()
        const all =
          kind === 'group' ? groupList : kind === 'instance' ? instanceInvites : [...instanceInvites, ...groupList]
        return { json: { invites: [...all].sort((a, b) => b.id - a.id).map(toInvite) } }
      },
    ],
    ['POST', /^\/admin\/invites$/, ({ body }) => createInvite(instanceInvites, 'instance', null, body)],
    [
      'DELETE',
      /^\/admin\/invites\/(\d+)$/,
      ({ params }) => {
        const id = Number(params[0])
        const rec = [...instanceInvites, ...[...groupInvites.values()].flat()].find((i) => i.id === id)
        if (!rec) return notFound()
        if (!rec.revokedAt) rec.revokedAt = iso(Date.now())
        return noContent()
      },
    ],
    ['GET', /^\/admin\/settings$/, () => ({ json: settings })],
    [
      'PATCH',
      /^\/admin\/settings$/,
      ({ body }) => {
        // All-or-nothing: validate every key first.
        for (const [key, value] of Object.entries(body)) {
          const entry = settings[key]
          if (!entry) return fail(400, 'unknown_setting', `Unknown setting ${key}.`)
          if (entry.locked) return fail(409, 'setting_locked', `${key} is set in the environment.`)
          if (key === 'sync.interval' && value !== null) {
            const minutes = typeof value === 'string' ? durationMinutes(value) : null
            if (minutes === null || minutes < 15 || minutes > 720 * 60) {
              return fail(400, 'setting_invalid', 'The interval must be between 15m and 720h.')
            }
          }
        }
        for (const [key, value] of Object.entries(body)) {
          const entry = settings[key]
          if (!entry) continue
          if (value === null) settings[key] = { value: '12h', locked: false, source: 'default' }
          else settings[key] = { value: value as string, locked: false, source: 'db' }
        }
        return { json: settings }
      },
    ],
    [
      'GET',
      /^\/admin\/sync$/,
      () => {
        // `displayName` is the store account's name; `userDisplayName` is its owner's.
        const mine = accounts.map<AdminSyncAccount>((a) => ({
          id: a.id,
          userId: ME_ID,
          username: me.username,
          userDisplayName: me.displayName,
          store: a.store,
          displayName: a.displayName,
          status: a.status,
          statusCode: a.statusCode,
          lastError: a.lastError,
          lastSyncAt: a.lastSyncAt,
          lastSuccessAt: a.lastSuccessAt,
          nextSyncAt: a.manualSyncAvailableAt ?? iso(Date.now() + 12 * HOUR),
          syncing: a.syncing,
          itemCount: a.itemCount,
        }))
        const others = MOCK_OTHER_ACCOUNTS.filter((a) => !removedUsers.has(a.userId)).map<AdminSyncAccount>((a, i) => {
          const u = userOf(a.userId)
          const status = a.ok ? 'ok' : (a.status ?? 'needs_reauth')
          return {
            id: 100 + i,
            userId: a.userId,
            username: u?.username ?? 'unknown',
            userDisplayName: u?.displayName ?? 'Unknown',
            store: a.store,
            displayName: a.displayName,
            status,
            statusCode: a.ok ? null : (a.code ?? 'credentials_unreadable'),
            lastError:
              status === 'error'
                ? 'The sync failed. It will be retried automatically.'
                : status === 'warning' && a.code === 'private_profile'
                  ? 'The library is private. Make game details public on the store, or add your own API key.'
                  : null,
            lastSyncAt: iso(now0 - a.hoursAgo * HOUR),
            lastSuccessAt: a.ok ? iso(now0 - a.hoursAgo * HOUR) : null,
            nextSyncAt: iso(now0 - a.hoursAgo * HOUR + 12 * HOUR),
            syncing: false,
            itemCount: a.items,
          }
        })
        return { json: [...mine, ...others] }
      },
    ],
  ]

  // ---------- store account linking ----------
  const flows = new Map<string, { store: Store; startedAt: number }>()
  const nextFlowId = () => `flow-${randomToken().slice(0, 12)}`

  const validPaste = (store: Store, input: string): boolean => {
    switch (store) {
      case 'epic':
        return /\b[0-9a-f]{32}\b/i.test(input) || /authorizationCode/.test(input)
      case 'gog':
        return /[?&#]code=[\w-]+/.test(input)
      case 'amazon':
        return /authorization_code=[\w-]+/.test(input)
      default:
        return false
    }
  }

  const linkRoutes: Route[] = [
    [
      'POST',
      /^\/accounts\/link\/(steam|epic|gog|amazon)$/,
      ({ params }) => {
        const store = params[0] as Store
        const flowId = nextFlowId()
        flows.set(flowId, { store, startedAt: Date.now() })
        if (store === 'steam') {
          const failing = flag === 'steamfail'
          if (!failing) {
            try {
              sessionStorage.setItem(STEAM_PENDING_KEY, '1')
            } catch {
              // storage unavailable: the redirect still works, the account just will not appear
            }
          }
          const start: LinkStart = {
            flowId,
            mode: 'redirect',
            url: failing ? '/accounts?error=account_linked_elsewhere' : '/accounts?linked=steam',
            pasteHint: null,
          }
          return { json: start }
        }
        const { url, hint } = LINK_URL[store as Exclude<Store, 'steam'>]
        const start: LinkStart = { flowId, mode: 'paste', url, pasteHint: hint }
        return { json: start }
      },
    ],
    [
      'POST',
      /^\/accounts\/link\/(epic|gog|amazon)\/complete$/,
      ({ params, body }) => {
        const store = params[0] as Store
        const flow = flows.get(String(body.flowId ?? ''))
        const input = String(body.input ?? '')
        if (!flow || flow.store !== store || Date.now() - flow.startedAt > 15 * 60_000 || /expired/i.test(input)) {
          return fail(400, 'link_expired', 'The sign-in flow expired. Start again.')
        }
        if (/taken/i.test(input)) return fail(409, 'account_linked_elsewhere', 'This account is linked to another user.')
        if (!validPaste(store, input)) return fail(400, 'invalid_input', 'The pasted value could not be used.')
        flows.delete(String(body.flowId))

        const existing = accounts.find((a) => a.store === store && a.status === 'needs_reauth')
        if (existing) {
          existing.status = 'ok'
          existing.statusCode = null
          existing.lastError = null
          deps.simulateSync(existing)
          return { json: existing }
        }
        const count = accounts.filter((a) => a.store === store).length
        const account: StoreAccount = {
          id: deps.nextAccountId(),
          store,
          displayName: `${store}_friend${count + 1}`,
          status: 'ok',
          statusCode: null,
          lastError: null,
          lastSyncAt: null,
          lastSuccessAt: null,
          syncing: false,
          itemCount: 0,
          manualSyncAvailableAt: null,
          hasOwnApiKey: false,
        }
        accounts.push(account)
        deps.simulateSync(account)
        return { json: account }
      },
    ],
    [
      'DELETE',
      /^\/accounts\/(\d+)$/,
      ({ params }) => {
        const idx = accounts.findIndex((a) => a.id === Number(params[0]))
        if (idx < 0) return fail(404, 'not_found', 'The requested resource was not found.')
        accounts.splice(idx, 1)
        return noContent()
      },
    ],
    [
      'PUT',
      /^\/accounts\/(\d+)\/steam-api-key$/,
      ({ params, body }) => {
        const acc = accounts.find((a) => a.id === Number(params[0]) && a.store === 'steam')
        if (!acc) return fail(404, 'not_found', 'The requested resource was not found.')
        const key = String(body.apiKey ?? '')
        if (!/^[0-9a-fA-F]{32}$/.test(key) || key.startsWith('0000')) {
          return fail(400, 'invalid_api_key', 'Steam did not accept this API key.')
        }
        acc.hasOwnApiKey = true
        if (acc.statusCode === 'private_profile') {
          acc.status = 'ok'
          acc.statusCode = null
          deps.simulateSync(acc)
        }
        return { json: acc }
      },
    ],
    [
      'DELETE',
      /^\/accounts\/(\d+)\/steam-api-key$/,
      ({ params }) => {
        const acc = accounts.find((a) => a.id === Number(params[0]) && a.store === 'steam')
        if (!acc) return fail(404, 'not_found', 'The requested resource was not found.')
        acc.hasOwnApiKey = false
        return { json: acc }
      },
    ],
  ]

  return [...groupRoutes, ...adminRoutes, ...linkRoutes]
}

export { STEAM_PENDING_KEY }
