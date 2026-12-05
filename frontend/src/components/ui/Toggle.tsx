'use client';
import React from 'react';

// A switch needs a name for screen readers. label shows one next to it.
// ariaLabel names it when the visible text is somewhere else.
type ToggleProps = {
  checked: boolean;
  onChange: (v: boolean) => void;
} & ({ label: string; ariaLabel?: string } | { label?: string; ariaLabel: string });

// A button gives focus, Space and Enter from the browser. The label wraps it,
// so clicking the label text toggles it too.
const Toggle: React.FC<ToggleProps> = ({ checked, onChange, label, ariaLabel }) => (
  <label style={{ display: 'flex', alignItems: 'center', gap: 10, cursor: 'pointer' }}>
    <button
      type="button"
      role="switch"
      aria-checked={checked}
      aria-label={ariaLabel}
      onClick={() => onChange(!checked)}
      style={{
        width: 36, height: 20, borderRadius: 10, padding: 0, cursor: 'pointer',
        background: checked ? 'var(--c-accent)' : 'var(--c-bg-subtle)',
        border: `1px solid ${checked ? 'var(--c-accent)' : 'var(--c-border)'}`,
        position: 'relative', transition: 'all 0.2s', flexShrink: 0,
      }}
    >
      <span style={{ position: 'absolute', top: 2, left: checked ? 18 : 2, width: 14, height: 14, borderRadius: '50%', background: '#fff', transition: 'left 0.2s' }}/>
    </button>
    {label && <span style={{ fontSize: 13, color: 'var(--c-fg)' }}>{label}</span>}
  </label>
);

export default Toggle;
