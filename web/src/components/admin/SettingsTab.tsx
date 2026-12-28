import { Lock, RefreshCw } from 'lucide-react'
import { useState, type FormEvent } from 'react'
import { useTranslation } from 'react-i18next'
import { useAdminSettings, useRefreshAdminBanners, useUpdateAdminSettings } from '@/api/admin'
import { useRefreshAdminGiveaways } from '@/api/giveaways'
import type { SettingEntry } from '@/api/types'
import { Notice, Section } from '@/components/page/Page'
import { Badge } from '@/components/ui/badge'
import { Button } from '@/components/ui/button'
import { Field } from '@/components/ui/fields'
import { useToast } from '@/components/ui/toast'
import { errorText } from '@/lib/errors'

const ORDER = [
  'sync.interval', 'igdb.client_id', 'igdb.client_secret', 'steam.api_key', 'steamgriddb.api_key',
  'giveaway.sources', 'itad.api_key',
]
/** Duration such as 12h, 90m or 1h30m; the server enforces the 15m to 720h range. */
const DURATION = /^(\d+(\.\d+)?(h|m|s))+$/

function isSecret(entry: SettingEntry): entry is SettingEntry & { value: { set: boolean } } {
  return typeof entry.value === 'object' && entry.value !== null && 'set' in entry.value
}

/** Runtime settings (D20): values set in the environment are locked; the rest can be edited here. */
export function SettingsTab() {
  const { t } = useTranslation()
  const settings = useAdminSettings()
  const keys = Object.keys(settings.data ?? {}).sort((a, b) => {
    const ia = ORDER.indexOf(a)
    const ib = ORDER.indexOf(b)
    return (ia < 0 ? 99 : ia) - (ib < 0 ? 99 : ib) || a.localeCompare(b)
  })

  return (
    <Section title={t('admin.settings.title')} lead={t('admin.settings.lead')}>
      {settings.isPending ? (
        <Notice role="status">{t('common.loading')}</Notice>
      ) : settings.isError || !settings.data ? (
        <Notice role="alert">{t('admin.settings.error')}</Notice>
      ) : (
        <ul className="rows settings-list">
          {keys.map((key) => {
            const entry = settings.data[key]
            return entry ? <SettingRow key={key} settingKey={key} entry={entry} /> : null
          })}
        </ul>
      )}
    </Section>
  )
}

function SettingRow({ settingKey, entry }: { settingKey: string; entry: SettingEntry }) {
  const { t } = useTranslation()
  const toast = useToast()
  const update = useUpdateAdminSettings()
  const refreshBanners = useRefreshAdminBanners()
  const refreshGiveaways = useRefreshAdminGiveaways()
  const secret = isSecret(entry)
  const editable = !entry.locked && !secret
  const stored = typeof entry.value === 'string' || typeof entry.value === 'number' ? String(entry.value) : ''
  const [draft, setDraft] = useState(stored)
  const [localError, setLocalError] = useState<string | null>(null)
  const [seen, setSeen] = useState(stored)
  // Follow the server value after a save or reset.
  if (seen !== stored) {
    setSeen(stored)
    setDraft(stored)
  }

  const label = t(`admin.settings.keys.${settingKey}.label`, { defaultValue: settingKey })
  const description = t(`admin.settings.keys.${settingKey}.desc`, { defaultValue: '' })

  const save = (e: FormEvent) => {
    e.preventDefault()
    const value = draft.trim()
    if (settingKey === 'sync.interval' && !DURATION.test(value)) {
      setLocalError(t('admin.settings.keys.sync.interval.invalid'))
      return
    }
    setLocalError(null)
    update.mutate({ [settingKey]: value }, { onSuccess: () => toast(t('admin.settings.saved', { name: label })) })
  }

  const reset = () =>
    update.mutate({ [settingKey]: null }, { onSuccess: () => toast(t('admin.settings.resetDone', { name: label })) })

  return (
    <li className="row-item setting">
      <div className="row-main">
        <div className="row-title">
          <b>{label}</b>
          <code className="skey">{settingKey}</code>
          {entry.locked && (
            <Badge tone="warn" title={t(`admin.settings.source.${entry.source}`)}>
              <Lock size={11} strokeWidth={2.4} aria-hidden="true" />
              {t('admin.settings.locked')}
            </Badge>
          )}
          {!entry.locked && !secret && <Badge>{t(`admin.settings.source.${entry.source}`)}</Badge>}
        </div>
        {description && <p className="row-sub">{description}</p>}

        {secret && (
          <p className="setting-value">
            <Badge tone={entry.value.set ? 'ok' : 'neutral'}>
              {entry.value.set ? t('admin.settings.secretSet') : t('admin.settings.secretUnset')}
            </Badge>
            <span className="row-sub">{t('admin.settings.secretNote')}</span>
          </p>
        )}

        {settingKey === 'steamgriddb.api_key' && (
          <div className="setting-acts">
            <Button
              type="button"
              size="sm"
              variant="outline"
              disabled={refreshBanners.isPending}
              onClick={() =>
                refreshBanners.mutate(undefined, {
                  onSuccess: (res) =>
                    toast(
                      res.steamgriddbEnabled
                        ? t('admin.settings.bannersQueued', { count: res.queued })
                        : t('admin.settings.bannersRestored'),
                    ),
                  onError: (err) => toast(errorText(t, err)),
                })
              }
            >
              <RefreshCw size={14} aria-hidden="true" />
              {refreshBanners.isPending ? t('admin.settings.refreshingBanners') : t('admin.settings.refreshBanners')}
            </Button>
          </div>
        )}

        {settingKey === 'itad.api_key' && (
          <div className="setting-acts">
            <Button
              type="button"
              size="sm"
              variant="outline"
              disabled={refreshGiveaways.isPending}
              onClick={() =>
                refreshGiveaways.mutate(undefined, {
                  onSuccess: (res) =>
                    toast(t(res.queued ? 'admin.settings.giveawaysQueued' : 'admin.settings.giveawaysNotQueued'), 'info'),
                  onError: (err) => toast(errorText(t, err), 'error'),
                })
              }
            >
              <RefreshCw size={14} aria-hidden="true" />
              {t('admin.settings.refreshGiveaways')}
            </Button>
          </div>
        )}

        {!secret && entry.locked && (
          <p className="setting-value">
            <code>{stored || '—'}</code>
            <span className="row-sub">{t('admin.settings.lockedNote', { source: t(`admin.settings.source.${entry.source}`) })}</span>
          </p>
        )}

        {editable && (
          <form className="setting-form" onSubmit={save} noValidate>
            <Field
              label={label}
              className="sr-label"
              value={draft}
              onChange={(v) => {
                setDraft(v)
                setLocalError(null)
                if (update.error) update.reset()
              }}
              autoComplete="off"
              error={localError ?? (update.error ? errorText(t, update.error) : null)}
              hint={t(`admin.settings.keys.${settingKey}.hint`, { defaultValue: '' }) || undefined}
            />
            <div className="setting-acts">
              <Button type="submit" size="sm" disabled={update.isPending || draft.trim() === stored || !draft.trim()}>
                {update.isPending ? t('common.saving') : t('common.save')}
              </Button>
              {entry.source === 'db' && (
                <Button type="button" size="sm" variant="outline" disabled={update.isPending} onClick={reset}>
                  {t('admin.settings.reset')}
                </Button>
              )}
            </div>
          </form>
        )}
      </div>
    </li>
  )
}
