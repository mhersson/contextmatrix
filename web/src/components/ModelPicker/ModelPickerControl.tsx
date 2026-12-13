import { useId, useRef } from 'react';
import type { FocusEvent } from 'react';
import { useMenuDismiss } from '../../hooks/useMenuDismiss';
import { ModelPicker } from './ModelPicker';
import type { ModelPickerProps } from './ModelPicker';
import { pickedMessage } from './pickerOptions';

interface ModelPickerControlProps extends Omit<ModelPickerProps, 'id'> {
  /** The button text, "+ Add model" for example. */
  label: string;
  /** The button's accessible name. */
  buttonLabel: string;
  open: boolean;
  onOpen: () => void;
  disabled?: boolean;
  /** Shown beside the disabled button and linked to it. */
  disabledReason?: string;
}

/**
 * A button that opens the model picker beside it. The picker closes on
 * Escape (focus back on the button), on a click outside the button and the
 * picker (focus stays where the click put it) and when focus leaves both.
 */
export function ModelPickerControl({ label, buttonLabel, open, onOpen, onClose, onPick, disabled = false, disabledReason, announce, ...picker }: ModelPickerControlProps) {
  const boxRef = useRef<HTMLDivElement>(null);
  const buttonRef = useRef<HTMLButtonElement>(null);
  const pickerId = useId();
  const reasonId = useId();
  const shown = open && !disabled;

  // No returnFocusTo: it would also pull focus back to the button on a click outside.
  useMenuDismiss(boxRef, shown, onClose);

  const closeToButton = () => {
    buttonRef.current?.focus();
    onClose();
  };

  const pick = (id: string) => {
    buttonRef.current?.focus();
    // A blacklist pick is a server write: its caller announces the outcome.
    if (picker.mode !== 'blacklist') announce(pickedMessage(picker.mode, id, picker.title, picker.taken));
    onPick(id);
  };

  // A blur with no new focus target (the window lost focus, a click on the
  // page background) is left to the click-outside rule.
  const onBlur = (e: FocusEvent<HTMLDivElement>) => {
    if (shown && e.relatedTarget instanceof Node && !e.currentTarget.contains(e.relatedTarget)) onClose();
  };

  const showReason = disabled && disabledReason !== undefined;

  return (
    <div className="ms-add" ref={boxRef} onBlur={onBlur}>
      <button
        ref={buttonRef}
        type="button"
        className="bf-btn-ghost bf-btn-sm"
        aria-label={buttonLabel}
        aria-expanded={shown}
        aria-haspopup="dialog"
        aria-controls={shown ? pickerId : undefined}
        aria-describedby={showReason ? reasonId : undefined}
        disabled={disabled}
        onClick={() => (shown ? onClose() : onOpen())}
      >
        {label}
      </button>
      {showReason && (
        <span className="ms-add-reason" id={reasonId}>
          {disabledReason}
        </span>
      )}
      {shown && <ModelPicker {...picker} id={pickerId} onPick={pick} onClose={closeToButton} announce={announce} />}
    </div>
  );
}
