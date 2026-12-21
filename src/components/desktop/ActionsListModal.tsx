import { useEffect, useId, useState } from "react";
import {
  formatPatternLabel,
  type ActionDecision,
  type ActionInventoryItem,
  type ActionRuleStore,
  type ActionsInventory,
} from "./desktop-bridge";
import "./desktop.css";

export interface ActionsListModalProps {
  readonly open: boolean;
  readonly inventory: ActionsInventory;
  readonly store: ActionRuleStore;
  readonly onlyWillAsk: boolean;
  readonly onToggleOnlyWillAsk: (next: boolean) => void;
  readonly onAllowItem: (item: ActionInventoryItem) => void;
  readonly onBlockItem: (item: ActionInventoryItem) => void;
  readonly onBulkAllow: (items: readonly ActionInventoryItem[]) => void;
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
  onlyWillAsk,
  onToggleOnlyWillAsk,
  onAllowItem,
  onBlockItem,
  onBulkAllow,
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

  const coverageById = new Map<string, number>();
  for (const entry of inventory.ruleCoverage) {
    coverageById.set(entry.ruleId, entry.matchedCount);
  }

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
            {store.allowEverything ? (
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
              checked={store.allowEverything}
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
              onBulkAllow(selectedItems);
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
                                onAllowItem(item);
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
          {store.rules.length === 0 ? (
            <p className="desktop-muted">No saved device-local rules.</p>
          ) : (
            <ul className="desktop-list">
              {store.rules.map((rule) => {
                const count = coverageById.get(rule.id) ?? 0;
                return (
                  <li key={rule.id} className="desktop-action-row">
                    <div className="desktop-action-top">
                      <span>{formatPatternLabel(rule.pattern)}</span>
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
