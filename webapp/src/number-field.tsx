import { useId, useSyncExternalStore, type ComponentProps, type ReactNode } from 'react';
import './number-field.css';

// Touch screens the size of a phone, held either way up.
const phoneQuery = '(pointer: coarse) and (max-width: 650px), (pointer: coarse) and (max-height: 500px)';
const phoneMedia = () =>
  typeof window === 'undefined' || typeof window.matchMedia !== 'function' ? undefined : window.matchMedia(phoneQuery);
function subscribePhone(change: () => void) {
  const media = phoneMedia();
  media?.addEventListener('change', change);
  return () => media?.removeEventListener('change', change);
}

/** The widest range offered as a wheel; anything wider stays a typed box. */
const wheelRange = 1000;

/**
 * The numbers on the wheel: every one for the first hundred, then every
 * fiftieth, with both ends and the current number always there. The buttons
 * reach the numbers in between.
 */
export function wheelNumbers(min: number, max: number, current: number) {
  const numbers = new Set([min, max]);
  if (Number.isSafeInteger(current)) numbers.add(current);
  for (let n = min; n <= max; n = n < min + 100 ? n + 1 : (Math.floor(n / 50) + 1) * 50) numbers.add(n);
  return [...numbers].sort((a, b) => a - b);
}

type NumberFieldProps = Omit<ComponentProps<'input'>, 'type' | 'value' | 'onChange' | 'min' | 'max'> & {
  label: ReactNode;
  value: string;
  onChange(value: string): void;
  min?: number;
  max?: number;
  /** The box may be left empty, which on a phone is one step below the smallest number. */
  allowEmpty?: boolean;
  /** False while the field is out of sight, so a long page doesn't carry every wheel's numbers. */
  shown?: boolean;
};

/**
 * A labelled number box. Phones get − and + around the number, which opens the
 * phone's own scroll wheel, unless the range is too wide for one.
 */
export function NumberField(props: NumberFieldProps) {
  const phone = useSyncExternalStore(
    subscribePhone,
    () => phoneMedia()?.matches ?? false,
    () => false,
  );
  const { label, value, onChange, min, max, shown: _shown, allowEmpty: _allowEmpty, ...input } = props;
  if (phone && min !== undefined && max !== undefined && max - min <= wheelRange)
    return <PhoneNumberField {...props} min={min} max={max} />;
  return (
    <label>
      {label}
      <input
        {...input}
        type="number"
        min={min}
        max={max}
        value={value}
        onChange={(event) => onChange(event.target.value)}
      />
    </label>
  );
}

export function PhoneNumberField({
  label,
  value,
  onChange,
  min,
  max,
  shown = true,
  allowEmpty = false,
  disabled,
  'aria-label': name,
}: NumberFieldProps & { min: number; max: number }) {
  const id = useId();
  const current = value === '' ? NaN : Number(value);
  const empty = Number.isNaN(current);
  const step = (by: number) => {
    if (allowEmpty && by < 0 && current === min) onChange('');
    else onChange(String(empty ? min : Math.min(max, Math.max(min, current + by))));
  };
  const button = (by: number, text: string, action: string, ended: boolean) => (
    <button
      type="button"
      aria-label={action}
      aria-describedby={`${id}-label`}
      disabled={disabled || ended}
      onClick={() => step(by)}
    >
      {text}
    </button>
  );
  const numbers = shown ? wheelNumbers(min, max, current) : empty ? [] : [current];
  // The label sits beside the buttons, not around them: a tap on a label
  // presses the first button inside it.
  return (
    <div className="number-field">
      <label id={`${id}-label`} htmlFor={id}>
        {label}
      </label>
      <div className="number-field-control">
        {button(-1, '−', 'Decrease', allowEmpty ? empty : current === min)}
        <select
          id={id}
          aria-label={name}
          value={value}
          disabled={disabled}
          onChange={(event) => onChange(event.target.value)}
        >
          {(allowEmpty || value === '') && <option value="" />}
          {numbers.map((number) => (
            <option key={number}>{number}</option>
          ))}
        </select>
        {button(1, '+', 'Increase', current === max)}
      </div>
    </div>
  );
}
