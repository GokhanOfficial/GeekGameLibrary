import { useState, type FormEvent } from 'react'
import { useTranslation } from 'react-i18next'
import { useGroups } from '@/api/groups'
import { useMe, useUpdateMe } from '@/api/queries'
import type { Locale, Theme, User } from '@/api/types'
import { Avatar } from '@/components/member/Avatar'
import { Page, Section } from '@/components/page/Page'
import { Button } from '@/components/ui/button'
import { Field, SelectField } from '@/components/ui/fields'
import { useToast } from '@/components/ui/toast'
import { ToggleGroup, ToggleGroupItem } from '@/components/ui/toggle-group'
import { errorText } from '@/lib/errors'
import { cssVars } from '@/lib/members'
import { usePreferences } from '@/lib/preferences'
import { useTheme } from '@/lib/theme'
import { SecuritySections } from './SecuritySections'

const HUES = [5, 40, 70, 110, 160, 200, 230, 255, 285, 300, 330, 350]

/** `/settings`: profile, preferences and sign-in security. */
export function SettingsPage() {
  const { t } = useTranslation()
  const user = useMe().data?.user
  if (!user) return null
  return (
    <Page title={t('settings.title')} lead={t('settings.lead')}>
      <ProfileSection user={user} />
      <PreferencesSection user={user} />
      <SecuritySections />
    </Page>
  )
}

function ProfileSection({ user }: { user: User }) {
  const { t } = useTranslation()
  const toast = useToast()
  const update = useUpdateMe()
  const [name, setName] = useState(user.displayName)
  const [hue, setHue] = useState(user.avatarHue)
  const [localError, setLocalError] = useState<string | null>(null)
  const trimmed = name.trim()
  const dirty = trimmed !== user.displayName || hue !== user.avatarHue

  const submit = (e: FormEvent) => {
    e.preventDefault()
    if (trimmed.length < 1 || trimmed.length > 64) {
      setLocalError(t('errors.display_name_length'))
      return
    }
    update.mutate({ displayName: trimmed, avatarHue: hue }, { onSuccess: () => toast(t('settings.profile.saved')) })
  }

  return (
    <Section title={t('settings.profile.title')} lead={t('settings.profile.lead')}>
      <form className="form-stack" onSubmit={submit} noValidate>
        <div className="profile-grid">
          <div className="profile-preview">
            <Avatar name={trimmed || user.displayName} hue={hue} size={72} decorative />
            <span>@{user.username}</span>
          </div>
          <div className="form-stack">
            <Field
              label={t('auth.displayName')}
              value={name}
              onChange={(v) => {
                setName(v)
                setLocalError(null)
              }}
              maxLength={64}
              autoComplete="nickname"
              hint={t('settings.profile.nameHint')}
              error={localError ?? (update.error ? errorText(t, update.error) : null)}
            />
            <HuePicker hue={hue} onChange={setHue} />
          </div>
        </div>
        <div className="form-foot">
          <Button type="submit" disabled={!dirty || update.isPending}>
            {update.isPending ? t('common.saving') : t('common.save')}
          </Button>
        </div>
      </form>
    </Section>
  )
}

function HuePicker({ hue, onChange }: { hue: number; onChange: (h: number) => void }) {
  const { t } = useTranslation()
  return (
    <fieldset className="hue">
      <legend>{t('settings.profile.color')}</legend>
      <div className="swatches">
        {HUES.map((h) => (
          <button
            key={h}
            type="button"
            className="swatch"
            style={cssVars({ '--h': h })}
            aria-pressed={hue === h}
            aria-label={t('settings.profile.colorOption', { n: h })}
            onClick={() => onChange(h)}
          />
        ))}
      </div>
      <input
        type="range"
        className="hue-range"
        min={0}
        max={359}
        value={hue}
        aria-label={t('settings.profile.colorSlider')}
        onChange={(e) => onChange(Number(e.target.value))}
      />
      <small>{t('settings.profile.colorHint')}</small>
    </fieldset>
  )
}

function PreferencesSection({ user }: { user: User }) {
  const { t } = useTranslation()
  const toast = useToast()
  const update = useUpdateMe()
  const updateObscure = useUpdateMe()
  const prefs = usePreferences()
  const groups = useGroups()
  const [theme] = useTheme()

  const options = [
    { value: '', label: t('settings.prefs.defaultMine') },
    ...(groups.data ?? []).map((g) => ({ value: String(g.id), label: g.name })),
  ]

  return (
    <Section title={t('settings.prefs.title')}>
      <div className="form-stack">
        <SelectField
          label={t('settings.prefs.defaultGroup')}
          hint={t('settings.prefs.defaultGroupHint')}
          value={user.defaultGroupId === null ? '' : String(user.defaultGroupId)}
          options={options}
          disabled={update.isPending}
          error={update.error ? errorText(t, update.error) : null}
          onChange={(v) =>
            update.mutate(
              { defaultGroupId: v === '' ? null : Number(v) },
              { onSuccess: () => toast(t('settings.prefs.defaultSaved')) },
            )
          }
        />

        <div className="pref">
          <span id="pref-lang" className="pref-label">
            {t('language.label')}
          </span>
          <ToggleGroup
            type="single"
            className="text"
            aria-labelledby="pref-lang"
            value={user.locale ?? 'system'}
            onValueChange={(v) => v && prefs.setLocale(v === 'system' ? null : (v as Locale))}
          >
            <ToggleGroupItem value="system">{t('theme.system')}</ToggleGroupItem>
            <ToggleGroupItem value="en">{t('language.en')}</ToggleGroupItem>
            <ToggleGroupItem value="tr">{t('language.tr')}</ToggleGroupItem>
          </ToggleGroup>
        </div>

        <div className="pref">
          <span id="pref-theme" className="pref-label">
            {t('theme.label')}
          </span>
          <ToggleGroup
            type="single"
            className="text"
            aria-labelledby="pref-theme"
            value={theme}
            onValueChange={(v) => v && prefs.setTheme(v as Theme)}
          >
            <ToggleGroupItem value="system">{t('theme.system')}</ToggleGroupItem>
            <ToggleGroupItem value="light">{t('theme.light')}</ToggleGroupItem>
            <ToggleGroupItem value="dark">{t('theme.dark')}</ToggleGroupItem>
          </ToggleGroup>
        </div>

        <label className="sw pref-sw">
          <span>
            <b>{t('settings.prefs.hideObscure')}</b>
            <small>{t('settings.prefs.hideObscureHint')}</small>
          </span>
          <input
            type="checkbox"
            role="switch"
            checked={user.hideObscure}
            disabled={updateObscure.isPending}
            onChange={(e) => {
              const next = e.target.checked
              updateObscure.mutate(
                { hideObscure: next },
                {
                  onSuccess: () =>
                    toast(t(next ? 'settings.prefs.hideObscureOn' : 'settings.prefs.hideObscureOff')),
                  onError: (err) => toast(errorText(t, err)),
                },
              )
            }}
          />
        </label>
      </div>
    </Section>
  )
}
