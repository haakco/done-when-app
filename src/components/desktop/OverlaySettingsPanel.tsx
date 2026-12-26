import { useId } from "react";
import {
  formatOverlayBackground,
  type OverlaySettings,
  type PlatformCapabilities,
} from "./desktop-bridge";
import "./desktop.css";

const LOW_OPACITY_THRESHOLD = 75;

export interface OverlaySettingsPanelProps {
  readonly settings: OverlaySettings;
  readonly capabilities: PlatformCapabilities;
  readonly onChange: (next: OverlaySettings) => void;
  readonly onReset: () => void;
  readonly onSnapRightQuarter?: (() => void) | undefined;
}

export function OverlaySettingsPanel({
  settings,
  capabilities,
  onChange,
  onReset,
  onSnapRightQuarter,
}: OverlaySettingsPanelProps) {
  const headingId = useId();
  const colorId = useId();
  const colorTextId = useId();
  const opacityId = useId();
  const topId = useId();
  const clickThroughId = useId();

  const isLowOpacity = settings.opacity < LOW_OPACITY_THRESHOLD;
  const previewBackground = formatOverlayBackground(
    settings.backgroundColor,
    settings.opacity,
  );
  const colorInputValue = /^#[0-9a-fA-F]{6}$/.test(settings.backgroundColor)
    ? settings.backgroundColor
    : "#000000";

  return (
    <section className="desktop-panel" aria-labelledby={headingId}>
      <div className="desktop-panel-header">
        <h2 id={headingId} className="desktop-panel-title">
          Overlay settings
        </h2>
        <button type="button" className="desktop-btn" onClick={onReset}>
          Reset to Meeting HUD
        </button>
      </div>

      <div className="desktop-field">
        <label htmlFor={colorId} className="desktop-label">
          Background colour
        </label>
        <div className="desktop-color-controls">
          <input
            id={colorId}
            type="color"
            className="desktop-color-input"
            value={colorInputValue}
            disabled={!capabilities.transparencySupported}
            aria-label="Pick HUD background colour"
            onChange={(event) => {
              onChange({ ...settings, backgroundColor: event.target.value });
            }}
          />
          <input
            id={colorTextId}
            type="text"
            className="desktop-input"
            value={settings.backgroundColor}
            disabled={!capabilities.transparencySupported}
            aria-label="Background colour hex value"
            spellCheck={false}
            onChange={(event) => {
              onChange({ ...settings, backgroundColor: event.target.value });
            }}
          />
        </div>
      </div>

      <div className="desktop-field">
        <div className="desktop-field-row">
          <label htmlFor={opacityId} className="desktop-label">
            Background opacity
          </label>
          <span className="desktop-muted" data-testid="overlay-opacity-value">
            {settings.opacity}%
          </span>
        </div>
        <input
          id={opacityId}
          type="range"
          min={0}
          max={100}
          step={1}
          className="desktop-range"
          value={settings.opacity}
          disabled={!capabilities.transparencySupported}
          aria-valuetext={`${settings.opacity}%`}
          onChange={(event) => {
            onChange({ ...settings, opacity: Number(event.target.value) });
          }}
        />
        {!capabilities.transparencySupported &&
        capabilities.transparencyReason ? (
          <p className="desktop-reason">{capabilities.transparencyReason}</p>
        ) : null}
      </div>

      <div
        className="desktop-overlay-preview"
        data-testid="overlay-preview"
        data-low-opacity={isLowOpacity ? "true" : "false"}
      >
        <div
          className="desktop-overlay-preview-surface"
          style={{ background: previewBackground }}
        >
          <span className="desktop-overlay-preview-text">
            Agenda: Check-in · 12m remaining
          </span>
          <span className="desktop-overlay-preview-status">
            On pace · text stays opaque
          </span>
        </div>
      </div>

      <div className="desktop-field">
        <label
          htmlFor={topId}
          className="desktop-checkbox-row"
          data-disabled={!capabilities.alwaysOnTopSupported ? "true" : "false"}
        >
          <input
            id={topId}
            type="checkbox"
            className="desktop-checkbox"
            checked={settings.alwaysOnTop}
            disabled={!capabilities.alwaysOnTopSupported}
            onChange={(event) => {
              onChange({ ...settings, alwaysOnTop: event.target.checked });
            }}
          />
          <span>Always on top</span>
        </label>
        {!capabilities.alwaysOnTopSupported &&
        capabilities.alwaysOnTopReason ? (
          <p className="desktop-reason">{capabilities.alwaysOnTopReason}</p>
        ) : null}

        <label
          htmlFor={clickThroughId}
          className="desktop-checkbox-row"
          data-disabled={
            !capabilities.clickThroughSupported ? "true" : "false"
          }
        >
          <input
            id={clickThroughId}
            type="checkbox"
            className="desktop-checkbox"
            checked={settings.clickThrough}
            disabled={!capabilities.clickThroughSupported}
            onChange={(event) => {
              onChange({ ...settings, clickThrough: event.target.checked });
            }}
          />
          <span>Click-through empty area</span>
        </label>
        <p className="desktop-muted" data-testid="click-through-escape-hint">
          Press Ctrl+Shift+K / Cmd+Shift+K or use the app menu to exit
          click-through.
        </p>
        {!capabilities.clickThroughSupported &&
        capabilities.clickThroughReason ? (
          <p className="desktop-reason">{capabilities.clickThroughReason}</p>
        ) : null}
      </div>

      {onSnapRightQuarter ? (
        <div className="desktop-field">
          <div className="desktop-btn-row">
            <button
              type="button"
              className="desktop-btn"
              disabled={!capabilities.positioningSupported}
              onClick={onSnapRightQuarter}
            >
              Snap to right quarter
            </button>
          </div>
          {!capabilities.positioningSupported &&
          capabilities.positioningReason ? (
            <p className="desktop-reason">{capabilities.positioningReason}</p>
          ) : null}
        </div>
      ) : null}
    </section>
  );
}
