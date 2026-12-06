'use client';
import React, { useEffect, useState, Suspense } from 'react';
import { useParams, useRouter, useSearchParams } from 'next/navigation';
import Avatar from '@/components/ui/Avatar';
import Card from '@/components/ui/Card';
import CodeBlock from '@/components/ui/CodeBlock';
import Divider from '@/components/ui/Divider';
import EmptyState from '@/components/ui/EmptyState';
import PageHeader from '@/components/ui/PageHeader';
import Section from '@/components/ui/Section';
import Stat from '@/components/ui/Stat';
import Table from '@/components/ui/Table';
import Tabs from '@/components/ui/Tabs';
import Toggle from '@/components/ui/Toggle';
import Btn from '@/components/ui/Button';
import Input from '@/components/ui/Input';
import FileViewer from '@/components/ui/FileViewer';
import {
  IconBox, IconGitCommit, IconTag, IconCode, IconGlobe, IconLock, IconPackage,
  IconClock, IconBranch, IconDownload, IconStar, IconFolder, IconFile, IconChevronRight, IconAlert,
} from '@/components/icons';
import { addRecentModule } from '@/lib/auth';
import { DOMAIN } from '@/lib/config';
import { rpcFetch } from '@/lib/rpc';
import { isNotFound, formatError } from '@/lib/connectError';

interface Module { id: string; name: string; ownerId: string; visibility: string | number; description: string; defaultBranch: string; createTime?: string; updateTime?: string; lintPreset?: number | string; breakingEnabled?: boolean; }
interface Commit { id: string; commitHash: string; createTime?: string; ownerId?: string; moduleId?: string; }
interface SDK { id: string; moduleId: string; commitId?: string; language: string; plugin?: string; status?: string; outputLocation?: string; }
type FileEntryType = number | string;
interface FileEntry { name: string; path: string; type: FileEntryType; oid: string; mode: number; }

function isEntryDir(type: FileEntryType): boolean { return type === 2 || type === 'FILE_ENTRY_TYPE_DIR'; }
function isPublic(v: string | number): boolean { return v === 'MODULE_VISIBILITY_PUBLIC' || v === 1; }
function fmtDate(ts?: string): string { if (!ts) return '-'; try { return new Date(ts).toLocaleDateString(); } catch { return ts; } }

const LANG_EMOJIS: Record<string, string> = { go: '🐹', typescript: '🔷', python: '🐍', java: '☕', rust: '🦀', swift: '🦅' };
function getLangEmoji(lang: string): string { return LANG_EMOJIS[lang.toLowerCase()] ?? '📦'; }
function getInstallCmd(lang: string, owner: string, mod: string, version?: string): string {
  const ver = version ? `@${version}` : '@latest';
  switch (lang.toLowerCase()) {
    // The registry has to be the first entry in a GOPROXY chain, not the whole
    // value: every generated Go SDK imports google.golang.org/protobuf, which
    // this registry does not serve, so ",off" here leaves the SDK unresolvable.
    case 'go': return `GOPROXY=https://${DOMAIN}/go,https://proxy.golang.org,direct \\\n  GOPRIVATE=${DOMAIN}/* GONOSUMDB=${DOMAIN}/* \\\n  go get ${DOMAIN}/gen/go/${owner}/${mod}${ver}`;
    case 'typescript': return `npm install @buf/${owner}_${mod}${version ? `@${version}` : ''}`;
    case 'python': return `pip install buf-${owner}-${mod}${version ? `==${version}` : ''}`;
    default: return `# Install ${lang} SDK for ${owner}/${mod}`;
  }
}
function getUsageCode(lang: string, owner: string, mod: string): string {
  switch (lang.toLowerCase()) {
    case 'go': return `import (\n  pb "${DOMAIN}/gen/go/${owner}/${mod}/proto"\n)\n\nmsg := &pb.MyRequest{}`;
    case 'typescript': return `import { MyRequest } from "@buf/${owner}_${mod}";\n\nconst req = new MyRequest();`;
    case 'python': return `from buf_${owner}_${mod} import my_pb2\n\nreq = my_pb2.MyRequest()`;
    default: return `// See documentation for ${lang} usage examples`;
  }
}

const MODULE_TABS = [
  { id: 'overview', label: 'Overview' },
  { id: 'files', label: 'Files' },
  { id: 'commits', label: 'Commits' },
  { id: 'versions', label: 'Versions' },
  { id: 'sdks', label: 'SDKs' },
  { id: 'dependencies', label: 'Dependencies' },
  { id: 'ci', label: 'CI / Lint' },
  { id: 'settings', label: 'Settings' },
];

interface FileRowProps { icon: React.ReactNode; name: string; oid: string; isDir: boolean; isLast: boolean; nameStyle?: React.CSSProperties; onClick: () => void; }
const FileRow: React.FC<FileRowProps> = ({ icon, name, oid, isDir, isLast, nameStyle, onClick }) => {
  const [hovered, setHovered] = React.useState(false);
  return (
    <div role="button" onClick={onClick} onMouseEnter={() => setHovered(true)} onMouseLeave={() => setHovered(false)}
      style={{ display: 'flex', alignItems: 'center', gap: 10, padding: '9px 16px', borderBottom: isLast ? 'none' : '1px solid var(--c-border-muted)', cursor: 'pointer', background: hovered ? 'var(--c-bg-overlay)' : 'transparent', transition: 'background 0.1s' }}>
      {icon}
      <span style={{ flex: 1, fontSize: 13, fontFamily: "'IBM Plex Mono', monospace", color: 'var(--c-fg)', overflow: 'hidden', textOverflow: 'ellipsis', whiteSpace: 'nowrap', ...nameStyle }}>{name}</span>
      <span style={{ fontSize: 10, fontWeight: 500, color: isDir ? '#e3a14f' : 'var(--c-fg-subtle)', background: isDir ? 'rgba(227,161,79,0.1)' : 'var(--c-bg-overlay)', padding: '1px 6px', borderRadius: 4, flexShrink: 0, textTransform: 'uppercase', letterSpacing: '0.04em' }}>{isDir ? 'dir' : 'file'}</span>
      {oid && <code style={{ fontSize: 11, fontFamily: "'IBM Plex Mono', monospace", color: 'var(--c-fg-subtle)', background: 'var(--c-bg-overlay)', padding: '1px 6px', borderRadius: 4, flexShrink: 0 }}>{oid.slice(0, 7)}</code>}
    </div>
  );
};

function ModuleDetailContent() {
  const { owner = '', module: moduleName = '' } = useParams<{ owner: string; module: string }>();
  const router = useRouter();
  const searchParams = useSearchParams();

  const activeTab = searchParams.get('tab') ?? 'overview';
  const dirPath = searchParams.get('dir') ?? '';
  const openFilePath = searchParams.get('file') ?? null;
  const openFile: FileEntry | null = openFilePath
    ? { name: openFilePath.split('/').pop() ?? openFilePath, path: openFilePath, type: 1, oid: '', mode: 0 }
    : null;

  const [mod, setMod] = useState<Module | null>(null);
  const [commits, setCommits] = useState<Commit[]>([]);
  const [commitsNextToken, setCommitsNextToken] = useState('');
  const [commitsLoadingMore, setCommitsLoadingMore] = useState(false);
  const [sdks, setSdks] = useState<SDK[]>([]);
  const [sdkLang, setSdkLang] = useState<string | null>(null);
  const [sdkVersionId, setSdkVersionId] = useState<string | null>(null);
  const [loading, setLoading] = useState(true);
  const [error, setError] = useState<string | null>(null);
  const [notFound, setNotFound] = useState(false);
  const [settingsDesc, setSettingsDesc] = useState('');
  const [settingsPublic, setSettingsPublic] = useState(false);
  const [settingsLintPreset, setSettingsLintPreset] = useState('LINT_PRESET_DEFAULT');
  const [settingsBreaking, setSettingsBreaking] = useState(true);
  const [settingsSaved, setSettingsSaved] = useState(false);
  const [settingsSaving, setSettingsSaving] = useState(false);
  const [settingsError, setSettingsError] = useState<string | null>(null);
  const [dirEntries, setDirEntries] = useState<FileEntry[]>([]);
  const [dirLoading, setDirLoading] = useState(false);
  const [dirError, setDirError] = useState<string | null>(null);
  const [fileContent, setFileContent] = useState<string | null>(null);
  const [fileLoading, setFileLoading] = useState(false);
  const [fileError, setFileError] = useState<string | null>(null);

  const updateParams = (updates: Record<string, string | null>, replace = false) => {
    const params = new URLSearchParams(searchParams.toString());
    for (const [k, v] of Object.entries(updates)) {
      if (v) params.set(k, v); else params.delete(k);
    }
    const url = `/${owner}/${moduleName}?${params.toString()}`;
    if (replace) router.replace(url); else router.push(url);
  };

  const setTab = (tab: string) => updateParams({ tab, ...(tab !== 'files' ? { dir: null, file: null } : {}) });
  const navigateToDir = (path: string) => { setDirEntries([]); updateParams({ tab: 'files', dir: path || null, file: null }); };
  const openFileView = (entry: FileEntry) => { setFileContent(null); setFileError(null); updateParams({ tab: 'files', file: entry.path, dir: dirPath || null }); };

  useEffect(() => {
    if (!owner || !moduleName) return;
    setLoading(true); setError(null); setNotFound(false);
    rpcFetch<{ module: Module }>('/hades.api.registry.v1.ModuleService/GetModule', { owner, name: moduleName })
      .then(modRes => {
        const m = modRes.module;
        setMod(m);
        setSettingsDesc(m.description || '');
        setSettingsPublic(isPublic(m.visibility));
        setSettingsLintPreset(typeof m.lintPreset === 'string' ? m.lintPreset : 'LINT_PRESET_DEFAULT');
        // The API leaves out a false bool, so only an explicit true means on.
        setSettingsBreaking(m.breakingEnabled === true);
        addRecentModule({ owner, name: moduleName, fullName: `${owner}/${moduleName}`, visibility: isPublic(m.visibility) ? 'public' : 'private' });
        Promise.allSettled([
          rpcFetch<{ commits: Commit[]; nextPageToken?: string }>('/hades.api.registry.v1.CommitService/ListCommits', { owner, module: moduleName }),
          rpcFetch<{ sdkJobs: SDK[] }>('/hades.api.registry.v1.SDKService/ListSDKs', { owner, module: moduleName }),
        ]).then(([commitResult, sdkResult]) => {
          if (commitResult.status === 'fulfilled') {
            setCommits(commitResult.value.commits || []);
            setCommitsNextToken(commitResult.value.nextPageToken || '');
          }
          if (sdkResult.status === 'fulfilled') {
            const jobs = sdkResult.value.sdkJobs || [];
            setSdks(jobs);
            if (jobs.length > 0) setSdkLang(prev => prev ?? jobs[0].language);
          }
        });
      })
      .catch(e => {
        if (isNotFound(e)) setNotFound(true);
        else setError(formatError(e));
      })
      .finally(() => setLoading(false));
  }, [owner, moduleName]);

  useEffect(() => {
    if (activeTab !== 'files' || openFilePath || !owner || !moduleName) return;
    setDirLoading(true); setDirError(null);
    rpcFetch<{ entries: FileEntry[] }>('/hades.api.registry.v1.CommitService/ListModuleFiles', { owner, module: moduleName, path: dirPath })
      .then(res => setDirEntries(res.entries || []))
      .catch(e => setDirError(e.message))
      .finally(() => setDirLoading(false));
  }, [activeTab, owner, moduleName, dirPath, openFilePath]);

  useEffect(() => {
    if (!openFilePath || !owner || !moduleName) return;
    setFileLoading(true); setFileError(null); setFileContent(null);
    rpcFetch<{ content: string }>('/hades.api.registry.v1.CommitService/GetFileContent', { owner, module: moduleName, path: openFilePath })
      .then(res => setFileContent(atob(res.content || '')))
      .catch(e => setFileError(e.message))
      .finally(() => setFileLoading(false));
  }, [owner, moduleName, openFilePath]);

  if (loading) return <div style={{ display: 'flex', alignItems: 'center', justifyContent: 'center', minHeight: 300 }}><div className="status-loading">Loading module…</div></div>;
  if (notFound || (!loading && !mod && !error)) return (
    <div style={{ display: 'flex', alignItems: 'center', justifyContent: 'center', height: '100%', minHeight: 400 }}>
      <EmptyState
        icon={<IconBox size={48} />}
        title={`"${owner}/${moduleName}" not found`}
        subtitle="This module does not exist or you do not have permission to view it."
        action={<Btn variant="ghost" onClick={() => router.push(`/${owner}`)}>View profile</Btn>}
      />
    </div>
  );
  if (error) return (
    <div style={{ display: 'flex', alignItems: 'center', justifyContent: 'center', height: '100%', minHeight: 400 }}>
      <EmptyState
        icon={<IconAlert size={48} />}
        title="Something went wrong"
        subtitle={error}
        action={<Btn variant="ghost" onClick={() => router.back()}>Go back</Btn>}
      />
    </div>
  );

  if (!mod) return null;
  const pub = isPublic(mod.visibility);
  const latestCommit = commits[0] || null;
  const lintPresetByNum: Record<number, string> = { 0: 'DEFAULT', 1: 'DEFAULT', 2: 'BASIC', 3: 'MINIMAL', 4: 'COMMENTS', 5: 'NONE' };
  const lintPresetByStr: Record<string, string> = { LINT_PRESET_UNSPECIFIED: 'DEFAULT', LINT_PRESET_DEFAULT: 'DEFAULT', LINT_PRESET_BASIC: 'BASIC', LINT_PRESET_MINIMAL: 'MINIMAL', LINT_PRESET_COMMENTS: 'COMMENTS', LINT_PRESET_NONE: 'NONE' };
  const lintRule = typeof mod.lintPreset === 'string' ? (lintPresetByStr[mod.lintPreset] ?? 'DEFAULT') : (lintPresetByNum[mod.lintPreset ?? 1] ?? 'DEFAULT');
  const bufYaml = [
    'version: v2',
    'modules:',
    '  - path: .',
    `    name: ${DOMAIN}/${owner}/${moduleName}`,
    // NONE has no lint block, like the file the server writes.
    ...(lintRule !== 'NONE' ? ['lint:', '  use:', `    - ${lintRule}`] : []),
    ...(mod.breakingEnabled === true ? ['breaking:', '  use:', '    - FILE'] : []),
  ].join('\n');
  const dirSegments = dirPath ? dirPath.split('/').filter(Boolean) : [];
  const sortedEntries = [...dirEntries].sort((a, b) => { const aD = isEntryDir(a.type); const bD = isEntryDir(b.type); if (aD !== bD) return aD ? -1 : 1; return a.name.localeCompare(b.name); });

  const renderBreadcrumb = (fileEntry?: FileEntry | null) => {
    const allSegments = fileEntry ? fileEntry.path.split('/').filter(Boolean) : dirSegments;
    return (
      <div style={{ display: 'flex', alignItems: 'center', gap: 4, flexWrap: 'wrap', fontSize: 13, color: 'var(--c-fg-muted)', marginBottom: 14 }}>
        <span role="button" style={{ color: 'var(--c-accent)', cursor: 'pointer', fontFamily: "'IBM Plex Mono', monospace" }} onClick={() => navigateToDir('')}>{owner}/{moduleName}</span>
        {allSegments.map((seg, i) => {
          const isLast = i === allSegments.length - 1;
          const segPath = allSegments.slice(0, i + 1).join('/');
          const isFilename = fileEntry && isLast;
          return (
            <React.Fragment key={segPath}>
              <IconChevronRight size={12} style={{ opacity: 0.4, flexShrink: 0 }} />
              <span role={!isFilename ? 'button' : undefined} style={{ fontFamily: "'IBM Plex Mono', monospace", color: isLast ? 'var(--c-fg)' : 'var(--c-accent)', cursor: isFilename ? 'default' : 'pointer', fontWeight: isLast ? 600 : 400 }} onClick={() => { if (!isFilename) navigateToDir(segPath); }}>{seg}</span>
            </React.Fragment>
          );
        })}
      </div>
    );
  };

  const renderFiles = () => {
    if (openFile) {
      return (
        <div style={{ padding: '20px 32px' }}>
          {renderBreadcrumb(openFile)}
          {fileLoading && <div style={{ border: '1px solid var(--c-border)', borderRadius: 8, padding: '40px 20px', textAlign: 'center', color: 'var(--c-fg-muted)', fontSize: 13 }}>Loading…</div>}
          {fileError && <div style={{ border: '1px solid var(--c-border)', borderRadius: 8, padding: '40px 20px', textAlign: 'center', color: 'var(--c-danger)', fontSize: 13 }}>{fileError}</div>}
          {!fileLoading && !fileError && fileContent !== null && <FileViewer filename={openFile.name} content={fileContent} oid={openFile.oid} />}
        </div>
      );
    }
    const parentPath = dirSegments.slice(0, -1).join('/');
    return (
      <div style={{ padding: '20px 32px' }}>
        {renderBreadcrumb(null)}
        <div style={{ border: '1px solid var(--c-border)', borderRadius: 8, overflow: 'hidden', background: 'var(--c-bg-default)' }}>
          {dirPath && <FileRow icon={<IconFolder size={14} style={{ color: 'var(--c-fg-subtle)' }} />} name=".." oid="" isDir isLast={!dirLoading && sortedEntries.length === 0} onClick={() => navigateToDir(parentPath)} />}
          {dirLoading && <div style={{ padding: '32px 20px', textAlign: 'center', color: 'var(--c-fg-muted)', fontSize: 13 }}>Loading…</div>}
          {dirError && <div style={{ padding: '32px 20px', textAlign: 'center', color: 'var(--c-danger)', fontSize: 13 }}>{dirError}</div>}
          {!dirLoading && !dirError && sortedEntries.length === 0 && !dirPath && <div style={{ padding: '32px 20px', textAlign: 'center', color: 'var(--c-fg-muted)', fontSize: 13 }}>No files found. Push your first commit to see files here.</div>}
          {!dirLoading && !dirError && sortedEntries.map((entry, i) => {
            const dir = isEntryDir(entry.type);
            return <FileRow key={entry.path} icon={dir ? <IconFolder size={14} style={{ color: '#e3a14f' }} /> : <IconFile size={14} style={{ color: 'var(--c-fg-subtle)' }} />} name={entry.name} oid={entry.oid} isDir={dir} isLast={i === sortedEntries.length - 1} nameStyle={{ color: dir ? 'var(--c-accent)' : 'var(--c-fg)' }} onClick={() => dir ? navigateToDir(entry.path) : openFileView(entry)} />;
          })}
        </div>
      </div>
    );
  };

  return (
    <div style={{ flex: 1, overflowY: 'auto' }}>
      <PageHeader
        breadcrumb={[
          { label: 'Registry', onClick: () => router.push('/') },
          { label: owner, onClick: () => router.push(`/${owner}`) },
          { label: moduleName },
        ]}
        title={<span style={{ fontFamily: "'IBM Plex Mono', monospace", fontSize: 18 }}>{owner}/{moduleName}</span>}
        subtitle={mod.description || undefined}
        actions={<>
          <Btn size="sm" icon={<IconStar size={13} />}>Star</Btn>
          <Btn size="sm" icon={<IconDownload size={13} />}>Clone</Btn>
          <Btn size="sm" variant="primary" icon={<IconCode size={13} />} onClick={() => setTab('sdks')}>Get SDKs</Btn>
        </>}
      />

      <div style={{ padding: '0 32px' }}>
        <Tabs tabs={MODULE_TABS.map(t => ({ ...t, count: t.id === 'commits' ? commits.length : t.id === 'sdks' ? new Set(sdks.map(s => s.language)).size || undefined : undefined }))} active={activeTab} onChange={setTab} />
      </div>

      {activeTab === 'overview' && (
        <div style={{ padding: '24px 32px', display: 'flex', gap: 24 }}>
          <div style={{ flex: 1 }}>
            {latestCommit && (
              <Card style={{ padding: 20, marginBottom: 16 }}>
                <h3 style={{ margin: '0 0 12px', fontSize: 13, fontWeight: 600, color: 'var(--c-fg)' }}>Latest Commit</h3>
                <div style={{ display: 'flex', gap: 12, alignItems: 'flex-start' }}>
                  <Avatar initials={owner.slice(0, 2)} size={28} />
                  <div style={{ flex: 1, minWidth: 0 }}>
                    <div style={{ fontSize: 13, color: 'var(--c-fg)', marginBottom: 4, fontWeight: 600, fontFamily: "'IBM Plex Mono', monospace", overflow: 'hidden', textOverflow: 'ellipsis', whiteSpace: 'nowrap' }}>{latestCommit.commitHash}</div>
                    <div style={{ fontSize: 12, color: 'var(--c-fg-subtle)', display: 'flex', gap: 12 }}>
                      <span style={{ fontFamily: "'IBM Plex Mono', monospace", color: 'var(--c-accent)', cursor: 'pointer' }} onClick={() => router.push(`/${owner}/${moduleName}/commit/${latestCommit.commitHash}`)}>{latestCommit.commitHash.slice(0, 7)}</span>
                      <span>{latestCommit.ownerId || owner}</span>
                      <span>{fmtDate(latestCommit.createTime)}</span>
                    </div>
                  </div>
                </div>
              </Card>
            )}
            <Card style={{ padding: 20 }}>
              <h3 style={{ margin: '0 0 14px', fontSize: 13, fontWeight: 600, color: 'var(--c-fg)' }}>buf.yaml</h3>
              <CodeBlock lang="yaml" code={bufYaml} />
            </Card>
          </div>
          <div style={{ width: 220, flexShrink: 0 }}>
            <Card style={{ padding: 20, marginBottom: 12 }}>
              <div style={{ display: 'flex', flexDirection: 'column', gap: 12 }}>
                <Stat label="Visibility" value={pub ? 'Public' : 'Private'} icon={pub ? <IconGlobe size={14} /> : <IconLock size={14} />} />
                <Divider />
                <Stat label="Commits" value={String(commits.length)} icon={<IconGitCommit size={14} />} />
              </div>
            </Card>
            <Card style={{ padding: 16 }}>
              {mod.defaultBranch && (<><div style={{ fontSize: 12, color: 'var(--c-fg-subtle)', marginBottom: 4 }}>Branch</div><div style={{ fontSize: 13, color: 'var(--c-fg)', marginBottom: 12, display: 'flex', alignItems: 'center', gap: 6 }}><IconBranch size={12} />{mod.defaultBranch}</div></>)}
              {mod.createTime && (<><div style={{ fontSize: 12, color: 'var(--c-fg-subtle)', marginBottom: 4 }}>Created</div><div style={{ fontSize: 13, color: 'var(--c-fg)', display: 'flex', alignItems: 'center', gap: 6 }}><IconClock size={12} />{fmtDate(mod.createTime)}</div></>)}
            </Card>
          </div>
        </div>
      )}

      {activeTab === 'files' && renderFiles()}

      {activeTab === 'commits' && (
        <Section>
          {commits.length === 0 ? <EmptyState icon={<IconGitCommit size={40} />} title="No commits yet" subtitle="Push your first Protobuf files to create a commit." /> : (
            <>
              <div style={{ display: 'flex', flexDirection: 'column', gap: 1, border: '1px solid var(--c-border)', borderRadius: 8, overflow: 'hidden' }}>
                {commits.map((c, i) => (
                  <div key={c.id} style={{ background: 'var(--c-bg-default)', borderBottom: i < commits.length - 1 ? '1px solid var(--c-border-muted)' : 'none' }}>
                    <div style={{ padding: '14px 18px', display: 'flex', gap: 12, alignItems: 'flex-start', cursor: 'pointer' }} onClick={() => router.push(`/${owner}/${moduleName}/commit/${c.commitHash}`)} onMouseEnter={e => (e.currentTarget as HTMLElement).style.background = 'var(--c-bg-overlay)'} onMouseLeave={e => (e.currentTarget as HTMLElement).style.background = 'transparent'}>
                      <Avatar initials={owner.slice(0, 2)} size={28} />
                      <div style={{ flex: 1 }}>
                        <div style={{ fontSize: 13, fontWeight: 600, color: 'var(--c-fg)', marginBottom: 4, fontFamily: "'IBM Plex Mono', monospace" }}>{c.commitHash.slice(0, 32)}{c.commitHash.length > 32 ? '...' : ''}</div>
                        <div style={{ fontSize: 12, color: 'var(--c-fg-subtle)', display: 'flex', gap: 12 }}><span>{c.ownerId || owner}</span><span>committed {fmtDate(c.createTime)}</span></div>
                      </div>
                      <code style={{ fontSize: 12, fontFamily: "'IBM Plex Mono', monospace", color: 'var(--c-accent)', background: 'var(--c-accent-bg)', padding: '2px 8px', borderRadius: 4, flexShrink: 0 }}>{c.commitHash.slice(0, 7)}</code>
                    </div>
                  </div>
                ))}
              </div>
              {commitsNextToken && (
                <div style={{ marginTop: 12, textAlign: 'center' }}>
                  <Btn variant="ghost" size="sm" disabled={commitsLoadingMore} onClick={() => {
                    setCommitsLoadingMore(true);
                    rpcFetch<{ commits: Commit[]; nextPageToken?: string }>('/hades.api.registry.v1.CommitService/ListCommits', { owner, module: moduleName, pageToken: commitsNextToken })
                      .then(res => { setCommits(prev => [...prev, ...(res.commits || [])]); setCommitsNextToken(res.nextPageToken || ''); })
                      .finally(() => setCommitsLoadingMore(false));
                  }}>{commitsLoadingMore ? 'Loading...' : 'Load more'}</Btn>
                </div>
              )}
            </>
          )}
        </Section>
      )}

      {activeTab === 'versions' && (
        <Section>
          {commits.length === 0 ? <EmptyState icon={<IconTag size={40} />} title="No versions yet" /> : (
            <Table columns={[
              { key: 'version', label: 'Version', render: v => <span style={{ fontFamily: "'IBM Plex Mono', monospace", color: 'var(--c-accent)', fontSize: 13 }}>{String(v)}</span> },
              { key: 'hash', label: 'Commit', render: v => <code style={{ fontSize: 12, fontFamily: "'IBM Plex Mono', monospace", color: 'var(--c-fg-muted)' }}>{String(v)}</code> },
              { key: 'date', label: 'Date' },
            ]} rows={commits.map((c, i) => ({ version: `v${commits.length - i}`, hash: c.commitHash.slice(0, 12), date: fmtDate(c.createTime), _commit: c }))} onRowClick={row => router.push(`/${owner}/${moduleName}/commit/${(row as { _commit: Commit })._commit.commitHash}`)} />
          )}
        </Section>
      )}

      {activeTab === 'sdks' && (() => {
        const sdkLanguages = Array.from(new Set(sdks.map(s => s.language)));
        const activeLang = sdkLang ?? sdkLanguages[0] ?? null;
        const langSdks = sdks.filter(s => s.language === activeLang);
        const activeSdk = sdkVersionId ? (langSdks.find(s => s.id === sdkVersionId) ?? langSdks[0]) : langSdks[0] ?? null;
        const versionLabel = (sdk: SDK, idx: number) => {
          const tag = idx === 0 ? 'latest' : `v${langSdks.length - idx}`;
          return sdk.commitId ? `${tag} (${sdk.commitId.slice(0, 8)})` : tag;
        };
        if (sdks.length === 0) return <Section><EmptyState icon={<IconPackage size={40} />} title="No SDKs generated" subtitle="SDK generation runs automatically when you push commits." /></Section>;
        return (
          <div style={{ display: 'flex', flex: 1, overflow: 'hidden', minHeight: 0 }}>
            <div style={{ width: 180, flexShrink: 0, borderRight: '1px solid var(--c-border)', overflowY: 'auto', padding: '16px 0' }}>
              <div style={{ padding: '0 12px 8px', fontSize: 11, fontWeight: 600, color: 'var(--c-fg-subtle)', textTransform: 'uppercase', letterSpacing: 0.5 }}>Languages</div>
              {sdkLanguages.map(lang => {
                const isActive = lang === activeLang;
                const count = sdks.filter(s => s.language === lang).length;
                return (
                  <button key={lang} onClick={() => { setSdkLang(lang); setSdkVersionId(null); }} style={{ width: '100%', display: 'flex', alignItems: 'center', gap: 10, padding: '8px 14px', background: isActive ? 'var(--c-accent-bg)' : 'transparent', border: 'none', borderLeft: `2px solid ${isActive ? 'var(--c-accent)' : 'transparent'}`, cursor: 'pointer', color: isActive ? 'var(--c-accent)' : 'var(--c-fg-muted)', fontSize: 13, fontWeight: isActive ? 600 : 400, fontFamily: 'inherit', textAlign: 'left', transition: 'all 0.1s' }}>
                    <span style={{ fontSize: 18, lineHeight: 1 }}>{getLangEmoji(lang)}</span>
                    <span style={{ textTransform: 'capitalize', flex: 1 }}>{lang}</span>
                    {count > 1 && <span style={{ fontSize: 10, background: 'var(--c-bg-overlay)', border: '1px solid var(--c-border)', borderRadius: 10, padding: '1px 6px', color: 'var(--c-fg-subtle)' }}>{count}</span>}
                  </button>
                );
              })}
            </div>
            <div style={{ flex: 1, overflowY: 'auto', padding: '24px 32px' }}>
              {activeSdk && (
                <>
                  <div style={{ display: 'flex', alignItems: 'center', justifyContent: 'space-between', marginBottom: 24, flexWrap: 'wrap', gap: 12 }}>
                    <div style={{ display: 'flex', alignItems: 'center', gap: 12 }}>
                      <span style={{ fontSize: 36 }}>{getLangEmoji(activeSdk.language)}</span>
                      <div>
                        <h2 style={{ margin: 0, fontSize: 18, fontWeight: 600, color: 'var(--c-fg)', textTransform: 'capitalize' }}>{activeSdk.language} SDK</h2>
                        <div style={{ display: 'flex', gap: 8, marginTop: 4 }}>
                          {activeSdk.status && <span style={{ fontSize: 11, padding: '1px 6px', borderRadius: 4, background: activeSdk.status === 'success' ? 'var(--c-success-bg)' : 'var(--c-bg-overlay)', color: activeSdk.status === 'success' ? 'var(--c-success)' : 'var(--c-fg-muted)', border: '1px solid currentColor' }}>{activeSdk.status}</span>}
                          {activeSdk.plugin && <span style={{ fontSize: 11, padding: '1px 6px', borderRadius: 4, background: 'var(--c-bg-overlay)', color: 'var(--c-fg-muted)', border: '1px solid var(--c-border)' }}>{activeSdk.plugin}</span>}
                        </div>
                      </div>
                    </div>
                    <div style={{ display: 'flex', gap: 8, alignItems: 'center' }}>
                      {langSdks.length > 1 && (
                        <select value={activeSdk.id} onChange={e => setSdkVersionId(e.target.value)} style={{ background: 'var(--c-bg-inset)', border: '1px solid var(--c-border)', borderRadius: 6, color: 'var(--c-fg)', fontSize: 12, fontFamily: "'IBM Plex Mono', monospace", padding: '5px 10px', cursor: 'pointer', outline: 'none' }}>
                          {langSdks.map((s, i) => <option key={s.id} value={s.id}>{versionLabel(s, i)}</option>)}
                        </select>
                      )}
                      {langSdks.length === 1 && activeSdk.commitId && <span style={{ fontSize: 11, fontFamily: "'IBM Plex Mono', monospace", padding: '1px 6px', borderRadius: 4, background: 'var(--c-bg-overlay)', border: '1px solid var(--c-border)', color: 'var(--c-fg-muted)' }}>{activeSdk.commitId.slice(0, 8)}</span>}
                    </div>
                  </div>
                  <div style={{ marginBottom: 24 }}>
                    <h3 style={{ margin: '0 0 10px', fontSize: 13, fontWeight: 600, color: 'var(--c-fg)' }}>Installation</h3>
                    <CodeBlock code={getInstallCmd(activeSdk.language, owner, moduleName, activeSdk.commitId?.slice(0, 12))} lang={activeSdk.language.toLowerCase() === 'typescript' ? 'bash' : activeSdk.language.toLowerCase()} />
                  </div>
                  <div style={{ marginBottom: 24 }}>
                    <h3 style={{ margin: '0 0 10px', fontSize: 13, fontWeight: 600, color: 'var(--c-fg)' }}>Usage</h3>
                    <CodeBlock code={getUsageCode(activeSdk.language, owner, moduleName)} lang={activeSdk.language.toLowerCase()} />
                  </div>
                  {activeSdk.commitId && (
                    <Card style={{ padding: '12px 16px' }}>
                      <div style={{ display: 'flex', gap: 8, alignItems: 'center', fontSize: 12, color: 'var(--c-fg-muted)' }}>
                        <span>Generated from commit</span>
                        <span style={{ fontFamily: "'IBM Plex Mono', monospace", color: 'var(--c-accent)', cursor: 'pointer' }} onClick={() => router.push(`/${owner}/${moduleName}/commit/${activeSdk.commitId}`)}>{activeSdk.commitId.slice(0, 12)}</span>
                      </div>
                    </Card>
                  )}
                </>
              )}
            </div>
          </div>
        );
      })()}

      {activeTab === 'dependencies' && <Section><EmptyState icon={<IconBox size={40} />} title="No dependencies" subtitle="This module has no external dependencies declared." /></Section>}
      {activeTab === 'ci' && <Section><EmptyState icon={<IconCode size={40} />} title="CI / Lint" subtitle="Connect your repository to enable lint checks and breaking change detection." /></Section>}

      {activeTab === 'settings' && (
        <Section>
          <div style={{ maxWidth: 500, display: 'flex', flexDirection: 'column', gap: 20 }}>
            <div>
              <label style={{ display: 'block', fontSize: 13, fontWeight: 500, color: 'var(--c-fg)', marginBottom: 6 }}>Description</label>
              <Input value={settingsDesc} onChange={val => { setSettingsDesc(val); setSettingsSaved(false); }} placeholder="Short description of this module" />
            </div>
            <div style={{ display: 'flex', alignItems: 'center', justifyContent: 'space-between' }}>
              <div><div style={{ fontSize: 13, fontWeight: 500, color: 'var(--c-fg)' }}>Public visibility</div><div style={{ fontSize: 12, color: 'var(--c-fg-muted)', marginTop: 2 }}>Anyone can view this module if enabled</div></div>
              <Toggle ariaLabel="Public visibility" checked={settingsPublic} onChange={v => { setSettingsPublic(v); setSettingsSaved(false); }} />
            </div>
            <div>
              <label style={{ display: 'block', fontSize: 13, fontWeight: 500, color: 'var(--c-fg)', marginBottom: 6 }}>Lint preset</label>
              <select
                value={settingsLintPreset}
                onChange={e => { setSettingsLintPreset(e.target.value); setSettingsSaved(false); }}
                style={{ width: '100%', padding: '6px 10px', fontSize: 13, borderRadius: 6, border: '1px solid var(--c-border)', background: 'var(--c-bg-overlay)', color: 'var(--c-fg)' }}
              >
                <option value="LINT_PRESET_DEFAULT">DEFAULT</option>
                <option value="LINT_PRESET_BASIC">BASIC</option>
                <option value="LINT_PRESET_MINIMAL">MINIMAL</option>
                <option value="LINT_PRESET_COMMENTS">COMMENTS</option>
                <option value="LINT_PRESET_NONE">NONE (no lint)</option>
              </select>
            </div>
            <div style={{ display: 'flex', alignItems: 'center', justifyContent: 'space-between' }}>
              <div><div style={{ fontSize: 13, fontWeight: 500, color: 'var(--c-fg)' }}>Breaking change detection</div><div style={{ fontSize: 12, color: 'var(--c-fg-muted)', marginTop: 2 }}>Reject pushes that introduce breaking changes</div></div>
              <Toggle ariaLabel="Breaking change detection" checked={settingsBreaking} onChange={v => { setSettingsBreaking(v); setSettingsSaved(false); }} />
            </div>
            <div>
              <Btn
                variant="primary"
                disabled={settingsSaving}
                onClick={() => {
                  setSettingsSaving(true);
                  setSettingsError(null);
                  const visibilityVal = settingsPublic ? 'MODULE_VISIBILITY_PUBLIC' : 'MODULE_VISIBILITY_PRIVATE';
                  rpcFetch<{ module: Module }>('/hades.api.registry.v1.ModuleService/UpdateModule', {
                    owner,
                    name: moduleName,
                    description: settingsDesc,
                    visibility: visibilityVal,
                    lintPreset: settingsLintPreset,
                    breakingEnabled: settingsBreaking,
                  })
                    .then(res => { setMod(res.module); setSettingsSaved(true); })
                    .catch(e => setSettingsError(e.message))
                    .finally(() => setSettingsSaving(false));
                }}
              >{settingsSaving ? 'Saving…' : 'Save changes'}</Btn>
              {settingsSaved && <span style={{ marginLeft: 10, fontSize: 12, color: 'var(--c-success)' }}>Saved</span>}
              {settingsError && <span style={{ marginLeft: 10, fontSize: 12, color: 'var(--c-error)' }}>{settingsError}</span>}
            </div>
          </div>
        </Section>
      )}
    </div>
  );
}

export default function ModuleDetailPage() {
  return (
    <Suspense fallback={<div style={{ padding: 40, color: 'var(--c-fg-muted)' }}>Loading…</div>}>
      <ModuleDetailContent />
    </Suspense>
  );
}
