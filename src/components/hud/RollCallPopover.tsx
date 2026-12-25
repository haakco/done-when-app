import { useEffect, useId, useRef, useState, type SubmitEvent } from "react";
import {
  validateGuestAddition,
  type RollCallData,
} from "../../lib/meeting-hud-core";

export interface RollCallPopoverProps {
  readonly rollCall: RollCallData;
  readonly onChange: (next: RollCallData) => void;
  readonly onClose: () => void;
}

const VALIDATION_MESSAGES: Readonly<Record<string, string>> = {
  empty: "Enter a participant name.",
  invalid_slug: "Use letters or numbers in the name.",
  duplicate: "That participant is already on the list.",
};

export function RollCallPopover({
  rollCall,
  onChange,
  onClose,
}: RollCallPopoverProps) {
  const inputId = useId();
  const errorId = useId();
  const dialogRef = useRef<HTMLDivElement | null>(null);
  const [guestName, setGuestName] = useState("");
  const [error, setError] = useState<string | null>(null);

  useEffect(() => {
    dialogRef.current?.focus();
  }, []);

  const presentSet = new Set(rollCall.present);
  const additionalSet = new Set(rollCall.additional);
  const allNames = [...rollCall.original, ...rollCall.additional];

  function toggleParticipant(name: string): void {
    const nextPresent = presentSet.has(name)
      ? rollCall.present.filter((entry) => entry !== name)
      : [...rollCall.present, name];
    onChange({
      ...rollCall,
      present: nextPresent,
    });
  }

  useEffect(() => {
    function handleKeyDown(event: KeyboardEvent): void {
      if (event.key === "Escape") {
        event.stopPropagation();
        onClose();
      }
    }
    window.addEventListener("keydown", handleKeyDown);
    return () => {
      window.removeEventListener("keydown", handleKeyDown);
    };
  }, [onClose]);

  function handleAddGuest(event: SubmitEvent<HTMLFormElement>): void {
    event.preventDefault();
    const check = validateGuestAddition(guestName, allNames);
    if (!check.valid) {
      setError(
        (check.reason && VALIDATION_MESSAGES[check.reason]) ||
          "Invalid participant name.",
      );
      return;
    }
    setError(null);
    setGuestName("");
    onChange({
      original: rollCall.original,
      additional: [...rollCall.additional, check.name],
      present: [...rollCall.present, check.name],
    });
  }

  return (
    <div
      ref={dialogRef}
      tabIndex={-1}
      className="hud-popover"
      role="dialog"
      aria-label="Roll call"
    >
      <div className="hud-popover-head">
        <h2 className="hud-popover-title">Roll call</h2>
        <button
          type="button"
          className="hud-chip hud-chip--quiet"
          onClick={onClose}
        >
          Close
        </button>
      </div>

      <ul className="hud-popover-list">
        {allNames.map((name) => {
          const isPresent = presentSet.has(name);
          const isGuest = additionalSet.has(name);
          return (
            <li key={name}>
              <label className="hud-popover-item">
                <input
                  type="checkbox"
                  checked={isPresent}
                  onChange={() => {
                    toggleParticipant(name);
                  }}
                />
                <span>{name}</span>
                {isGuest ? (
                  <span className="hud-popover-badge">guest</span>
                ) : null}
              </label>
            </li>
          );
        })}
      </ul>

      <form className="hud-popover-form" onSubmit={handleAddGuest} noValidate>
        <label htmlFor={inputId} className="hud-popover-label">
          Add participant
        </label>
        <div className="hud-popover-row">
          <input
            id={inputId}
            type="text"
            className="hud-input"
            placeholder="Guest name"
            value={guestName}
            aria-invalid={error !== null ? "true" : undefined}
            aria-describedby={error !== null ? errorId : undefined}
            onChange={(event) => {
              setGuestName(event.target.value);
              if (error !== null) setError(null);
            }}
          />
          <button type="submit" className="hud-chip hud-chip--select">
            Add
          </button>
        </div>
        {error !== null ? (
          <p id={errorId} className="hud-field-error" role="alert">
            {error}
          </p>
        ) : null}
      </form>
    </div>
  );
}
