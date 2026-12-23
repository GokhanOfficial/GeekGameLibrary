import { useTranslation } from 'react-i18next'

/** Shown in place of a page whose code or data is still on its way. */
export function PagePending() {
  const { t } = useTranslation()
  return (
    <div className="page-pending" role="status" aria-label={t('common.loading')}>
      <span className="more-spin" aria-hidden="true" />
    </div>
  )
}
