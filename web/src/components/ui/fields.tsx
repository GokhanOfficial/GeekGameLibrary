import { useId } from 'react'

// Form controls in the Vitrin style (pill inputs, 1.5px borders). Styles: `.field` in styles/auth.css and styles/pages.css.

type Common = {
  label: string
  hint?: string
  /** Error text; announced to assistive tech and linked to the control. */
  error?: string | null
  className?: string
}

function describedBy(id: string, hint?: string, error?: string | null) {
  const ids = [error ? `${id}-err` : null, hint ? `${id}-hint` : null].filter(Boolean)
  return ids.length ? ids.join(' ') : undefined
}

function Notes({ id, hint, error }: { id: string; hint?: string; error?: string | null }) {
  return (
    <>
      {error && (
        <small id={`${id}-err`} className="err" role="alert">
          {error}
        </small>
      )}
      {hint && <small id={`${id}-hint`}>{hint}</small>}
    </>
  )
}

type FieldProps = Common & {
  type?: 'text' | 'password' | 'number' | 'url' | 'search' | 'email'
  value: string
  onChange: (v: string) => void
  autoComplete?: string
  autoFocus?: boolean
  required?: boolean
  disabled?: boolean
  placeholder?: string
  maxLength?: number
  minLength?: number
  min?: number
  max?: number
  inputMode?: 'text' | 'numeric' | 'url'
  name?: string
  readOnly?: boolean
}

export function Field({
  label,
  hint,
  error,
  className,
  type = 'text',
  value,
  onChange,
  ...rest
}: FieldProps) {
  const id = useId()
  return (
    <div className={className ? `field ${className}` : 'field'}>
      <label htmlFor={id}>{label}</label>
      <input
        id={id}
        type={type}
        value={value}
        onChange={(e) => onChange(e.target.value)}
        aria-describedby={describedBy(id, hint, error)}
        aria-invalid={error ? true : undefined}
        spellCheck={false}
        {...rest}
      />
      <Notes id={id} hint={hint} error={error} />
    </div>
  )
}

type TextAreaProps = Common & {
  value: string
  onChange: (v: string) => void
  rows?: number
  autoFocus?: boolean
  required?: boolean
  disabled?: boolean
  placeholder?: string
  maxLength?: number
}

export function TextAreaField({ label, hint, error, className, value, onChange, rows = 4, ...rest }: TextAreaProps) {
  const id = useId()
  return (
    <div className={className ? `field ${className}` : 'field'}>
      <label htmlFor={id}>{label}</label>
      <textarea
        id={id}
        value={value}
        rows={rows}
        onChange={(e) => onChange(e.target.value)}
        aria-describedby={describedBy(id, hint, error)}
        aria-invalid={error ? true : undefined}
        spellCheck={false}
        autoComplete="off"
        autoCapitalize="off"
        {...rest}
      />
      <Notes id={id} hint={hint} error={error} />
    </div>
  )
}

type SelectProps = Common & {
  value: string
  onChange: (v: string) => void
  options: { value: string; label: string }[]
  disabled?: boolean
}

export function SelectField({ label, hint, error, className, value, onChange, options, disabled }: SelectProps) {
  const id = useId()
  return (
    <div className={className ? `field ${className}` : 'field'}>
      <label htmlFor={id}>{label}</label>
      <select
        id={id}
        value={value}
        disabled={disabled}
        onChange={(e) => onChange(e.target.value)}
        aria-describedby={describedBy(id, hint, error)}
        aria-invalid={error ? true : undefined}
      >
        {options.map((o) => (
          <option key={o.value} value={o.value}>
            {o.label}
          </option>
        ))}
      </select>
      <Notes id={id} hint={hint} error={error} />
    </div>
  )
}
