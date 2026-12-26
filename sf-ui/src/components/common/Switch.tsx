/**
 * A toggle-styled checkbox, for settings that read as on/off rather than as
 * one of a set of choices.
 *
 * It is a real `<input type="checkbox">` underneath, invisible on top of the
 * track: the switch is only paint, so keyboard focus, the space bar, form
 * semantics and screen readers all keep working without being reimplemented.
 *
 * Ported from ~/cwclock's Switch.
 *
 * onChange receives the new state, not the change event. It takes a `checked`
 * value, so it gives one back - and the alternative had gone wrong three times
 * out of five here: a handler written as `(value) => ...` was handed an event
 * object, which is truthy whichever way the switch was flipped, so the toggle
 * turned on once and then sat there.
 */
type SwitchProps = {
  checked?: boolean;
  onChange?: (value: boolean) => void;
  disabled?: boolean;
  id?: string;
  [key: string]: any;
};

export default function Switch({ checked, onChange, disabled, id, ...props }: SwitchProps) {
  return (
    <span className="sf-switch">
      <input
        id={id}
        type="checkbox"
        className="sf-switch-input"
        checked={checked}
        onChange={(event) => onChange?.(event.target.checked)}
        disabled={disabled}
        {...props}
      />
      <span className="sf-switch-thumb" />
    </span>
  );
}
