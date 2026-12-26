import { useEffect, useId, useState } from "react";
import {
  type ActionDecision,
  type ActionInventoryItem,
  type ActionsInventory,
} from "./desktop-bridge";
import "./desktop.css";

export interface ActionsListModalProps {
  readonly inventory: ActionsInventory;
  readonly error: string | null;
  readonly onlyWillAsk: boolean;
  readonly onToggleOnlyWillAsk: (next: boolean) => void;
  readonly onAllow: (items: readonly ActionInventoryItem[]) => void;
  readonly onBlockItem: (item: ActionInventoryItem) => void;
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
  inventory,
  error,
  onlyWillAsk,
  onToggleOnlyWillAsk,
  onAllow,
  onBlockItem,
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
    function handleKeyDown(event: KeyboardEvent): void {
      if (event.key === "Escape") {
        onClose();
      }
    }
    window.addEventListener("keydown", handleKeyDown);
    return () => {
      window.removeEventListener("keydown", handleKeyDown);
    };
  }, [onClose]);

  const visibleItems: ActionInventoryItem[] = [];
  for (const group of inventory.groups) {
    for (const section of group.sections) {
      for (const item of section.items) {
        visibleItems.push(item);
      }
    }
  }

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
            {inventory.allowEverything ? (
              <span className="desktop-badge desktop-badge--ask">
                all actions allowed
              </span>
            ) : null}
          </div>
          <button type="button" className="desktop-btn" onClick={onClose}>
            Close
          </button>
        </div>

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
            <span>Will ask ({inventory.willAskCount})</span>
          </label>

          <label htmlFor={allowAllId} className="desktop-checkbox-row">
            <input
              id={allowAllId}
              type="checkbox"
              className="desktop-checkbox"
              checked={inventory.allowEverything}
              onChange={(event) => {
                handleAllowEverythingToggle(event.target.checked);
              }}
            />
            <span>
              Allow everything (a meeting can then run any program on this
              computer)
            </span>
          </label>

          <button
            type="button"
            className="desktop-btn desktop-btn--allow"
            disabled={selectedItems.length === 0}
            onClick={() => {
              onAllow(selectedItems);
              setSelectedKeys(new Set());
            }}
          >
            Allow selected ({selectedItems.length})
          </button>
        </div>

        {error ? (
          <p className="desktop-library-error" role="alert">
            {error}
          </p>
        ) : null}

        {confirmingAllowAll ? (
          <div className="desktop-confirm-banner" role="alert">
            <span>
              Every meeting you open, including ones other people wrote, can
              then run any program on this computer without asking. Blocked
              actions stay blocked, and commands recognised as a shell or script
              still ask, but that check can be got around.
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

        {inventory.groups.length === 0 ? (
          <p className="desktop-muted">No matching action buttons.</p>
        ) : (
          inventory.groups.map((group) => (
            <section key={group.typeId} className="desktop-group">
              <h3 className="desktop-group-title">{group.typeTitle}</h3>
              {group.sections.map((section) => (
                <div key={section.sectionSlug} className="desktop-field">
                  <h4 className="desktop-section-title">
                    {section.sectionTitle}
                  </h4>
                  <ul className="desktop-list">
                    {section.items.map((item) => {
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
                              <span>{item.sectionTitle}</span>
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
                                onAllow([item]);
                              }}
                            >
                              Allow
                            </button>
                            <button
                              type="button"
                              className="desktop-btn desktop-btn--danger"
                              onClick={() => {
                                onBlockItem(item);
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
          {inventory.rules.length === 0 ? (
            <p className="desktop-muted">No saved rules on this computer.</p>
          ) : (
            <ul className="desktop-list">
              {inventory.rules.map((rule) => (
                  <li key={rule.ruleId} className="desktop-action-row">
                    <div className="desktop-action-top">
                      <span>{rule.display}</span>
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
                          {rule.matchedCount}{" "}
                          {rule.matchedCount === 1 ? "button" : "buttons"}
                        </span>
                        <button
                          type="button"
                          className="desktop-btn desktop-btn--danger"
                          onClick={() => {
                            onDeleteRule(rule.ruleId);
                          }}
                        >
                          Delete
                        </button>
                      </div>
                    </div>
                  </li>
              ))}
            </ul>
          )}
        </section>
      </div>
    </div>
  );
}
