import { useQueryClient } from '@tanstack/react-query'
import { useRouter, type ErrorComponentProps } from '@tanstack/react-router'
import { useTranslation } from 'react-i18next'
import { ApiError } from '@/api/client'
import { Button } from '@/components/ui/button'
import { errorText } from '@/lib/errors'
import { AuthCard } from './AuthCard'

/** Shown when the app cannot start, usually because the server or Kratos is unreachable. */
export function AppError({ error, reset }: ErrorComponentProps) {
  const { t } = useTranslation()
  const router = useRouter()
  const qc = useQueryClient()
  const known = error instanceof ApiError || error instanceof TypeError
  return (
    <AuthCard title={t('login.unavailableTitle')}>
      <p className="auth-error" role="alert">
        {known ? errorText(t, error) : t('errors.unknown')}
      </p>
      <Button
        size="lg"
        onClick={() => {
          void qc.resetQueries({ predicate: (q) => q.state.status === 'error' })
          reset()
          void router.invalidate()
        }}
      >
        {t('common.retry')}
      </Button>
    </AuthCard>
  )
}
