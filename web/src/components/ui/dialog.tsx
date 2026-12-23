import { X } from 'lucide-react'
import { Dialog as DialogPrimitive } from 'radix-ui'
import { useRef, type ReactNode } from 'react'
import { useTranslation } from 'react-i18next'

// Vitrin dialog: soft surface, rounded, a bottom sheet on phones. Radix supplies
// the focus trap, Escape handling, scroll lock and aria wiring. Styles: styles/dialog.css.

export const Dialog = DialogPrimitive.Root

type ContentProps = {
  title: ReactNode
  description?: ReactNode
  size?: 'sm' | 'md' | 'lg'
  children: ReactNode
  /** Element to focus on open; defaults to the first focusable control. */
  onOpenAutoFocus?: (e: Event) => void
  /** Block closing by outside click or Escape (e.g. while a request is running). */
  locked?: boolean
}

export function DialogContent({
  title,
  description,
  size = 'md',
  children,
  onOpenAutoFocus,
  locked = false,
}: ContentProps) {
  const { t } = useTranslation()
  const contentRef = useRef<HTMLDivElement>(null)
  // Unless a field already took focus (autoFocus) or the caller chose, focus the dialog itself:
  // the title is read out and no control shows a focus ring it did not earn.
  const openFocus = (e: Event) => {
    if (onOpenAutoFocus) return onOpenAutoFocus(e)
    if (contentRef.current?.contains(document.activeElement)) return
    e.preventDefault()
    contentRef.current?.focus()
  }
  return (
    <DialogPrimitive.Portal>
      <DialogPrimitive.Overlay className="dlg-overlay" />
      <DialogPrimitive.Content
        ref={contentRef}
        className={`dlg dlg-${size}`}
        {...(description ? {} : { 'aria-describedby': undefined })}
        onOpenAutoFocus={openFocus}
        onInteractOutside={locked ? (e) => e.preventDefault() : undefined}
        onEscapeKeyDown={locked ? (e) => e.preventDefault() : undefined}
      >
        <header className="dlg-head">
          <div>
            <DialogPrimitive.Title className="dlg-title">{title}</DialogPrimitive.Title>
            {description ? (
              <DialogPrimitive.Description className="dlg-desc">{description}</DialogPrimitive.Description>
            ) : null}
          </div>
          <DialogPrimitive.Close className="ibtn dlg-close" aria-label={t('common.close')}>
            <X size={18} strokeWidth={2} aria-hidden="true" />
          </DialogPrimitive.Close>
        </header>
        <div className="dlg-body">{children}</div>
      </DialogPrimitive.Content>
    </DialogPrimitive.Portal>
  )
}
