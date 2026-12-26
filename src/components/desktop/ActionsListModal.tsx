import { useEffect, useId, useState } from "react";
import {
  type ActionDecision,
  type ActionEffect,
  type ActionInventoryItem,
  type ActionRuleStore,
  type ActionsInventory,
} from "./desktop-bridge";
import "./desktop.css";

export interface ActionsListModalProps {
  readonly open: boolean;
  /** Null until the actions are read. */
  readonly inventory: ActionsInventory | null;
  readonly store: ActionRuleStore | null;
  readonly error: string | null;
  readonly onlyWillAsk: boolean;
  readonly onToggleOnlyWillAsk: (next: boolean) => void;
  readonly onSetDecision: (
    items: readonly ActionInventoryItem[],
    effect: ActionEffect,
  ) => void;
  readonly onDeleteRule: (ruleId: string) => void;
  readonly onSetAllowEverything: (enabled: boolean) => void;
  readonly onClose: () => void;
}

function itemKey(item: ActionInventoryItem): string {
  return `${item.typeId}::${item.sectionSlug}::${item.displayCommand}`;
}

function decisionBadge(decision: ActionDecision): {
  label: string;
  className: string;
} {
  switch (decision) {
    case "allowedByRule":
      return {
        label: "Allowed by rule",
        className: "desktop-badge desktop-badge--allowed",
      };
    case "blocked":
      return {
        label: "Blocked",
        className: "desktop-badge desktop-badge--blocked",
      };
    case "willAsk":
      return {
        label: "Will ask",
        className: "desktop-badge desktop-badge--ask",
      };
  }
}

export function ActionsListModal({
  open,
  inventory,
  store,
  error,
  onlyWillAsk,
  onToggleOnlyWillAsk,
  onSetDecision,
  onDeleteRule,
  onSetAllowEverything,
  onClose,
}: ActionsListModalProps) {
  const headingId = useId();
  const filterId = useId();
  const allowAllId = useId();
  const [selectedKeys, setSelectedKeys] = useState<ReadonlySet<string>>(
    () => new Set(),
  );
  const [confirmingAllowAll, setConfirmingAllowAll] = useState(false);

  useEffect(() => {
    if (!open) {
      return;
    }
    function handleKeyDown(event: KeyboardEvent): void {
      if (event.key === "Escape") {
        onClose();
      }
    }
    window.addEventListener("keydown", handleKeyDown);
    return () => {
      window.removeEventListener("keydown", handleKeyDown);
    };
  }, [open, onClose]);

  if (!open) {
    return null;
  }

  const coverageById = new Map(
    (inventory?.ruleCoverage ?? []).map((entry) => [entry.ruleId, entry]),
  );
  const isVisible = (item: ActionInventoryItem): boolean =>
    !onlyWillAsk || item.decision === "willAsk";
  const groups = (inventory?.groups ?? [])
    .map((group) => ({
      ...group,
      sections: group.sections.filter((section) => section.items.some(isVisible)),
    }))
    .filter((group) => group.sections.length > 0);
  const visibleItems = groups.flatMap((group) =>
    group.sections.flatMap((section) => section.items.filter(isVisible)),
  );

  const selectedItems = visibleItems.filter((item) =>
    selectedKeys.has(itemKey(item)),
  );

  function toggleSelection(key: string): void {
    setSelectedKeys((prev) => {
      const next = new Set(prev);
      if (next.has(key)) {
        next.delete(key);
      } else {
        next.add(key);
      }
      return next;
    });
  }

  function handleAllowEverythingToggle(checked: boolean): void {
    if (checked) {
      setConfirmingAllowAll(true);
      return;
    }
    setConfirmingAllowAll(false);
    onSetAllowEverything(false);
  }

  return (
    <div className="desktop-backdrop">
      <div
        role="dialog"
        aria-modal="true"
        aria-labelledby={headingId}
        className="desktop-modal"
      >
        <div className="desktop-panel-header">
          <div className="desktop-btn-row">
            <h2 id={headingId} className="desktop-panel-title">
              Actions
            </h2>
            {store?.allowEverything ? (
              <span className="desktop-badge desktop-badge--ask">
                all actions allowed
              </span>
            ) : null}
          </div>
          <button type="button" className="desktop-btn" onClick={onClose}>
            Close
          </button>
        </div>

        {error ? (
          <p className="desktop-library-error" role="alert">
            {error}
          </p>
        ) : null}

        <div className="desktop-toolbar">
          <label htmlFor={filterId} className="desktop-checkbox-row">
            <input
              id={filterId}
              type="checkbox"
              className="desktop-checkbox"
              checked={onlyWillAsk}
              onChange={(event) => {
                onToggleOnlyWillAsk(event.target.checked);
              }}
            />
            <span>Will ask ({inventory?.willAskCount ?? 0})</span>
          </label>

          <label htmlFor={allowAllId} className="desktop-checkbox-row">
            <input
              id={allowAllId}
              type="checkbox"
              className="desktop-checkbox"
              checked={store?.allowEverything ?? false}
              disabled={!store}
              onChange={(event) => {
                handleAllowEverythingToggle(event.target.checked);
              }}
            />
            <span>Allow everything</span>
          </label>

          <button
            type="button"
            className="desktop-btn desktop-btn--allow"
            disabled={selectedItems.length === 0}
            onClick={() => {
              onSetDecision(selectedItems, "allow");
              setSelectedKeys(new Set());
            }}
          >
            Allow selected ({selectedItems.length})
          </button>
        </div>

        {confirmingAllowAll ? (
          <div className="desktop-confirm-banner" role="alert">
            <span>
              Allow every non-blocked action on this device without prompting?
              Deny rules still block actions.
            </span>
            <div className="desktop-btn-row">
              <button
                type="button"
                className="desktop-btn desktop-btn--warn"
                onClick={() => {
                  setConfirmingAllowAll(false);
                  onSetAllowEverything(true);
                }}
              >
                Confirm allow everything
              </button>
              <button
                type="button"
                className="desktop-btn"
                onClick={() => {
                  setConfirmingAllowAll(false);
                }}
              >
                Cancel
              </button>
            </div>
          </div>
        ) : null}

        {groups.length === 0 ? (
          <p className="desktop-muted" role="status">
            {inventory || error ? "No matching action buttons." : "Reading actions…"}
          </p>
        ) : (
          groups.map((group) => (
            <section key={group.typeId} className="desktop-group">
              <h3 className="desktop-group-title">{group.typeTitle}</h3>
              {group.sections.map((section) => (
                <div key={section.sectionSlug} className="desktop-field">
                  <h4 className="desktop-section-title">
                    {section.sectionTitle}
                  </h4>
                  <ul className="desktop-list">
                    {section.items.filter(isVisible).map((item) => {
                      const key = itemKey(item);
                      const badge = decisionBadge(item.decision);
                      return (
                        <li key={key} className="desktop-action-row">
                          <div className="desktop-action-top">
                            <label className="desktop-checkbox-row">
                              <input
                                type="checkbox"
                                className="desktop-checkbox"
                                checked={selectedKeys.has(key)}
                                onChange={() => {
                                  toggleSelection(key);
                                }}
                              />
                              <span>{item.label}</span>
                            </label>
                            <span className={badge.className}>
                              {badge.label}
                            </span>
                          </div>
                          <pre className="desktop-command">
                            {item.displayCommand}
                          </pre>
                          <div className="desktop-btn-row">
                            <button
                              type="button"
                              className="desktop-btn desktop-btn--allow"
                              onClick={() => {
                                onSetDecision([item], "allow");
                              }}
                            >
                              Allow
                            </button>
                            <button
                              type="button"
                              className="desktop-btn desktop-btn--danger"
                              onClick={() => {
                                onSetDecision([item], "deny");
                              }}
                            >
                              Block
                            </button>
                          </div>
                        </li>
                      );
                    })}
                  </ul>
                </div>
              ))}
            </section>
          ))
        )}

        <section className="desktop-group">
          <h3 className="desktop-group-title">Saved rules</h3>
          {!store || store.rules.length === 0 ? (
            <p className="desktop-muted">No saved device-local rules.</p>
          ) : (
            <ul className="desktop-list">
              {store.rules.map((rule) => {
                const coverage = coverageById.get(rule.id);
                const count = coverage?.matchedCount ?? 0;
                return (
                  <li key={rule.id} className="desktop-action-row">
                    <div className="desktop-action-top">
                      <code>{coverage?.label ?? rule.id}</code>
                      <div className="desktop-btn-row">
                        <span
                          className={
                            rule.effect === "deny"
                              ? "desktop-badge desktop-badge--blocked"
                              : "desktop-badge desktop-badge--allowed"
                          }
                        >
                          {rule.effect}
                        </span>
                        <span className="desktop-muted">
                          {count} {count === 1 ? "button" : "buttons"}
                        </span>
                        <button
                          type="button"
                          className="desktop-btn desktop-btn--danger"
                          onClick={() => {
                            onDeleteRule(rule.id);
                          }}
                        >
                          Delete
                        </button>
                      </div>
                    </div>
                  </li>
                );
              })}
            </ul>
          )}
        </section>
      </div>
    </div>
  );
}
