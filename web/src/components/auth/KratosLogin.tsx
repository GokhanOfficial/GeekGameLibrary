import { Fingerprint } from 'lucide-react'
import { Tabs } from 'radix-ui'
import { useState, type FormEvent } from 'react'
import { useTranslation } from 'react-i18next'
import { findNode, nodeValue, type KratosFlow } from '@/api/kratos'
import { Button } from '@/components/ui/button'
import { authErrorText } from '@/lib/auth-errors'
import { passkeysSupported } from '@/lib/webauthn'
import { Field } from './AuthCard'
import { useKratosLogin, type LoginInput, type LoginStep } from './use-kratos-login'

type Props = {
  base: string
  refresh?: boolean
  initialStep?: LoginStep
  onDone: () => Promise<void> | void
  /** Reports the step so the surrounding card can change its title. */
  children?: (step: LoginStep, form: React.ReactNode) => React.ReactNode
}

type FormProps = {
  flow: KratosFlow
  pending: boolean
  error: string | null
  onSubmit: (input: LoginInput) => void
  onEdit: () => void
}

/** The sign-in form itself: passkey or password, then the second factor when the account has one. */
export function KratosLogin({ base, refresh, initialStep, onDone, children }: Props) {
  const { t } = useTranslation()
  const login = useKratosLogin({ base, refresh, initialStep, onDone })
  const { step, flow, submit, startOver } = login
  const failure = submit.error ?? startOver.error
  const form: FormProps = {
    flow: flow.data as KratosFlow,
    pending: submit.isPending,
    error: failure ? authErrorText(t, failure) : null,
    onSubmit: (input) => submit.mutate(input),
    onEdit: () => {
      if (submit.error) submit.reset()
    },
  }

  const body = flow.data ? (
    step === 'second' ? (
      <SecondFactor key="second" {...form} onStartOver={() => startOver.mutate()} startingOver={startOver.isPending} />
    ) : (
      <FirstFactor key="first" {...form} refresh={refresh} />
    )
  ) : flow.isError ? (
    <div className="auth-form">
      <ErrorText text={authErrorText(t, flow.error)} />
      <Button size="lg" variant="outline" onClick={() => void flow.refetch()}>
        {t('common.retry')}
      </Button>
    </div>
  ) : (
    <div className="skeleton" style={{ height: 46, borderRadius: 99 }} role="status" aria-label={t('common.loading')} />
  )
  return <>{children ? children(step, body) : body}</>
}

function ErrorText({ text }: { text: string | null }) {
  return text ? (
    <p className="auth-error" role="alert">
      {text}
    </p>
  ) : null
}

function FirstFactor({ refresh, ...form }: FormProps & { refresh?: boolean }) {
  const { t } = useTranslation()
  const { flow, onEdit } = form
  const offered = nodeValue(flow, 'passkey_challenge') !== '' && passkeysSupported()
  const hasPassword = findNode(flow, 'password') !== undefined
  const [tab, setTab] = useState<'passkey' | 'password'>('passkey')

  if (!offered) return <PasswordForm {...form} refresh={refresh} />
  if (!hasPassword) return <PasskeyForm {...form} />
  return (
    <Tabs.Root
      className="auth-form"
      value={tab}
      onValueChange={(next) => {
        onEdit()
        setTab(next as typeof tab)
      }}
    >
      <Tabs.List className="tabs auth-tabs" aria-label={t('login.methods')}>
        <Tabs.Trigger value="passkey" className="pill">
          {t('login.passkey.tab')}
        </Tabs.Trigger>
        <Tabs.Trigger value="password" className="pill">
          {t('login.password.tab')}
        </Tabs.Trigger>
      </Tabs.List>
      <Tabs.Content value="passkey" tabIndex={-1}>
        <PasskeyForm {...form} />
      </Tabs.Content>
      <Tabs.Content value="password" tabIndex={-1}>
        <PasswordForm {...form} refresh={refresh} />
      </Tabs.Content>
    </Tabs.Root>
  )
}

function PasskeyForm({ pending, error, onSubmit }: FormProps) {
  const { t } = useTranslation()
  return (
    <div className="auth-form">
      <p className="auth-hint">{t('login.passkey.hint')}</p>
      <ErrorText text={error} />
      <Button size="lg" disabled={pending} onClick={() => onSubmit({ kind: 'passkey' })}>
        <Fingerprint size={18} strokeWidth={2.2} aria-hidden="true" />
        {pending ? t('login.submitting') : t('login.passkey.submit')}
      </Button>
    </div>
  )
}

function PasswordForm({ flow, pending, error, onSubmit, refresh }: FormProps & { refresh?: boolean }) {
  const { t } = useTranslation()
  // A refresh flow already knows who is signing in.
  const known = refresh ? nodeValue(flow, 'identifier') : ''
  const [identifier, setIdentifier] = useState('')
  const [password, setPassword] = useState('')
  const submit = (e: FormEvent) => {
    e.preventDefault()
    onSubmit({ kind: 'password', identifier: known || identifier.trim(), password })
  }
  return (
    <form className="auth-form" onSubmit={submit}>
      {known ? (
        <input type="hidden" name="username" autoComplete="username" value={known} readOnly />
      ) : (
        <Field label={t('login.password.identifier')} name="identifier" value={identifier} onChange={setIdentifier} autoComplete="username" autoFocus required />
      )}
      <Field label={t('auth.password')} name="password" type="password" value={password} onChange={setPassword} autoComplete="current-password" autoFocus={known !== ''} required />
      <ErrorText text={error} />
      <Button type="submit" size="lg" disabled={pending}>
        {pending ? t('login.submitting') : refresh ? t('login.confirm') : t('login.submit')}
      </Button>
    </form>
  )
}

function SecondFactor({
  flow,
  pending,
  error,
  onSubmit,
  onEdit,
  onStartOver,
  startingOver,
}: FormProps & { onStartOver: () => void; startingOver: boolean }) {
  const { t } = useTranslation()
  const hasTotp = findNode(flow, 'totp_code') !== undefined
  const hasRecovery = findNode(flow, 'lookup_secret') !== undefined
  const [mode, setMode] = useState<'totp' | 'recovery'>(hasTotp ? 'totp' : 'recovery')
  const [code, setCode] = useState('')
  const submit = (e: FormEvent) => {
    e.preventDefault()
    onSubmit({ kind: mode, code: code.replace(/\s+/g, '') })
  }
  return (
    <div className="auth-form">
      {hasTotp || hasRecovery ? (
        <form className="auth-form" onSubmit={submit}>
          <Field
            key={mode}
            label={t(`login.second.${mode}`)}
            hint={t(`login.second.${mode}Hint`)}
            name={mode}
            value={code}
            onChange={setCode}
            inputMode={mode === 'totp' ? 'numeric' : 'text'}
            autoComplete={mode === 'totp' ? 'one-time-code' : 'off'}
            autoFocus
            required
          />
          <ErrorText text={error} />
          <Button type="submit" size="lg" disabled={pending}>
            {pending ? t('login.submitting') : t('login.second.submit')}
          </Button>
        </form>
      ) : (
        <ErrorText text={t('login.second.unsupported')} />
      )}
      <p className="auth-foot">
        {hasTotp && hasRecovery && (
          <button
            type="button"
            className="auth-link"
            onClick={() => {
              onEdit()
              setCode('')
              setMode(mode === 'totp' ? 'recovery' : 'totp')
            }}
          >
            {t(mode === 'totp' ? 'login.second.useRecovery' : 'login.second.useTotp')}
          </button>
        )}
        <button type="button" className="auth-link" disabled={startingOver} onClick={onStartOver}>
          {t('login.otherAccount')}
        </button>
      </p>
    </div>
  )
}
