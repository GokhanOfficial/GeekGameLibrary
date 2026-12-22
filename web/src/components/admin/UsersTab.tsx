import { ShieldCheck, UserX } from 'lucide-react'
import { useState } from 'react'
import { useTranslation } from 'react-i18next'
import { useAdminUsers, useDeleteAdminUser, useUpdateAdminUser } from '@/api/admin'
import { useMe } from '@/api/queries'
import type { AdminUser } from '@/api/types'
import { Avatar } from '@/components/member/Avatar'
import { Notice, Section } from '@/components/page/Page'
import { Badge } from '@/components/ui/badge'
import { Button } from '@/components/ui/button'
import { ConfirmDialog } from '@/components/ui/confirm-dialog'
import { useToast } from '@/components/ui/toast'
import { errorText } from '@/lib/errors'
import { formatDate } from '@/lib/format'

/** Users: disable or enable, delete. Who is an admin is decided at the sign-in service. Server refusals (last admin, self) are explained inline. */
export function UsersTab() {
  const { t, i18n } = useTranslation()
  const locale = i18n.resolvedLanguage ?? 'en'
  const toast = useToast()
  const meId = useMe().data?.user.id
  const users = useAdminUsers()
  const update = useUpdateAdminUser()
  const remove = useDeleteAdminUser()
  const [disabling, setDisabling] = useState<AdminUser | null>(null)
  const [deleting, setDeleting] = useState<AdminUser | null>(null)
  const [actionError, setActionError] = useState<string | null>(null)

  const byId = new Map((users.data ?? []).map((u) => [u.id, u]))

  const patch = (u: AdminUser, body: { disabled: boolean }, done: string, after?: () => void) => {
    setActionError(null)
    update.mutate(
      { id: u.id, ...body },
      {
        onSuccess: () => {
          toast(done)
          after?.()
        },
        onError: (err) => {
          setActionError(errorText(t, err))
          after?.()
        },
      },
    )
  }

  return (
    <Section title={t('admin.users.title')} lead={t('admin.users.lead')}>
      {actionError && (
        <p className="auth-error" role="alert">
          {actionError}
        </p>
      )}
      {users.isPending ? (
        <Notice role="status">{t('common.loading')}</Notice>
      ) : users.isError ? (
        <Notice role="alert">{t('admin.users.error')}</Notice>
      ) : (
        <ul className="rows">
          {users.data.map((u) => {
            const self = u.id === meId
            const inviter = u.invitedBy !== null ? byId.get(u.invitedBy) : undefined
            return (
              <li key={u.id} className={u.disabled ? 'row-item muted' : 'row-item'}>
                <Avatar name={u.displayName} hue={u.avatarHue} size={40} decorative />
                <div className="row-main">
                  <div className="row-title">
                    <b>{u.displayName}</b>
                    <span className="uname">@{u.username}</span>
                    {self && <span className="you">{t('common.you')}</span>}
                    {u.role === 'admin' && (
                      <Badge tone="accent">
                        <ShieldCheck size={11} strokeWidth={2.4} aria-hidden="true" />
                        {t('admin.users.role.admin')}
                      </Badge>
                    )}
                    {u.disabled && (
                      <Badge tone="danger">
                        <UserX size={11} strokeWidth={2.4} aria-hidden="true" />
                        {t('admin.users.disabled')}
                      </Badge>
                    )}
                  </div>
                  <p className="row-sub">
                    {t('admin.users.groups', { count: u.groupCount })}
                    <span aria-hidden="true"> · </span>
                    {t('admin.users.joined', { date: formatDate(u.createdAt, locale) })}
                    {inviter && (
                      <>
                        <span aria-hidden="true"> · </span>
                        {t('admin.users.invitedBy', { name: inviter.displayName })}
                      </>
                    )}
                  </p>
                </div>
                <div className="row-acts">
                  {!self &&
                    (u.disabled ? (
                      <Button
                        size="sm"
                        variant="outline"
                        onClick={() => patch(u, { disabled: false }, t('admin.users.enabledToast', { name: u.displayName }))}
                      >
                        {t('admin.users.enable')}
                        <span className="sr-only-v"> {u.displayName}</span>
                      </Button>
                    ) : (
                      <Button
                        size="sm"
                        variant="outline"
                        onClick={() => {
                          setActionError(null)
                          setDisabling(u)
                        }}
                      >
                        {t('admin.users.disable')}
                        <span className="sr-only-v"> {u.displayName}</span>
                      </Button>
                    ))}
                  {!self && (
                    <Button
                      size="sm"
                      variant="danger-outline"
                      onClick={() => {
                        remove.reset()
                        setDeleting(u)
                      }}
                    >
                      {t('admin.users.delete')}
                      <span className="sr-only-v"> {u.displayName}</span>
                    </Button>
                  )}
                </div>
              </li>
            )
          })}
        </ul>
      )}

      <ConfirmDialog
        open={disabling !== null}
        onOpenChange={(open) => !open && setDisabling(null)}
        title={t('admin.users.disableConfirm.title', { name: disabling?.displayName ?? '' })}
        description={t('admin.users.disableConfirm.body')}
        confirmLabel={t('admin.users.disable')}
        pending={update.isPending}
        error={null}
        onConfirm={() =>
          disabling &&
          patch(disabling, { disabled: true }, t('admin.users.disabledToast', { name: disabling.displayName }), () =>
            setDisabling(null),
          )
        }
      />
      <ConfirmDialog
        open={deleting !== null}
        onOpenChange={(open) => !open && setDeleting(null)}
        danger
        phrase={deleting?.username}
        title={t('admin.users.deleteConfirm.title', { name: deleting?.displayName ?? '' })}
        description={t('admin.users.deleteConfirm.body')}
        confirmLabel={t('admin.users.delete')}
        pending={remove.isPending}
        error={remove.error}
        onConfirm={() =>
          deleting &&
          remove.mutate(deleting.id, {
            onSuccess: () => {
              toast(t('admin.users.deletedToast', { name: deleting.displayName }))
              setDeleting(null)
            },
          })
        }
      />
    </Section>
  )
}
