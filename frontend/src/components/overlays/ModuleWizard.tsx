'use client';
import React, { useState, useEffect, useRef } from 'react';
import { IconX, IconCheck, IconSearch, IconPackage, IconGlobe, IconLock, IconAlert } from '../icons';
import Btn from '../ui/Button';
import Input from '../ui/Input';
import Toggle from '../ui/Toggle';
import Select from '../ui/Select';
import CodeBlock from '../ui/CodeBlock';
import Card from '../ui/Card';

import { getUsername } from '../../lib/auth';
import { DOMAIN } from '../../lib/config';
import { rpcFetch } from '../../lib/rpc';

interface ModuleWizardProps {
  onClose: () => void;
  onCreated: (owner: string, name: string) => void;
}

const STEPS = ['Identity', 'Dependencies', 'Configuration', 'Review', 'Published'];

const LINT_PRESETS = [
  { id: 'DEFAULT',  label: 'DEFAULT',  desc: 'Recommended rules for most teams' },
  { id: 'BASIC',    label: 'BASIC',    desc: 'A smaller, more permissive set' },
  { id: 'MINIMAL',  label: 'MINIMAL',  desc: 'Only the most critical checks' },
  { id: 'COMMENTS', label: 'COMMENTS', desc: 'DEFAULT + all comment rules' },
  { id: 'NONE',     label: 'NONE',     desc: 'No lint, for files you do not control' },
];

// A module as ListModules returns it, only the fields the search shows.
interface DepResult {
  name: string;
  ownerName: string;
  description?: string;
  visibility?: string;
}

// withDeps adds a deps list to a buf.yaml. deps is a top-level key, so it can
// go at the end.
function withDeps(yaml: string, deps: string[]): string {
  if (!deps.length) return yaml;
  const base = yaml.endsWith('\n') ? yaml : yaml + '\n';
  return base + ['deps:', ...deps.map(d => `  - ${d}`)].join('\n') + '\n';
}

function cleanError(msg: string): string {
  // Convert raw DB constraint errors to readable messages
  // e.g. "Key (name)=(googleapis/testt) already exists."
  const m = msg.match(/Key \([^)]+\)=\(([^)]+)\) already exists/i);
  if (m) return `Module '${m[1]}' already exists.`;
  return msg;
}

const ModuleWizard: React.FC<ModuleWizardProps> = ({ onClose, onCreated }) => {
  // Derive owner from cookie directly - store may not be hydrated yet
  const currentUser = getUsername() || '';

  const [ownerOptions, setOwnerOptions] = useState<{ value: string; label: string }[]>([]);
  const [owner, setOwner] = useState(currentUser);
  const [step, setStep] = useState(0);
  const [name, setName] = useState('');
  const [description, setDescription] = useState('');
  const [visibility, setVisibility] = useState<'public' | 'private'>('public');
  const [deps, setDeps] = useState<string[]>([]);
  const [depSearch, setDepSearch] = useState('');
  const [lintPreset, setLintPreset] = useState('DEFAULT');
  const [breaking, setBreaking] = useState(true);
  const [loading, setLoading] = useState(false);
  const [error, setError] = useState('');

  // Populate owner dropdown: current user + their orgs
  useEffect(() => {
    const user = getUsername() || '';
    const opts: { value: string; label: string }[] = user ? [{ value: user, label: user }] : [];
    setOwner(user);
    setOwnerOptions(opts);

    if (!user) return;
    rpcFetch<{ organizations?: { username: string }[] }>(
      '/hades.api.registry.v1.UserService/GetUser',
      { username: user }
    )
      .then(res => {
        const orgs = (res.organizations || []).map(o => ({ value: o.username, label: o.username }));
        setOwnerOptions([{ value: user, label: user }, ...orgs]);
      })
      .catch(() => {});
  }, []);

  // Live search of the registry. The server matches the text against
  // "owner/name" and returns only modules the caller may read.
  const [depResults, setDepResults] = useState<DepResult[]>([]);
  const [depSearching, setDepSearching] = useState(false);
  const [depError, setDepError] = useState('');
  const depTimer = useRef<ReturnType<typeof setTimeout> | null>(null);
  const depTerm = useRef('');

  useEffect(() => {
    if (depTimer.current) clearTimeout(depTimer.current);
    // A pasted full name starts with the registry host.
    const term = depSearch.trim().replace(new RegExp(`^${DOMAIN.replace(/[.*+?^${}()|[\]\\]/g, '\\$&')}/`), '');
    depTerm.current = term;
    setDepError('');
    if (!term) { setDepResults([]); setDepSearching(false); return; }
    setDepSearching(true);
    depTimer.current = setTimeout(() => {
      rpcFetch<{ modules?: DepResult[] }>(
        '/hades.api.registry.v1.ModuleService/ListModules',
        // The server refuses a query over 65 characters.
        { query: term.slice(0, 65), page_size: 20 }
      )
        .then(res => { if (depTerm.current === term) setDepResults(res.modules || []); })
        .catch(e => { if (depTerm.current === term) setDepError(e instanceof Error ? e.message : String(e)); })
        .finally(() => { if (depTerm.current === term) setDepSearching(false); });
    }, 400);
    return () => { if (depTimer.current) clearTimeout(depTimer.current); };
  }, [depSearch]);

  const depName = (m: DepResult) => `${DOMAIN}/${m.ownerName}/${m.name}`;
  const filteredDeps = depResults.filter(m =>
    !(m.ownerName === owner && m.name === name) && !deps.includes(depName(m)));
  const addDep = (n: string) => setDeps(d => [...d, n]);
  const remDep = (n: string) => setDeps(d => d.filter(x => x !== n));

  const bufYaml = withDeps([
    'version: v2',
    'modules:',
    '  - path: .',
    `    name: ${DOMAIN}/${owner}/${name || 'my-module'}`,
    // NONE has no lint block, like the file the server writes.
    ...(lintPreset !== 'NONE' ? ['lint:', '  use:', `    - ${lintPreset}`] : []),
    ...(breaking ? ['breaking:', '  use:', '    - FILE'] : []),
  ].join('\n'), deps);

  // The Published step shows the buf.yaml the server wrote, plus the deps the
  // user picked. If the read fails it shows the preview and says so.
  const [publishedYaml, setPublishedYaml] = useState('');
  const [publishedIsPreview, setPublishedIsPreview] = useState(false);

  const nameValid = name.trim().length >= 2 && /^[a-z][a-z0-9-]*$/.test(name);
  const canNext = step === 0 ? nameValid : true;

  // Check name availability before advancing from step 0
  const handleContinueFromStep0 = async () => {
    setError('');
    setLoading(true);
    try {
      await rpcFetch('/hades.api.registry.v1.ModuleService/GetModule', { owner, name });
      // If it succeeds, module already exists
      setError(`Module '${owner}/${name}' already exists.`);
    } catch (e) {
      const msg = e instanceof Error ? e.message : String(e);
      // not_found means name is free - proceed
      if (msg.toLowerCase().includes('not found') || msg.toLowerCase().includes('not_found')) {
        setStep(s => s + 1);
      } else {
        setError(cleanError(msg));
      }
    } finally {
      setLoading(false);
    }
  };

  // Store created module info for the View Module button
  const [createdOwner, setCreatedOwner] = useState('');
  const [createdName, setCreatedName] = useState('');

  const doCreate = async () => {
    if (!name) { setError('Module name is required'); return; }
    setLoading(true);
    setError('');
    try {
      const lintPresetMap: Record<string, string> = {
        DEFAULT:  'LINT_PRESET_DEFAULT',
        BASIC:    'LINT_PRESET_BASIC',
        MINIMAL:  'LINT_PRESET_MINIMAL',
        COMMENTS: 'LINT_PRESET_COMMENTS',
        NONE:     'LINT_PRESET_NONE',
      };
      const res = await rpcFetch<{ module?: { name?: string; ownerName?: string } }>(
        '/hades.api.registry.v1.ModuleService/CreateModuleByName',
        {
          name,
          visibility: visibility === 'private' ? 'MODULE_VISIBILITY_PRIVATE' : 'MODULE_VISIBILITY_PUBLIC',
          description,
          lint_preset:      lintPresetMap[lintPreset] ?? 'LINT_PRESET_DEFAULT',
          breaking_enabled: breaking,
        }
      );
      // name is the module alone and the owner is its own field. Splitting
      // name on "/" made the owner equal the module name.
      const newOwner = res.module?.ownerName || owner;
      const newName = res.module?.name || name;
      setCreatedOwner(newOwner);
      setCreatedName(newName);
      try {
        const file = await rpcFetch<{ content?: string }>(
          '/hades.api.registry.v1.CommitService/GetFileContent',
          { owner: newOwner, module: newName, path: 'buf.yaml' }
        );
        // content is bytes, so JSON carries it as base64. Decode as UTF-8.
        const bytes = Uint8Array.from(atob(file.content || ''), c => c.charCodeAt(0));
        setPublishedYaml(withDeps(new TextDecoder().decode(bytes), deps));
        setPublishedIsPreview(false);
      } catch {
        setPublishedYaml(bufYaml);
        setPublishedIsPreview(true);
      }
      setStep(4);
    } catch (e) {
      const msg = e instanceof Error ? e.message : String(e);
      setError(cleanError(msg));
    } finally {
      setLoading(false);
    }
  };

  return (
    <>
      <div onClick={onClose} style={{ position: 'fixed', inset: 0, background: 'rgba(0,0,0,0.5)', zIndex: 1100, backdropFilter: 'blur(2px)' }}/>
      <div style={{
        position: 'fixed', top: '50%', left: '50%', transform: 'translate(-50%,-50%)',
        width: 640, maxHeight: '90vh', background: 'var(--c-bg-default)',
        border: '1px solid var(--c-border)', borderRadius: 12,
        boxShadow: '0 24px 64px rgba(0,0,0,0.5)', zIndex: 1101,
        display: 'flex', flexDirection: 'column', overflow: 'hidden',
      }}>
        {/* Header */}
        <div style={{ padding: '20px 24px', borderBottom: '1px solid var(--c-border)', display: 'flex', alignItems: 'center', gap: 16, flexShrink: 0 }}>
          <div style={{ flex: 1 }}>
            <div style={{ fontSize: 16, fontWeight: 700, color: 'var(--c-fg)', marginBottom: 2 }}>New Module</div>

          </div>
          <button onClick={onClose} style={{ background: 'none', border: 'none', cursor: 'pointer', color: 'var(--c-fg-muted)', display: 'flex', padding: 4, borderRadius: 4 }}>
            <IconX size={15}/>
          </button>
        </div>

        {/* Progress bar */}
        <div style={{ height: 3, background: 'var(--c-border)', flexShrink: 0 }}>
          <div style={{ height: '100%', background: step === 4 ? 'var(--c-success)' : 'var(--c-accent)', width: `${((step + 1) / STEPS.length) * 100}%`, transition: 'width 0.3s, background 0.3s', borderRadius: '0 2px 2px 0' }}/>
        </div>

        {/* Step dots */}
        <div style={{ display: 'flex', gap: 0, padding: '14px 24px', borderBottom: '1px solid var(--c-border)', flexShrink: 0 }}>
          {STEPS.map((s, i) => (
            <div key={i} style={{ display: 'flex', alignItems: 'center', flex: i < STEPS.length - 1 ? 1 : 0 }}>
              <div style={{ display: 'flex', flexDirection: 'column', alignItems: 'center', gap: 4 }}>
                <div style={{
                  width: 26, height: 26, borderRadius: '50%', display: 'flex', alignItems: 'center', justifyContent: 'center',
                  fontSize: 11, fontWeight: 600, flexShrink: 0,
                  background: i < step ? 'var(--c-success)' : i === step ? 'var(--c-accent)' : 'var(--c-bg-subtle)',
                  color: i <= step ? '#fff' : 'var(--c-fg-subtle)',
                  border: `2px solid ${i === step ? 'var(--c-accent)' : i < step ? 'var(--c-success)' : 'var(--c-border)'}`,
                }}>
                  {i < step ? <IconCheck size={12}/> : i + 1}
                </div>
                <div style={{ fontSize: 10, color: i === step ? 'var(--c-accent)' : 'var(--c-fg-subtle)', fontWeight: i === step ? 600 : 400, whiteSpace: 'nowrap' }}>{s}</div>
              </div>
              {i < STEPS.length - 1 && (
                <div style={{ flex: 1, height: 2, background: i < step ? 'var(--c-success)' : 'var(--c-border)', margin: '0 6px', marginBottom: 16, transition: 'background 0.3s' }}/>
              )}
            </div>
          ))}
        </div>

        {/* Body */}
        <div style={{ flex: 1, overflowY: 'auto', padding: 24 }}>
          {error && (
            <div style={{ padding: '10px 14px', borderRadius: 6, background: 'var(--c-danger-bg)', border: '1px solid var(--c-danger)', color: 'var(--c-danger)', fontSize: 13, marginBottom: 16, display: 'flex', gap: 8 }}>
              <IconAlert size={14}/>{error}
            </div>
          )}

          {/* Step 0: Identity */}
          {step === 0 && (
            <div style={{ display: 'flex', flexDirection: 'column', gap: 18 }}>
              <div style={{ display: 'grid', gridTemplateColumns: '180px 1fr', gap: 12 }}>
                <div>
                  <label style={{ fontSize: 12, fontWeight: 500, color: 'var(--c-fg-muted)', display: 'block', marginBottom: 6 }}>Owner</label>
                  <Select
                    value={owner}
                    onChange={setOwner}
                    options={ownerOptions.length > 0 ? ownerOptions : [{ value: '', label: '(loading…)' }]}
                    style={{ width: '100%' }}
                  />
                </div>
                <div>
                  <label style={{ fontSize: 12, fontWeight: 500, color: 'var(--c-fg-muted)', display: 'block', marginBottom: 6 }}>
                    Module name <span style={{ color: 'var(--c-danger)' }}>*</span>
                  </label>
                  <Input
                    value={name}
                    onChange={setName}
                    placeholder="e.g. notifications"
                    prefix={<span style={{ fontSize: 12, fontFamily: "'IBM Plex Mono', monospace", color: 'var(--c-fg-subtle)' }}>/</span>}
                  />
                  {name && !/^[a-z][a-z0-9-]*$/.test(name) && (
                    <div style={{ fontSize: 11, color: 'var(--c-danger)', marginTop: 4 }}>Lowercase letters, numbers and hyphens only</div>
                  )}
                </div>
              </div>
              {name && /^[a-z][a-z0-9-]*$/.test(name) && (
                <div style={{ padding: '10px 14px', background: 'var(--c-bg-inset)', borderRadius: 6, border: '1px solid var(--c-border)', fontSize: 13 }}>
                  <span style={{ color: 'var(--c-fg-subtle)' }}>{DOMAIN}/</span>
                  <span style={{ color: 'var(--c-accent)', fontFamily: "'IBM Plex Mono', monospace", fontWeight: 500 }}>{owner}/{name}</span>
                </div>
              )}
              <div>
                <label style={{ fontSize: 12, fontWeight: 500, color: 'var(--c-fg-muted)', display: 'block', marginBottom: 6 }}>Description</label>
                <textarea
                  value={description}
                  onChange={e => setDescription(e.target.value)}
                  placeholder="What does this module define?"
                  rows={3}
                  style={{ width: '100%', background: 'var(--c-bg-inset)', border: '1px solid var(--c-border)', borderRadius: 6, color: 'var(--c-fg)', fontSize: 13, fontFamily: 'inherit', padding: '8px 12px', resize: 'vertical', boxSizing: 'border-box', outline: 'none' }}
                />
              </div>
              <div>
                <label style={{ fontSize: 12, fontWeight: 500, color: 'var(--c-fg-muted)', display: 'block', marginBottom: 8 }}>Visibility</label>
                <div style={{ display: 'flex', gap: 10 }}>
                  {(['public', 'private'] as const).map(v => (
                    <div key={v} onClick={() => setVisibility(v)} style={{
                      flex: 1, padding: '12px 16px', borderRadius: 8,
                      border: `2px solid ${visibility === v ? 'var(--c-accent)' : 'var(--c-border)'}`,
                      background: visibility === v ? 'var(--c-accent-bg)' : 'var(--c-bg-inset)',
                      cursor: 'pointer', transition: 'all 0.15s',
                    }}>
                      <div style={{ display: 'flex', gap: 8, alignItems: 'center', marginBottom: 4, fontSize: 13, fontWeight: 600, color: visibility === v ? 'var(--c-accent)' : 'var(--c-fg)' }}>
                        {v === 'public' ? <IconGlobe size={14}/> : <IconLock size={14}/>}
                        {v.charAt(0).toUpperCase() + v.slice(1)}
                      </div>
                      <div style={{ fontSize: 12, color: 'var(--c-fg-subtle)' }}>
                        {v === 'public' ? 'Anyone can view and depend on this module' : 'Only org members can access'}
                      </div>
                    </div>
                  ))}
                </div>
              </div>
            </div>
          )}

          {/* Step 1: Dependencies */}
          {step === 1 && (
            <div style={{ display: 'flex', flexDirection: 'column', gap: 16 }}>
              <div style={{ fontSize: 13, color: 'var(--c-fg-muted)', lineHeight: 1.6 }}>
                Add {DOMAIN} modules your protos import. Hades does not save these. They go into the <code style={{ fontFamily: "'IBM Plex Mono', monospace" }}>buf.yaml</code> shown at the end, and count after you push with that file.
              </div>
              <Input value={depSearch} onChange={setDepSearch} placeholder={`Search ${DOMAIN} registry…`} prefix={<IconSearch size={14}/>}/>
              {depError && (
                <div style={{ fontSize: 12, color: 'var(--c-danger)' }}>Search failed: {depError}</div>
              )}
              {depSearch.trim() && !depSearching && !depError && filteredDeps.length === 0 && (
                <div style={{ fontSize: 12, color: 'var(--c-fg-subtle)' }}>No module matches</div>
              )}
              {depSearch.trim() && filteredDeps.length > 0 && (
                <div style={{ border: '1px solid var(--c-border)', borderRadius: 8, overflow: 'hidden' }}>
                  {filteredDeps.map((m, i) => (
                    <div key={depName(m)} onClick={() => addDep(depName(m))}
                      style={{ padding: '11px 16px', display: 'flex', gap: 12, alignItems: 'center', cursor: 'pointer', borderBottom: i < filteredDeps.length - 1 ? '1px solid var(--c-border-muted)' : 'none' }}
                      onMouseEnter={e => (e.currentTarget as HTMLElement).style.background = 'var(--c-bg-overlay)'}
                      onMouseLeave={e => (e.currentTarget as HTMLElement).style.background = 'transparent'}
                    >
                      <code style={{ fontSize: 12, fontFamily: "'IBM Plex Mono', monospace", color: 'var(--c-accent)', flex: 1 }}>{depName(m)}</code>
                      {m.visibility === 'MODULE_VISIBILITY_PRIVATE' && (
                        <span style={{ fontSize: 11, color: 'var(--c-fg-subtle)', display: 'flex', gap: 4, alignItems: 'center' }}><IconLock size={11}/>Private</span>
                      )}
                      <span style={{ fontSize: 12, color: 'var(--c-fg-subtle)' }}>{m.description}</span>
                      <Btn size="sm" variant="ghost">Add</Btn>
                    </div>
                  ))}
                </div>
              )}
              {deps.length > 0 ? (
                <div>
                  <div style={{ fontSize: 12, fontWeight: 600, color: 'var(--c-fg-subtle)', textTransform: 'uppercase', letterSpacing: 0.6, marginBottom: 8 }}>Added ({deps.length})</div>
                  <div style={{ display: 'flex', flexDirection: 'column', gap: 6 }}>
                    {deps.map(d => (
                      <div key={d} style={{ display: 'flex', alignItems: 'center', gap: 10, padding: '9px 14px', background: 'var(--c-bg-inset)', borderRadius: 6, border: '1px solid var(--c-border)' }}>
                        <IconPackage size={13} style={{ color: 'var(--c-accent)' }}/>
                        <code style={{ fontSize: 12, fontFamily: "'IBM Plex Mono', monospace", color: 'var(--c-fg)', flex: 1 }}>{d}</code>
                        <button onClick={() => remDep(d)} style={{ background: 'none', border: 'none', cursor: 'pointer', color: 'var(--c-fg-subtle)', display: 'flex', padding: 2 }}><IconX size={12}/></button>
                      </div>
                    ))}
                  </div>
                </div>
              ) : (
                <div style={{ padding: 24, textAlign: 'center', color: 'var(--c-fg-subtle)', fontSize: 13, border: '2px dashed var(--c-border)', borderRadius: 8 }}>
                  No dependencies yet - you can add them later
                </div>
              )}
            </div>
          )}

          {/* Step 2: Configuration */}
          {step === 2 && (
            <div style={{ display: 'flex', gap: 20 }}>
              <div style={{ flex: 1, display: 'flex', flexDirection: 'column', gap: 16 }}>
                <div>
                  <div style={{ fontSize: 13, fontWeight: 600, color: 'var(--c-fg)', marginBottom: 10 }}>Lint Rules</div>
                  <div style={{ display: 'flex', flexDirection: 'column', gap: 6 }}>
                    {LINT_PRESETS.map(p => (
                      <div key={p.id} onClick={() => setLintPreset(p.id)} style={{
                        padding: '10px 14px', borderRadius: 7,
                        border: `1px solid ${lintPreset === p.id ? 'var(--c-accent)' : 'var(--c-border)'}`,
                        background: lintPreset === p.id ? 'var(--c-accent-bg)' : 'transparent',
                        cursor: 'pointer', transition: 'all 0.1s',
                      }}>
                        <div style={{ fontSize: 13, fontWeight: 500, color: lintPreset === p.id ? 'var(--c-accent)' : 'var(--c-fg)', fontFamily: "'IBM Plex Mono', monospace" }}>{p.label}</div>
                        <div style={{ fontSize: 11, color: 'var(--c-fg-subtle)', marginTop: 2 }}>{p.desc}</div>
                      </div>
                    ))}
                  </div>
                </div>
                <div>
                  <div style={{ fontSize: 13, fontWeight: 600, color: 'var(--c-fg)', marginBottom: 10 }}>Breaking Change Detection</div>
                  <Card style={{ padding: '14px 16px', display: 'flex', gap: 12, alignItems: 'center' }}>
                    <div style={{ flex: 1 }}>
                      <div style={{ fontSize: 13, fontWeight: 500, color: 'var(--c-fg)' }}>Enable file-level detection</div>
                      <div style={{ fontSize: 12, color: 'var(--c-fg-muted)', marginTop: 2 }}>Block pushes that break existing consumers</div>
                    </div>
                    <Toggle ariaLabel="Enable file-level detection" checked={breaking} onChange={setBreaking}/>
                  </Card>
                </div>
              </div>
              <div style={{ width: 240, flexShrink: 0 }}>
                <div style={{ fontSize: 12, fontWeight: 600, color: 'var(--c-fg-muted)', marginBottom: 8 }}>buf.yaml preview</div>
                <CodeBlock code={bufYaml} lang="yaml" style={{ fontSize: 11 }}/>
              </div>
            </div>
          )}

          {/* Step 3: Review */}
          {step === 3 && (
            <div style={{ display: 'flex', flexDirection: 'column', gap: 16 }}>
              <Card style={{ padding: '18px 20px' }}>
                <div style={{ fontSize: 11, color: 'var(--c-fg-subtle)', textTransform: 'uppercase', letterSpacing: 0.6, marginBottom: 12 }}>Module Summary</div>
                <div style={{ display: 'grid', gridTemplateColumns: '1fr 1fr', gap: 12 }}>
                  {([
                    ['Name', <span style={{ fontFamily: "'IBM Plex Mono', monospace", color: 'var(--c-accent)' }}>{owner}/{name}</span>],
                    ['Visibility', visibility],
                    ['Dependencies', deps.length || 'None'],
                    ['Lint Rules', lintPreset],
                    ['Breaking', breaking ? 'FILE level' : 'Disabled'],
                    ['Owner', owner],
                  ] as [string, React.ReactNode][]).map(([k, v]) => (
                    <div key={k}>
                      <div style={{ fontSize: 11, color: 'var(--c-fg-subtle)', marginBottom: 3 }}>{k}</div>
                      <div style={{ fontSize: 13, color: 'var(--c-fg)' }}>{v}</div>
                    </div>
                  ))}
                </div>
              </Card>
              <CodeBlock code={bufYaml} lang="yaml"/>
              <div style={{ padding: '12px 16px', background: 'var(--c-warning-bg)', border: '1px solid var(--c-warning)', borderRadius: 8, fontSize: 13, color: 'var(--c-warning)', display: 'flex', gap: 10 }}>
                <IconAlert size={14} style={{ marginTop: 1, flexShrink: 0 }}/> Publishing is irreversible. The module name and owner cannot be changed after creation.
              </div>
            </div>
          )}

          {/* Step 4: Success */}
          {step === 4 && (
            <div style={{ textAlign: 'center', padding: '24px 0' }}>
              <div style={{ width: 64, height: 64, borderRadius: '50%', background: 'var(--c-success-bg)', border: '2px solid var(--c-success)', display: 'flex', alignItems: 'center', justifyContent: 'center', margin: '0 auto 20px' }}>
                <IconCheck size={28} style={{ color: 'var(--c-success)' }}/>
              </div>
              <div style={{ fontSize: 20, fontWeight: 700, color: 'var(--c-fg)', marginBottom: 6, letterSpacing: -0.3 }}>Module published!</div>
              <div style={{ fontSize: 13, color: 'var(--c-fg-muted)', marginBottom: 24 }}>
                <code style={{ fontFamily: "'IBM Plex Mono', monospace", color: 'var(--c-accent)' }}>{createdOwner}/{createdName}</code> is now live on the registry.
              </div>
              <div style={{ textAlign: 'left' }}>
                <div style={{ fontSize: 12, fontWeight: 600, color: 'var(--c-fg-muted)', marginBottom: 8 }}>
                  buf.yaml{publishedIsPreview ? ' (preview, the server copy could not be read)' : ''}
                </div>
                <div data-testid="published-buf-yaml">
                  <CodeBlock code={publishedYaml} lang="yaml" style={{ fontSize: 11 }}/>
                </div>
                {deps.length > 0 && (
                  <div style={{ fontSize: 12, color: 'var(--c-fg-muted)', margin: '8px 0 12px' }}>
                    Dependencies show on the module after a push that uses this file.
                  </div>
                )}
              </div>
              <div data-testid="published-commands">
                <CodeBlock code={deps.length > 0 ? 'buf dep update\nbuf push --tag v0.1.0' : 'buf push --tag v0.1.0'} lang="bash"/>
              </div>
              <div style={{ marginTop: 20, display: 'flex', gap: 10, justifyContent: 'center' }}>
                <Btn variant="primary" onClick={() => onCreated(createdOwner, createdName)}>View Module</Btn>
                <Btn onClick={onClose}>Close</Btn>
              </div>
            </div>
          )}
        </div>

        {/* Footer */}
        {step < 4 && (
          <div style={{ padding: '16px 24px', borderTop: '1px solid var(--c-border)', display: 'flex', justifyContent: 'space-between', flexShrink: 0, background: 'var(--c-bg-overlay)' }}>
            <Btn onClick={() => { if (step > 0) setStep(s => s - 1); else onClose(); }} variant="ghost">
              {step === 0 ? 'Cancel' : '← Back'}
            </Btn>
            <div style={{ display: 'flex', gap: 10 }}>
              {step < 3 && <Btn variant="ghost" onClick={() => setStep(s => s + 1)}>Skip</Btn>}
              {step < 3 && (
                <Btn
                  variant="primary"
                  disabled={!canNext || loading}
                  onClick={step === 0 ? handleContinueFromStep0 : () => setStep(s => s + 1)}
                >
                  {loading && step === 0 ? 'Checking…' : 'Continue →'}
                </Btn>
              )}
              {step === 3 && <Btn variant="primary" onClick={doCreate} disabled={loading}>{loading ? 'Publishing…' : 'Publish Module'}</Btn>}
            </div>
          </div>
        )}
      </div>
    </>
  );
};

export default ModuleWizard;
