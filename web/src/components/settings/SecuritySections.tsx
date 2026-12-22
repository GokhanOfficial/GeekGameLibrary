import { ExternalLink, Fingerprint, Monitor, Smartphone } from 'lucide-react'
import { useState, type FormEvent, type ReactNode } from 'react'
import { useTranslation } from 'react-i18next'
import { useNavigate } from '@tanstack/react-router'
import { findNode, type KratosFlow, type KratosNode, type KratosSession } from '@/api/kratos'
import { useRevokeSession, useSessions, useSettingsFlow, useSettingsSubmit } from '@/api/profile'
import { useAuthConfig, useLogout } from '@/api/queries'
import { KratosLogin } from '@/components/auth/KratosLogin'
import { Notice, Section } from '@/components/page/Page'
import { Badge } from '@/components/ui/badge'
import { Button } from '@/components/ui/button'
import { CopyField } from '@/components/ui/copy-field'
import { Dialog, DialogContent } from '@/components/ui/dialog'
import { Field } from '@/components/ui/fields'
import { useToast } from '@/components/ui/toast'
import { authErrorText } from '@/lib/auth-errors'
import { formatDateTime } from '@/lib/format'
import { describeUserAgent } from '@/lib/user-agent'
import { passkeysSupported } from '@/lib/webauthn'

/** Sign-in security: a link to the central account portal, or the Kratos settings flow right here. */
export function SecuritySections() {
  const { t } = useTranslation()
  const config = useAuthConfig()
  if (!config.data) {
    return config.isError ? <Notice role="alert">{t('settings.security.error')}</Notice> : null
  }
  const { kratosPublicUrl: base, portalSettingsUrl } = config.data
  if (portalSettingsUrl) {
    return (
      <Section title={t('settings.security.title')} lead={t('settings.security.portalLead')}>
        <div className="form-foot">
          <Button asChild variant="outline">
            <a href={portalSettingsUrl} target="_blank" rel="noreferrer">
              {t('menu.account')}
              <ExternalLink size={15} strokeWidth={2.2} aria-hidden="true" />
            </a>
          </Button>
        </div>
      </Section>
    )
  }
  return (
    <>
      <FlowSections base={base} />
      <SessionsSection base={base} />
    </>
  )
}

function FlowSections({ base }: { base: string }) {
  const { t } = useTranslation()
  const flow = useSettingsFlow(base)
  if (!flow.data) {
    return (
      <Section title={t('settings.security.title')}>
        {flow.isError ? (
          <Notice role="alert">
            <p>{authErrorText(t, flow.error)}</p>
            <Button size="sm" variant="outline" onClick={() => void flow.refetch()}>
              {t('common.retry')}
            </Button>
          </Notice>
        ) : (
          <Notice role="status">{t('common.loading')}</Notice>
        )}
      </Section>
    )
  }
  const props = { base, flow: flow.data }
  return (
    <>
      {findNode(flow.data, 'passkey_create_data') && <PasskeySection {...props} />}
      {findNode(flow.data, 'password') && <PasswordSection {...props} />}
      {(findNode(flow.data, 'totp_code') || findNode(flow.data, 'totp_unlink')) && <TotpSection {...props} />}
      {flow.data.ui.nodes.some((n) => n.group === 'lookup_secret') && <RecoverySection {...props} />}
    </>
  )
}

type SectionProps = { base: string; flow: KratosFlow }
type Action = ReturnType<typeof useSettingsSubmit>

/** Error of the last change plus the "confirm it is you" dialog, shared by every section. */
function ActionStatus({ base, action }: { base: string; action: Action }) {
  const { t } = useTranslation()
  return (
    <>
      {action.error && (
        <p className="auth-error" role="alert">
          {authErrorText(t, action.error)}
        </p>
      )}
      <Dialog open={action.confirming} onOpenChange={(open) => !open && action.cancelConfirm()}>
        <DialogContent size="sm" title={t('settings.security.confirmTitle')} description={t('settings.security.confirmLead')}>
          <KratosLogin base={base} refresh onDone={action.confirmed} />
        </DialogContent>
      </Dialog>
    </>
  )
}

function PasskeySection({ base, flow }: SectionProps) {
  const { t, i18n } = useTranslation()
  const locale = i18n.resolvedLanguage ?? 'en'
  const toast = useToast()
  const action = useSettingsSubmit(base)
  const supported = passkeysSupported()
  const passkeys = flow.ui.nodes.filter((n) => n.attributes.name === 'passkey_remove')

  const describe = (n: KratosNode) => {
    const context = n.meta?.label?.context ?? {}
    const known = typeof context.display_name === 'string' ? context.display_name : ''
    // Kratos calls a passkey of an unknown authenticator "unnamed".
    const name = known && known !== 'unnamed' ? known : t('settings.passkeys.unnamed')
    const added = typeof context.added_at === 'string' ? formatDateTime(context.added_at, locale) : null
    return { id: String(n.attributes.value ?? ''), name, added }
  }

  return (
    <Section title={t('settings.passkeys.title')} lead={t('settings.passkeys.lead')}>
      <div className="form-stack">
        {passkeys.length > 0 && (
          <ul className="rows">
            {passkeys.map(describe).map((p) => (
              <li key={p.id} className="row-item">
                <span className="gl" aria-hidden="true">
                  <Fingerprint size={18} strokeWidth={1.9} />
                </span>
                <div className="row-main">
                  <div className="row-title">
                    <b>{p.name}</b>
                  </div>
                  {p.added && <p className="row-sub">{t('settings.passkeys.added', { date: p.added })}</p>}
                </div>
                <Button
                  size="sm"
                  variant="danger-outline"
                  disabled={action.pending}
                  onClick={() => action.submit({ kind: 'passkey_remove', id: p.id }, () => toast(t('settings.passkeys.removed')))}
                >
                  {t('settings.passkeys.remove')}
                  <span className="sr-only-v"> {p.name}</span>
                </Button>
              </li>
            ))}
          </ul>
        )}
        <ActionStatus base={base} action={action} />
        <div className="form-foot">
          <Button
            disabled={!supported || action.pending}
            onClick={() => action.submit({ kind: 'passkey_add' }, () => toast(t('settings.passkeys.created')))}
          >
            {t('settings.passkeys.add')}
          </Button>
        </div>
        {!supported && <small className="auth-hint">{t('settings.passkeys.unsupported')}</small>}
      </div>
    </Section>
  )
}

function PasswordSection({ base }: SectionProps) {
  const { t } = useTranslation()
  const toast = useToast()
  const action = useSettingsSubmit(base)
  const [next, setNext] = useState('')
  const [confirm, setConfirm] = useState('')
  const [mismatch, setMismatch] = useState(false)

  const submit = (e: FormEvent) => {
    e.preventDefault()
    setMismatch(confirm !== next)
    if (confirm !== next) return
    action.submit({ kind: 'password', password: next }, () => {
      setNext('')
      setConfirm('')
      toast(t('settings.password.changed'))
    })
  }

  return (
    <Section title={t('settings.password.title')} lead={t('settings.password.lead')}>
      <form className="form-stack narrow" onSubmit={submit} noValidate>
        <Field
          label={t('settings.password.new')}
          type="password"
          value={next}
          onChange={(v) => {
            setNext(v)
            setMismatch(false)
          }}
          autoComplete="new-password"
          required
        />
        <Field
          label={t('settings.password.confirm')}
          type="password"
          value={confirm}
          onChange={(v) => {
            setConfirm(v)
            setMismatch(false)
          }}
          autoComplete="new-password"
          required
          error={mismatch ? t('settings.password.mismatch') : null}
        />
        <ActionStatus base={base} action={action} />
        <div className="form-foot">
          <Button type="submit" disabled={action.pending || !next || !confirm}>
            {action.pending ? t('common.saving') : t('settings.password.submit')}
          </Button>
        </div>
      </form>
    </Section>
  )
}

function TotpSection({ base, flow }: SectionProps) {
  const { t } = useTranslation()
  const toast = useToast()
  const action = useSettingsSubmit(base)
  const [code, setCode] = useState('')
  const active = findNode(flow, 'totp_unlink') !== undefined
  const qr = findNode(flow, 'totp_qr')?.attributes.src
  const secret = findNode(flow, 'totp_secret_key')?.attributes.text?.text

  const submit = (e: FormEvent) => {
    e.preventDefault()
    action.submit({ kind: 'totp_add', code: code.replace(/\s+/g, '') }, () => {
      setCode('')
      toast(t('settings.totp.enabled'))
    })
  }

  return (
    <Section
      title={t('settings.totp.title')}
      lead={t('settings.totp.lead')}
      actions={active ? <Badge tone="ok">{t('settings.totp.on')}</Badge> : undefined}
    >
      {active ? (
        <div className="form-stack">
          <ActionStatus base={base} action={action} />
          <div className="form-foot">
            <Button
              variant="danger-outline"
              disabled={action.pending}
              onClick={() => action.submit({ kind: 'totp_remove' }, () => toast(t('settings.totp.disabled')))}
            >
              {t('settings.totp.remove')}
            </Button>
          </div>
        </div>
      ) : (
        <form className="totp-setup" onSubmit={submit}>
          {qr && <img src={qr} alt={t('settings.totp.qrAlt')} width={168} height={168} />}
          <div className="form-stack">
            {secret && <CopyField label={t('settings.totp.secret')} value={secret} />}
            <Field
              label={t('login.second.totp')}
              value={code}
              onChange={setCode}
              inputMode="numeric"
              autoComplete="one-time-code"
              required
            />
            <ActionStatus base={base} action={action} />
            <div className="form-foot">
              <Button type="submit" disabled={action.pending || !code}>
                {t('settings.totp.add')}
              </Button>
            </div>
          </div>
        </form>
      )}
    </Section>
  )
}

/** The codes of a settings flow, or null while Kratos does not show them. Used ones carry no secret. */
function recoveryCodes(flow: KratosFlow): string[] | null {
  const list = findNode(flow, 'lookup_secret_codes')?.attributes.text?.context?.secrets
  if (!Array.isArray(list)) return null
  return (list as { context?: { secret?: unknown; used_at?: unknown } }[])
    .filter((s) => typeof s.context?.secret === 'string' && !s.context.used_at)
    .map((s) => String(s.context?.secret))
}

function RecoverySection({ base, flow }: SectionProps) {
  const { t } = useTranslation()
  const toast = useToast()
  const action = useSettingsSubmit(base)
  const codes = recoveryCodes(flow)
  const unconfirmed = findNode(flow, 'lookup_secret_confirm') !== undefined
  const active = findNode(flow, 'lookup_secret_disable') !== undefined || findNode(flow, 'lookup_secret_reveal') !== undefined

  let buttons: ReactNode
  if (unconfirmed) {
    buttons = (
      <Button
        disabled={action.pending}
        onClick={() => action.submit({ kind: 'recovery', action: 'confirm' }, () => toast(t('settings.recovery.saved')))}
      >
        {t('settings.recovery.confirm')}
      </Button>
    )
  } else {
    buttons = (
      <>
        {active && !codes && (
          <Button variant="outline" disabled={action.pending} onClick={() => action.submit({ kind: 'recovery', action: 'reveal' })}>
            {t('settings.recovery.reveal')}
          </Button>
        )}
        <Button
          variant={active ? 'outline' : 'default'}
          disabled={action.pending}
          onClick={() => action.submit({ kind: 'recovery', action: 'regenerate' })}
        >
          {t(active ? 'settings.recovery.regenerate' : 'settings.recovery.create')}
        </Button>
        {findNode(flow, 'lookup_secret_disable') && (
          <Button
            variant="danger-outline"
            disabled={action.pending}
            onClick={() => action.submit({ kind: 'recovery', action: 'disable' }, () => toast(t('settings.recovery.disabled')))}
          >
            {t('settings.recovery.disable')}
          </Button>
        )}
      </>
    )
  }

  return (
    <Section
      title={t('settings.recovery.title')}
      lead={t('settings.recovery.lead')}
      actions={active ? <Badge tone="ok">{t('settings.totp.on')}</Badge> : undefined}
    >
      <div className="form-stack">
        {codes && (
          <>
            <ul className="recovery-codes" aria-label={t('settings.recovery.title')}>
              {codes.map((c) => (
                <li key={c}>
                  <code>{c}</code>
                </li>
              ))}
            </ul>
            <CopyField label={t('settings.recovery.copy')} value={codes.join(' ')} />
          </>
        )}
        <ActionStatus base={base} action={action} />
        <div className="form-foot">{buttons}</div>
      </div>
    </Section>
  )
}

function SessionsSection({ base }: { base: string }) {
  const { t, i18n } = useTranslation()
  const locale = i18n.resolvedLanguage ?? 'en'
  const toast = useToast()
  const navigate = useNavigate()
  const sessions = useSessions(base)
  const revoke = useRevokeSession(base)
  const logout = useLogout()

  const agentOf = (s: KratosSession) => s.devices?.[0]?.user_agent ?? ''
  const label = (s: KratosSession) => {
    const d = describeUserAgent(agentOf(s))
    if (!d) return t('settings.sessions.unknownDevice')
    return d.browser && d.os ? t('settings.sessions.browserOn', { browser: d.browser, os: d.os }) : d.browser || d.os
  }
  const end = (id: string | undefined, done: string) =>
    revoke.mutate(id, {
      onSuccess: () => toast(done),
      onError: (err) => toast(authErrorText(t, err), 'error'),
    })

  const others = sessions.data?.others ?? []
  return (
    <Section
      title={t('settings.sessions.title')}
      lead={t('settings.sessions.lead')}
      actions={
        others.length > 1 ? (
          <Button size="sm" variant="danger-outline" disabled={revoke.isPending} onClick={() => end(undefined, t('settings.sessions.allRevoked'))}>
            {t('settings.sessions.revokeAll')}
          </Button>
        ) : undefined
      }
    >
      {sessions.isPending ? (
        <Notice role="status">{t('common.loading')}</Notice>
      ) : sessions.isError ? (
        <Notice role="alert">{t('settings.sessions.error')}</Notice>
      ) : (
        <ul className="rows">
          {[sessions.data.current, ...others].map((s) => {
            const current = s === sessions.data.current
            const Icon = /Android|iPhone|iPad/.test(agentOf(s)) ? Smartphone : Monitor
            const since = s.authenticated_at ?? s.issued_at
            return (
              <li key={s.id} className="row-item">
                <span className="gl" aria-hidden="true">
                  <Icon size={18} strokeWidth={1.9} />
                </span>
                <div className="row-main">
                  <div className="row-title">
                    <b>{label(s)}</b>
                    {current && <Badge tone="ok">{t('settings.sessions.current')}</Badge>}
                  </div>
                  {since && <p className="row-sub">{t('settings.sessions.signedIn', { date: formatDateTime(since, locale) })}</p>}
                </div>
                {current ? (
                  <Button
                    size="sm"
                    variant="outline"
                    disabled={logout.isPending}
                    onClick={() =>
                      logout.mutate(undefined, {
                        onSuccess: () => void navigate({ to: '/login' }),
                        onError: () => toast(t('user.logoutFailed'), 'error'),
                      })
                    }
                  >
                    {t('user.logout')}
                  </Button>
                ) : (
                  <Button size="sm" variant="danger-outline" disabled={revoke.isPending} onClick={() => end(s.id, t('settings.sessions.revoked'))}>
                    {t('settings.sessions.revoke')}
                    <span className="sr-only-v"> {label(s)}</span>
                  </Button>
                )}
              </li>
            )
          })}
        </ul>
      )}
    </Section>
  )
}
