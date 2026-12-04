// Specialized views for Memory exports, Cron jobs, Durable Workflows, and Serverless Functions.
import {Button, EmptyState, StatusBadge, text} from './components.js';
import {element, routeLink, Panel, Facts, InventoryTable, CommandCard, JsonDetails, Tabs, humanTime} from './primitives.js';
import {formatDuration, formatImage, formatRelativeTime, hashBadge, imageNode, shortHash} from './format.js';
import {appPath} from './navigation.js';
import {buildFunctionInvokePanel, buildWorkflowRunPanel} from './workload-forms.js';

function statusBadge(value) {
  const badge = StatusBadge();
  const v = String(value || 'unknown').toLowerCase();
  const tone = ['failed', 'interrupted', 'revoked', 'expired', 'unavailable', 'canceled'].includes(v)
    ? 'attention'
    : ['running', 'ready', 'succeeded', 'active', 'scheduled', 'completed'].includes(v)
      ? 'active'
      : 'default';
  badge.update(value || 'unknown', tone);
  return badge.node;
}

function kpiStrip(items) {
  const strip = element('div', 'kpi-strip');
  for (const {label, value, detail, meta = '', tone = 'default'} of items) {
    const card = element('article', 'kpi-card');
    if (tone !== 'default') card.dataset.tone = tone;
    const head = element('div', 'kpi-card-head');
    head.append(element('span', 'kpi-label', label));
    if (meta) head.append(element('span', 'kpi-meta', meta));
    card.append(head, element('strong', 'kpi-value', value));
    if (detail) card.append(element('p', 'kpi-detail', detail));
    strip.append(card);
  }
  return strip;
}

// Describe a cron target's execution driver cleanly across HTTP, Workflow and Container crons.
export function describeCronTarget(spec) {
  if (!spec) return {driver: 'Container', summary: '—'};
  if (spec.http?.url) {
    const method = (spec.http.method || 'GET').toUpperCase();
    return {driver: 'HTTP', summary: `${method} ${spec.http.url}`};
  }
  const wf = spec.workflow || spec.source?.workflow;
  if (wf?.package) {
    const digest = wf.digest ? ` · ${shortHash(wf.digest)}` : '';
    return {driver: 'Workflow', summary: `${wf.package}${digest}`};
  }
  const img = formatImage(spec.image || spec.source?.image, {compact: true}).label;
  const cmd = [...(spec.command || []), ...(spec.args || [])].join(' ');
  return {driver: 'Container', summary: cmd ? `${img} — ${cmd}` : img};
}

// Render a standalone Memory controller export deployment (`kind: memory`).
export function renderMemoryDeployment(page, data) {
  const exportsMap = data.spec?.exports || {};
  const sources = data.memorySources || {};
  const exportRows = Object.entries(exportsMap).map(([name, spec]) => ({
    name,
    ...spec,
    isFile: sources[name]?.file,
  }));
  const protocols = [...new Set(exportRows.flatMap(r => r.protocols || []))];
  const writableCount = exportRows.filter(r => !r.readOnly).length;

  const controls = element('div', 'detail-actions');
  controls.append(statusBadge(data.status || 'running'));
  page.detailBody.append(controls);

  page.detailBody.append(
    kpiStrip([
      {label: 'Exported paths', value: String(exportRows.length), detail: writableCount ? `${writableCount} read-write · ${exportRows.length - writableCount} read-only` : 'All read-only', meta: 'Memory'},
      {label: 'Protocols', value: protocols.length ? protocols.map(p => p.toUpperCase()).join(' · ') : 'WebDAV · S3', detail: 'Data-plane endpoints'},
      {label: 'Revision', value: shortHash(data.revision), detail: 'Pinned source identity'},
      {label: 'Retention', value: 'Host files kept', detail: 'Removing export never deletes host files'},
    ])
  );

  const exportsPanel = Panel('Storage exports', 'Approved host directories and files exposed via WebDAV and S3.');
  exportsPanel.content.append(
    InventoryTable(
      [
        ['Export', row => row.name],
        ['Host path', row => element('span', 'image-label', row.path)],
        ['Type', row => (row.isFile === true ? 'File' : row.isFile === false ? 'Directory' : 'Path')],
        ['Protocols', row => (row.protocols || []).map(p => p.toUpperCase()).join(', ') || '—'],
        ['Access', row => (row.readOnly ? 'Read-only' : 'Read-write')],
        ['WebDAV path', row => element('span', 'image-label', `/memory/webdav/${data.name}/${row.name}/`)],
      ],
      exportRows,
      {emptyTitle: 'No exports configured', emptyDescription: 'Add exports to this memory deployment manifest.'}
    )
  );
  page.detailBody.append(exportsPanel.node);

  const grantsPanel = Panel('Access grants', 'Scoped WebDAV and S3 credentials issued for this export. Secret keys are never displayed.');
  page.memoryGrantsBody = grantsPanel.content;
  page.memoryGrantsBody.append(element('p', 'muted', 'Loading grants…'));
  page.detailBody.append(grantsPanel.node);

  const cli = element('details', 'settings-disclosure');
  cli.append(element('summary', '', 'Manage memory export from the CLI'));
  const cliBody = element('div', 'panel-body');
  const command = args => page.command(args);
  cliBody.append(
    CommandCard('Issue a read-only grant', ['memory', 'grant', data.name, '--export', exportRows[0]?.name || 'EXPORT', '--duration', '24h'], command),
    CommandCard('List active grants', ['memory', 'grants', data.name], command),
    CommandCard('Revoke a grant', ['memory', 'revoke', data.name, 'GRANT_ID'], command)
  );
  cli.append(cliBody);
  page.detailBody.append(cli);
}

export function renderMemoryGrantsTable(container, payload) {
  const grants = payload?.grants || [];
  const now = Date.now();
  container.replaceChildren(
    InventoryTable(
      [
        ['Grant', row => hashBadge(row.id)],
        ['Export', row => row.export],
        ['Access', row => (row.readOnly ? 'Read-only' : 'Read-write')],
        ['Revision', row => hashBadge(row.revision)],
        ['Expires', row => humanTime(row.expiresAt)],
        ['State', row => statusBadge(row.revoked ? 'revoked' : row.expiresAt <= now ? 'expired' : 'active')],
      ],
      grants,
      {emptyTitle: 'No active grants', emptyDescription: 'Issue a time-bounded WebDAV or S3 grant from the CLI when a client needs access.'}
    )
  );
}

function formatRunDuration(run) {
  if (!run.createdAt || !run.finishedAt) return run.status === 'running' ? 'In progress' : '—';
  const start = new Date(run.createdAt).getTime();
  const end = new Date(run.finishedAt).getTime();
  if (!Number.isFinite(start) || !Number.isFinite(end) || end < start) return '—';
  return formatDuration((end - start) / 1000);
}

// Render a standalone Cron job deployment (`kind: cron`).
export function renderCronDeployment(page, data) {
  const spec = data.spec || {};
  const target = describeCronTarget(spec);
  const controls = element('div', 'detail-actions');
  controls.append(statusBadge(data.status || 'scheduled'), element('span', 'workload-type', `${target.driver} cron`));
  page.detailBody.append(controls);

  page.cronKpis = element('div');
  page.cronKpis.append(renderCronKpis(data, null, null));
  page.detailBody.append(page.cronKpis);

  const info = Panel('Schedule & target', 'Overlap policy is Forbid; missed starts catch up within 5 minutes.');
  const facts = [
    ['Schedule', element('span', 'image-label', spec.schedule || '—')],
    ['Time zone', spec.timeZone || 'Etc/UTC'],
    ['Driver', target.driver],
    ['Target', target.summary],
    ['Revision', hashBadge(data.revision)],
  ];
  if (data.swarmId && data.swarmId !== 'default') facts.push(['Swarm', data.swarmId]);
  if (spec.resources?.cpu || spec.resources?.memory) {
    facts.push(['Resources', [spec.resources?.cpu && `${spec.resources.cpu} CPU`, spec.resources?.memory && `${spec.resources.memory} RAM`].filter(Boolean).join(' · ')]);
  }
  if (Object.keys(data.secretRefs || {}).length) {
    facts.push(['Secret references', Object.keys(data.secretRefs).join(', ')]);
  }
  info.content.append(Facts(facts));
  page.detailBody.append(info.node);

  const runsPanel = Panel('Recent runs', 'Recent scheduled and manual executions. Open a run to inspect logs or durable workflow history.');
  page.cronRunsBody = runsPanel.content;
  page.cronRunsBody.append(element('p', 'muted', 'Loading run history…'));
  page.detailBody.append(runsPanel.node);

  const cli = element('details', 'settings-disclosure');
  cli.append(element('summary', '', 'Manage cron job from the CLI'));
  const cliBody = element('div', 'panel-body');
  const command = args => page.command(args);
  cliBody.append(
    CommandCard('Run immediately', ['cron', 'run-now', data.name], command),
    CommandCard('Pause schedule', ['cron', 'pause', data.name], command),
    CommandCard('Resume schedule', ['cron', 'resume', data.name], command),
    CommandCard('Inspect cron status', ['cron', 'status', data.name], command)
  );
  cli.append(cliBody);
  page.detailBody.append(cli);
}

export function renderCronKpis(data, cronStatus, runs) {
  const spec = data.spec || {};
  const target = describeCronTarget(spec);
  const status = cronStatus?.status || data.status || 'scheduled';
  const latestRun = Array.isArray(runs) && runs.length ? runs[0] : null;
  const nextRunText = cronStatus?.nextRunAt ? humanTime(cronStatus.nextRunAt) : status === 'paused' ? 'Paused' : 'Managed by scheduler';
  const lastRunText = cronStatus?.lastRunAt
    ? formatRelativeTime(cronStatus.lastRunAt)
    : latestRun?.createdAt
      ? formatRelativeTime(latestRun.createdAt)
      : 'No runs yet';

  return kpiStrip([
    {label: 'Schedule status', value: status[0].toUpperCase() + status.slice(1), detail: `${spec.schedule || '—'} · ${spec.timeZone || 'Etc/UTC'}`, meta: target.driver},
    {label: 'Next run', value: nextRunText, detail: status === 'paused' ? 'Automatic triggers suspended' : 'Concurrency policy: Forbid'},
    {label: 'Last execution', value: lastRunText, detail: latestRun ? `Status: ${latestRun.status} (${latestRun.trigger || 'scheduled'})` : 'Waiting for first trigger'},
    {label: 'Recent runs', value: Array.isArray(runs) ? String(runs.length) : '—', detail: Array.isArray(runs) ? `${runs.filter(r => r.status === 'succeeded').length} succeeded · ${runs.filter(r => r.status === 'failed').length} failed` : 'Loading history'},
  ]);
}

export function renderCronRunsTable(container, {appName, jobName = '', runs = [], api}) {
  if (!runs.length) {
    container.replaceChildren(EmptyState('No runs recorded yet', 'Runs appear here after the schedule fires or after running hostlier cron run-now.'));
    return;
  }
  const logViewer = element('div', 'cron-log-drawer');
  logViewer.hidden = true;
  const logTitle = element('strong', '', 'Run logs');
  const logPre = element('pre', 'code-block log-tail', '');
  const closeLog = Button({label: 'Close', onClick: () => { logViewer.hidden = true; }});
  const logHead = element('div', 'command-heading');
  logHead.append(logTitle, closeLog);
  logViewer.append(logHead, logPre);

  const base = `/api/deployments/${encodeURIComponent(appName)}/cron${jobName ? `/jobs/${encodeURIComponent(jobName)}` : ''}`;
  const table = InventoryTable(
    [
      [
        'Run ID',
        row => {
          const wrap = element('div', 'run-id-cell');
          wrap.append(hashBadge(row.id));
          if (row.id) wrap.append(routeLink('Workflow →', '/workflows/' + encodeURIComponent(row.id)));
          return wrap;
        },
      ],
      ['Status', row => statusBadge(row.status)],
      ['Trigger', row => row.trigger || 'scheduled'],
      ['Started', row => humanTime(row.createdAt)],
      ['Duration', row => formatRunDuration(row)],
      [
        'Logs',
        row =>
          Button({
            label: 'Logs',
            onClick: async () => {
              logViewer.hidden = false;
              text(logTitle, `Logs · ${shortHash(row.id)}`);
              text(logPre, 'Loading run logs…');
              try {
                const res = await api(`${base}/runs/${encodeURIComponent(row.id)}/logs`);
                text(logPre, res.text || 'No log output recorded.');
              } catch (err) {
                text(logPre, err.message || 'Logs unavailable for this run.');
              }
            },
          }),
      ],
    ],
    runs
  );
  container.replaceChildren(table, logViewer);
}

// Render service-attached `spec.cron` jobs on a regular service's Overview/Settings page.
export function renderServiceCronPanel(data, api) {
  const jobs = Object.entries(data.spec?.cron || {});
  if (!jobs.length) return null;
  const panel = Panel('Scheduled cron jobs', 'Jobs attached to this service. Open a job to load its recent runs and logs.');
  for (const [jobName, schedule] of jobs) {
    const target = describeCronTarget(schedule);
    const item = element('details', 'settings-disclosure');
    const summary = element('summary', 'cron-job-summary');
    summary.append(
      element('strong', '', jobName),
      element('span', 'hash-chip', schedule.schedule),
      element('span', 'workload-type', target.driver),
      element('span', 'muted', schedule.timeZone || 'Etc/UTC')
    );
    const body = element('div', 'panel-body');
    body.append(Facts([['Target', target.summary], ['Schedule', schedule.schedule], ['Time zone', schedule.timeZone || 'Etc/UTC']]));
    const runsHost = element('div', 'service-cron-runs');
    runsHost.append(element('p', 'muted', 'Expand to load run history…'));
    body.append(runsHost);
    let loaded = false;
    item.addEventListener('toggle', async () => {
      if (!item.open || loaded) return;
      loaded = true;
      runsHost.replaceChildren(element('p', 'muted', 'Loading recent runs…'));
      try {
        const res = await api(`/api/deployments/${encodeURIComponent(data.name)}/cron/jobs/${encodeURIComponent(jobName)}/runs`);
        renderCronRunsTable(runsHost, {appName: data.name, jobName, runs: res.runs || [], api});
      } catch (err) {
        runsHost.replaceChildren(element('p', 'muted', err.message || 'Run history unavailable.'));
      }
    });
    item.append(summary, body);
    panel.content.append(item);
  }
  return panel.node;
}

// Format a human-readable kind label for durable workflow runs.
function workflowKindLabel(kind) {
  const map = {
    application: 'Application',
    deployment: 'Deployment',
    'cron-http': 'HTTP Cron',
    'cron-container': 'Container Cron',
  };
  return map[kind] || kind || 'Workflow';
}

function wakeLabel(run) {
  if (run.status !== 'waiting' || !run.wakeAt) return '';
  const secs = Math.max(0, Math.round((run.wakeAt - Date.now()) / 1000));
  return secs > 0 ? `Wakes in ${formatDuration(secs)}` : 'Waking now';
}

// Render the `/workflows` inventory page (KPIs + tabbed Runs, Packages, Start Run, Register Workflow).
export function renderWorkflowsInventory(root, {runs, packages, filter, onFilter, runPanel = null, registerPanel = null, activeTab, onTabChange}) {
  const list = Array.isArray(runs) ? runs : [];
  const pkgs = Array.isArray(packages) ? packages : [];

  const running = list.filter(r => ['running', 'queued'].includes(r.status)).length;
  const waiting = list.filter(r => r.status === 'waiting').length;
  const succeeded = list.filter(r => r.status === 'succeeded').length;
  const failed = list.filter(r => ['failed', 'canceled'].includes(r.status)).length;

  root.append(
    kpiStrip([
      {label: 'Active runs', value: String(running), detail: waiting ? `${waiting} sleeping on durable timer` : 'No active timers', meta: 'Live'},
      {label: 'Waiting timers', value: String(waiting), detail: 'Durable workflowkit.Sleep timers'},
      {label: 'Succeeded', value: String(succeeded), detail: `${list.length} total retained runs`},
      {label: 'Failed / Canceled', value: String(failed), detail: `${pkgs.length} installed package${pkgs.length === 1 ? '' : 's'}`, tone: failed > 0 ? 'attention' : 'default'},
    ])
  );

  const runsPanel = Panel('Workflow runs', 'Durable executions across application workflows, cron schedules, and deployments.');

  // Filter pills by kind and status.
  const toolbar = element('div', 'metric-toolbar');
  const kindGroup = element('div', 'pill-group');
  for (const [id, label] of [['all', 'All kinds'], ['application', 'Application'], ['cron-http', 'HTTP Cron'], ['cron-container', 'Container Cron'], ['deployment', 'Deployment']]) {
    const btn = element('button', 'pill-button' + (filter.kind === id ? ' active' : ''), label);
    btn.type = 'button';
    btn.addEventListener('click', () => onFilter({...filter, kind: id}));
    kindGroup.append(btn);
  }
  const statusGroup = element('div', 'pill-group');
  for (const [id, label] of [['all', 'All states'], ['running', 'Running'], ['waiting', 'Waiting'], ['failed', 'Failed'], ['succeeded', 'Succeeded']]) {
    const btn = element('button', 'pill-button' + (filter.status === id ? ' active' : ''), label);
    btn.type = 'button';
    btn.addEventListener('click', () => onFilter({...filter, status: id}));
    statusGroup.append(btn);
  }
  toolbar.append(kindGroup, statusGroup);
  runsPanel.content.append(toolbar);

  const filtered = list.filter(r => {
    if (filter.kind !== 'all' && r.kind !== filter.kind) return false;
    if (filter.status !== 'all') {
      if (filter.status === 'running' && !['running', 'queued'].includes(r.status)) return false;
      else if (filter.status === 'failed' && !['failed', 'canceled'].includes(r.status)) return false;
      else if (!['running', 'failed'].includes(filter.status) && r.status !== filter.status) return false;
    }
    return true;
  });

  runsPanel.content.append(
    InventoryTable(
      [
        ['Run', row => routeLink(shortHash(row.id), '/workflows/' + encodeURIComponent(row.id), 'hash-chip text-link')],
        ['Kind', row => element('span', 'workload-type', workflowKindLabel(row.kind))],
        ['Target / Package', row => row.package || row.name || row.application || '—'],
        ['Application', row => (row.application ? routeLink(row.application, '/deployments/' + encodeURIComponent(row.application)) : '—')],
        [
          'Status',
          row => {
            const wrap = element('div', 'run-id-cell');
            wrap.append(statusBadge(row.status));
            const w = wakeLabel(row);
            if (w) wrap.append(element('span', 'muted', w));
            return wrap;
          },
        ],
        ['Steps', row => `${row.steps ?? 0} · att ${row.attempt ?? 1}`],
        ['Updated', row => humanTime(row.updatedAt || row.createdAt)],
      ],
      filtered,
      {emptyTitle: 'No matching workflow runs', emptyDescription: 'Workflow runs appear here when cron schedules, deployments, or application workflows execute.'}
    )
  );

  const pkgPanel = Panel('Installed packages', 'Verified workflow and provider executables installed on this controller.');
  pkgPanel.content.append(
    InventoryTable(
      [
        ['Package', row => row.name || row.package || '—'],
        ['Digest', row => hashBadge(row.digest, {length: 12})],
        ['Version', row => row.version || '—'],
      ],
      pkgs,
      {emptyTitle: 'No packages installed', emptyDescription: 'Install a workflow or resource package from the CLI to make it available here.'}
    )
  );

  const tabs = Tabs(
    [
      {id: 'runs', label: 'Workflow runs', count: list.length, panel: runsPanel.node},
      {id: 'packages', label: 'Installed packages', count: pkgs.length, panel: pkgPanel.node},
      ...(runPanel ? [{id: 'run', label: 'Start run', panel: runPanel}] : []),
      ...(registerPanel ? [{id: 'register', label: 'Register workflow', panel: registerPanel}] : []),
    ],
    {active: activeTab, onChange: onTabChange, ariaLabel: 'Workflows sections'}
  );
  root.append(tabs.node);
}

function formatLogTime(value) {
  if (!value) return '—';
  const d = new Date(value);
  if (!Number.isFinite(d.getTime()) || d.getUTCFullYear() <= 2000) return '—';
  const pad = (n, len = 2) => String(n).padStart(len, '0');
  return `${pad(d.getHours())}:${pad(d.getMinutes())}:${pad(d.getSeconds())}.${pad(d.getMilliseconds(), 3)}`;
}

function normalizeLogLevel(raw, message = '') {
  const s = String(raw || '').trim().toLowerCase();
  if (s.startsWith('fat') || s.startsWith('crit')) return 'fatal';
  if (s.startsWith('err')) return 'error';
  if (s.startsWith('warn')) return 'warn';
  if (s.startsWith('deb') || s.startsWith('tra')) return 'debug';
  if (s.startsWith('inf')) return 'info';
  if (/\b(fatal|panic)\b/i.test(message)) return 'fatal';
  if (/\b(error|failed|exception)\b/i.test(message)) return 'error';
  if (/\b(warn|warning)\b/i.test(message)) return 'warn';
  return 'info';
}

function historyEventToLogLine(ev) {
  const step = ev.step ? `[${ev.step}] ` : '';
  const data = ev.data && typeof ev.data === 'object' && Object.keys(ev.data).length ? ' ' + JSON.stringify(ev.data) : '';
  const message = `${step}${ev.kind || 'event'}${data}`.trim();
  const level = /fail|error|cancel/i.test(ev.kind || '') ? 'error' : /retry|warn|timeout/i.test(ev.kind || '') ? 'warn' : 'info';
  return {timestamp: ev.time, level, source: ev.step || 'journal', message, raw: ev.data || null};
}

// Render `/workflows/:id` detail with Overview, searchable Logs, Execution timeline, and CLI tabs.
export function renderWorkflowDetail(root, {run, history, command, actionsPanel = null, api = null, activeTab, onTabChange}) {
  const durationText =
    run.createdAt && run.updatedAt && run.updatedAt >= run.createdAt
      ? formatDuration((run.updatedAt - run.createdAt) / 1000)
      : '—';

  const overviewHost = element('div');
  const summary = Panel('Workflow run', 'Durable execution metadata retained in the controller journal.');
  summary.content.append(statusBadge(run.status));
  const facts = [
    ['Run ID', hashBadge(run.id, {length: 12})],
    ['Kind', workflowKindLabel(run.kind)],
    ['Package', run.package || run.name || '—'],
    ...(run.digest ? [['Package digest', hashBadge(run.digest, {length: 12})]] : []),
    ...(run.application ? [['Application', routeLink(run.application, '/deployments/' + encodeURIComponent(run.application))]] : []),
    ...(run.operationId ? [['Operation', routeLink(shortHash(run.operationId), '/operations/' + encodeURIComponent(run.operationId))]] : []),
    ['Steps', String(run.steps ?? 0)],
    ['Attempt', `${run.attempt ?? 1}${run.recoveries ? ` (${run.recoveries} recover${run.recoveries === 1 ? 'y' : 'ies'})` : ''}`],
    ...(run.waitingSignal ? [['Waiting on signal', element('span', 'hash-chip', run.waitingSignal)]] : []),
    ...(run.wakeAt ? [['Timer wake-up', `${humanTime(run.wakeAt)}${wakeLabel(run) ? ` (${wakeLabel(run)})` : ''}`]] : []),
    ['Created', humanTime(run.createdAt)],
    ['Updated', humanTime(run.updatedAt)],
    ['Duration', durationText],
    ...(run.code ? [['Code', run.code]] : []),
  ];
  summary.content.append(Facts(facts));
  overviewHost.append(summary.node);
  if (actionsPanel) overviewHost.append(actionsPanel);

  const events = Array.isArray(history) ? history : [];

  // Searchable Logs panel for this workflow run (operation events, cron run logs, app logs, or journal events).
  const logsPanel = Panel('Run logs', 'Execution events and runtime output associated with this workflow run.');
  const searchForm = element('form', 'log-search-form workflow-log-search');
  const searchInput = element('input', 'filter-input log-search-input');
  searchInput.type = 'search';
  searchInput.name = 'q';
  searchInput.placeholder = 'Search run logs…';
  searchInput.setAttribute('aria-label', 'Search workflow run logs');
  const levelSelect = element('select', 'filter-input');
  levelSelect.name = 'level';
  levelSelect.setAttribute('aria-label', 'Log level');
  for (const [val, lbl] of [['', 'All levels'], ['debug', 'Debug'], ['info', 'Info'], ['warn', 'Warn'], ['error', 'Error'], ['fatal', 'Fatal']]) {
    const opt = element('option', '', lbl);
    opt.value = val;
    opt.selected = val === '';
    levelSelect.append(opt);
  }
  const wrapBtn = Button({
    label: 'Wrap lines',
    onClick: () => {
      wrapLines = !wrapLines;
      wrapBtn.classList.toggle('active', wrapLines);
      wrapBtn.setAttribute('aria-pressed', String(wrapLines));
      logsBody.querySelector('.log-records')?.classList.toggle('is-wrapped', wrapLines);
    },
  });
  wrapBtn.setAttribute('aria-pressed', 'false');
  const refreshBtn = Button({label: 'Refresh', onClick: () => loadLogs()});
  searchForm.append(searchInput, levelSelect, wrapBtn, refreshBtn);

  const logMeta = element('p', 'log-stream-meta', 'Loading run logs…');
  const logsBody = element('div', 'log-stream-host');
  let allLogEntries = events.map(historyEventToLogLine);
  let wrapLines = false;
  let tabsRef = null;

  const renderLogEntries = () => {
    const q = searchInput.value.trim().toLowerCase();
    const lvl = levelSelect.value;
    const filtered = allLogEntries.filter(entry => {
      if (lvl && entry.level !== lvl) return false;
      if (q && !`${entry.source} ${entry.message}`.toLowerCase().includes(q)) return false;
      return true;
    });
    text(logMeta, `${filtered.length} of ${allLogEntries.length} log line${allLogEntries.length === 1 ? '' : 's'}${q ? ` · matching "${searchInput.value.trim()}"` : ''}${lvl ? ` · level: ${lvl}` : ''}`);
    if (tabsRef) tabsRef.setCount('logs', allLogEntries.length);
    if (!filtered.length) {
      logsBody.replaceChildren(EmptyState('No matching log lines', allLogEntries.length ? 'Try clearing your search or level filter.' : 'No execution logs were recorded for this workflow run.'));
      return;
    }
    const list = element('div', 'log-records' + (wrapLines ? ' is-wrapped' : ''));
    for (const entry of filtered) {
      const row = element('div', 'log-record');
      row.dataset.level = entry.level;
      const details = element('details', 'log-entry');
      const line = element('summary', 'log-line');
      const stamp = element('time', 'log-time', formatLogTime(entry.timestamp));
      stamp.title = humanTime(entry.timestamp);
      const lvlBadge = element('span', 'log-level', entry.level.toUpperCase());
      lvlBadge.dataset.level = entry.level;
      const src = element('span', 'log-source', entry.source || 'workflow');
      const msg = element('span', 'log-body', entry.message);
      line.append(stamp, lvlBadge, src, msg);
      const detail = element('div', 'log-detail');
      detail.append(element('pre', 'code-block', entry.message));
      if (entry.raw && typeof entry.raw === 'object' && Object.keys(entry.raw).length) {
        detail.append(JsonDetails('Details', entry.raw));
      }
      details.append(line, detail);
      row.append(details);
      list.append(row);
    }
    logsBody.replaceChildren(list);
  };

  searchForm.addEventListener('submit', event => { event.preventDefault(); renderLogEntries(); });
  searchInput.addEventListener('input', renderLogEntries);
  searchInput.addEventListener('search', renderLogEntries);
  levelSelect.addEventListener('change', renderLogEntries);

  const loadLogs = async () => {
    if (!api) {
      renderLogEntries();
      return;
    }
    const fetched = [];
    try {
      if (run.operationId) {
        const res = await api('/api/operations/' + encodeURIComponent(run.operationId) + '/events');
        for (const e of res?.entries || []) {
          const message = e.message || '';
          fetched.push({timestamp: e.timestamp, level: normalizeLogLevel(e.level, message), source: 'operation', message});
        }
      } else if (run.kind?.startsWith('cron-') && run.application) {
        const res = await api(`/api/deployments/${encodeURIComponent(run.application)}/cron/runs/${encodeURIComponent(run.id)}/logs`);
        const lines = String(res?.text || '').split('\n').filter(Boolean);
        for (const line of lines) {
          fetched.push({timestamp: run.updatedAt || run.createdAt, level: normalizeLogLevel('', line), source: run.application, message: line});
        }
      } else if (run.application) {
        const res = await api(`/api/observability?signal=logs&app=${encodeURIComponent(run.application)}&limit=100`);
        for (const r of res?.records || []) {
          const message = typeof r.body === 'string' ? r.body : r.body?.stringValue ?? JSON.stringify(r.body ?? {});
          fetched.push({timestamp: r.observedAt, level: normalizeLogLevel(r.level || r.attributes?.['otel.severity_text']?.stringValue, message), source: r.identity?.component || r.identity?.application || run.application, message});
        }
      }
    } catch {
      // Fall back cleanly to durable journal events if runtime logs are unavailable.
    }
    allLogEntries = fetched.length ? fetched : events.map(historyEventToLogLine);
    renderLogEntries();
  };

  logsPanel.content.append(searchForm, logMeta, logsBody);
  const logLinks = element('div', 'panel-footer-actions');
  if (run.operationId) logLinks.append(routeLink('Open operation events →', '/operations/' + encodeURIComponent(run.operationId)));
  if (run.application) logLinks.append(routeLink(`Open ${run.application} logs →`, appPath(run.application, 'logs')));
  if (logLinks.children.length) logsPanel.content.append(logLinks);

  const timeline = Panel('Execution timeline', 'Durable checkpoints, activity transitions, and timers.');
  if (!events.length) {
    timeline.content.append(EmptyState('No timeline events', 'Step history will appear once the workflow records events.'));
  } else {
    const list = element('div', 'workflow-timeline');
    for (const ev of events) {
      const row = element('div', 'workflow-event');
      const head = element('div', 'workflow-event-head');
      head.append(
        element('span', 'hash-chip', `#${ev.sequence}`),
        element('strong', '', ev.kind || 'event'),
        ...(ev.step ? [element('span', 'workload-type', ev.step)] : []),
        ...(ev.attempt ? [element('span', 'muted', `attempt ${ev.attempt}`)] : []),
        element('time', 'history-time', humanTime(ev.time))
      );
      row.append(head);
      if (ev.data && typeof ev.data === 'object' && Object.keys(ev.data).length) {
        row.append(JsonDetails('Event payload', ev.data));
      }
      list.append(row);
    }
    timeline.content.append(list);
  }

  const cliPanel = Panel('Manage workflow from the CLI', 'Run these commands in your terminal to inspect, signal, or cancel this workflow run.');
  cliPanel.content.append(
    CommandCard('Inspect status', ['workflow', 'status', run.id], command),
    CommandCard('Deliver external signal', ['workflow', 'signal', run.id, run.waitingSignal || 'SIGNAL_NAME', '--file', 'payload.json'], command),
    CommandCard('Export history', ['workflow', 'history', run.id], command),
    CommandCard('Cancel workflow', ['workflow', 'cancel', run.id], command)
  );

  tabsRef = Tabs(
    [
      {id: 'overview', label: 'Overview', panel: overviewHost},
      {id: 'logs', label: 'Logs', count: allLogEntries.length, panel: logsPanel.node},
      {id: 'timeline', label: 'Timeline', count: events.length, panel: timeline.node},
      {id: 'cli', label: 'CLI commands', panel: cliPanel.node},
    ],
    {active: activeTab, onChange: onTabChange, ariaLabel: 'Workflow run sections'}
  );
  root.append(tabsRef.node);
  loadLogs();
}

// Render a consolidated `kind: workflow` deployment's Overview tab with embedded Run trigger.
export function renderWorkflowAppDeployment(page, data) {
  const spec = data.spec || {};
  const wf = spec.source?.workflow || {};
  const api = spec.api || null;
  const controls = element('div', 'detail-actions');
  const quickLinks = element('div', 'detail-quick-links');
  quickLinks.append(
    routeLink('All workflow runs →', '/workflows'),
    routeLink('Edit pod resources →', appPath(data.name, 'settings'))
  );
  controls.append(statusBadge(data.status || 'running'), element('span', 'workload-type', 'Durable workflow'), quickLinks);
  page.detailBody.append(controls);

  page.detailBody.append(
    kpiStrip([
      {label: 'Package', value: wf.package || '—', detail: wf.digest ? `Pinned ${shortHash(wf.digest)}` : 'Verified executable', meta: 'Workflow'},
      {label: 'HTTP API', value: api?.route ? 'Exposed' : 'Disabled', detail: api?.route ? `${api.auth?.mode || 'controller'} auth` : 'CLI / SDK / schedule only'},
      {label: 'Schedule', value: spec.schedule || 'On-demand', detail: spec.schedule ? (spec.timeZone || 'Etc/UTC') : 'No cron schedule'},
      {label: 'Pod resources', value: [spec.resources?.cpu && `${spec.resources.cpu} CPU`, spec.resources?.memory].filter(Boolean).join(' · ') || 'Default', detail: wf.timeoutSeconds ? `Timeout ${wf.timeoutSeconds}s` : 'Default attempt timeout'},
    ])
  );

  const info = Panel('Workflow configuration', 'Durable execution identity, optional cron schedule, and user-exposed HTTP API.');
  const facts = [
    ['Package', wf.package || '—'],
    ...(wf.digest ? [['Pinned digest', hashBadge(wf.digest, {length: 12})]] : []),
    ['Revision', hashBadge(data.revision)],
    ...(spec.schedule ? [['Cron schedule', element('span', 'image-label', `${spec.schedule} (${spec.timeZone || 'Etc/UTC'})`)]] : []),
    ...(api?.route ? [['API route', element('span', 'image-label', api.route)]] : []),
    ...(api?.route ? [['API auth mode', api.auth?.mode || 'controller']] : []),
    ...(api?.route ? [['Sync wait cap', `${api.syncWaitSeconds ?? 0}s`]] : []),
    ...(api?.route ? [['Signals / Cancel', `${api.allowSignals ? 'Signals enabled' : 'Signals off'} · ${api.allowCancel ? 'Cancel enabled' : 'Cancel off'}`]] : []),
  ];
  info.content.append(Facts(facts));
  page.detailBody.append(info.node);

  page.detailBody.append(
    buildWorkflowRunPanel(page.proposalContext(), {
      defaultPackage: wf.package || '',
      defaultDigest: wf.digest || '',
    })
  );
}

// Render a serverless `kind: function` deployment's Overview tab with interactive Test Invoke.
export function renderFunctionDeployment(page, data) {
  const spec = data.spec || {};
  const sleeping = Boolean(data.runtimeStatus?.idleSleeping);
  const authMode = spec.auth?.mode || 'public';
  const controls = element('div', 'detail-actions');
  const quickLinks = element('div', 'detail-quick-links');
  quickLinks.append(
    routeLink('All functions →', '/functions'),
    routeLink('View logs →', appPath(data.name, 'logs')),
    routeLink('Edit pod resources →', appPath(data.name, 'settings'))
  );
  controls.append(
    statusBadge(sleeping ? 'sleeping' : data.status || 'running'),
    element('span', 'workload-type', 'Serverless function'),
    quickLinks
  );
  page.detailBody.append(controls);

  page.detailBody.append(
    kpiStrip([
      {label: 'Execution state', value: sleeping ? 'Sleeping' : (data.status || 'Running'), detail: spec.idleTimeout ? `Scales to zero after ${spec.idleTimeout}` : 'Always warm', meta: 'FaaS'},
      {label: 'Gateway auth', value: authMode.toUpperCase(), detail: authMode === 'public' ? 'Unauthenticated public route' : 'Verified before cold-start wake'},
      {label: 'Timeout', value: spec.timeoutSeconds ? `${spec.timeoutSeconds}s` : '30s', detail: spec.schedule ? `Cron: ${spec.schedule}` : 'HTTP triggered'},
      {label: 'Pod resources', value: [spec.resources?.cpu && `${spec.resources.cpu} CPU`, spec.resources?.memory].filter(Boolean).join(' · ') || 'Default', detail: spec.port ? `Port ${spec.port}` : 'HTTP handler'},
    ])
  );

  const info = Panel('Function endpoint & trigger', 'Public HTTPS route, pre-wake authentication, and container identity.');
  const facts = [
    ['HTTPS route', element('span', 'image-label', data.url || spec.route || '—')],
    ['Image', imageNode(spec.image || spec.source?.image)],
    ['Revision', hashBadge(data.revision)],
    ['Auth mode', authMode],
    ...(spec.auth?.secret ? [['Auth secret', spec.auth.secret]] : []),
    ...(spec.auth?.header ? [['HMAC header', spec.auth.header]] : []),
    ['Idle timeout', spec.idleTimeout || '5m'],
    ...(spec.schedule ? [['Cron schedule', `${spec.schedule} (${spec.timeZone || 'Etc/UTC'})`]] : []),
  ];
  info.content.append(Facts(facts));
  page.detailBody.append(info.node);

  page.detailBody.append(buildFunctionInvokePanel(page.proposalContext(), {name: data.name, route: data.url || spec.route || ''}));
}

// Render the `/functions` inventory page with KPIs and tabbed Deployed Functions / Register Function views.
export function renderFunctionsInventory(root, {functions = [], ctx, swarmLabel = id => id || 'default', swarmFilter = 'all', onSwarmFilter = null, registerPanel = null, activeTab, onTabChange}) {
  const list = Array.isArray(functions) ? functions : [];
  const sleeping = list.filter(f => f.sleeping || f.status === 'sleeping').length;
  const protectedCount = list.filter(f => (f.authMode || 'public') !== 'public').length;
  const scheduledCount = list.filter(f => Boolean(f.schedule)).length;

  root.append(
    kpiStrip([
      {label: 'Serverless functions', value: String(list.length), detail: `${list.length - sleeping} warm · ${sleeping} sleeping`, meta: 'FaaS'},
      {label: 'Scale to zero', value: String(sleeping), detail: 'Wake automatically on next request'},
      {label: 'Gateway-protected', value: String(protectedCount), detail: 'Bearer / HMAC verified pre-wake'},
      {label: 'Scheduled triggers', value: String(scheduledCount), detail: 'Functions with cron schedules'},
    ])
  );

  const panel = Panel('Deployed functions', 'Externally triggered scale-to-zero functions. Click Invoke to test any function directly.');
  const invokeDrawer = element('div', 'cron-log-drawer');
  invokeDrawer.hidden = true;

  const swarmIds = [...new Set(list.map(f => f.swarmId || 'default'))].sort((a, b) => (a === 'default' ? -1 : b === 'default' ? 1 : a.localeCompare(b)));
  const activeSwarm = swarmIds.includes(swarmFilter) ? swarmFilter : 'all';
  if (onSwarmFilter && swarmIds.length > 1) {
    const bar = element('div', 'metric-toolbar');
    const group = element('div', 'pill-group');
    group.setAttribute('role', 'group');
    group.setAttribute('aria-label', 'Filter functions by swarm');
    for (const [id, label] of [['all', 'All swarms'], ...swarmIds.map(s => [s, swarmLabel(s)])]) {
      const btn = element('button', 'pill-button' + (activeSwarm === id ? ' active' : ''), label);
      btn.type = 'button';
      btn.addEventListener('click', () => onSwarmFilter(id));
      group.append(btn);
    }
    bar.append(group);
    panel.content.append(bar);
  }
  const filtered = activeSwarm === 'all' ? list : list.filter(f => (f.swarmId || 'default') === activeSwarm);

  panel.content.append(
    InventoryTable(
      [
        ['Function', row => routeLink(row.name, appPath(row.name))],
        ['Swarm', row => { const s = swarmLabel(row.swarmId || 'default'); return routeLink(s, '/swarms/' + encodeURIComponent(s) + '?tab=functions', 'workload-type text-link'); }],
        ['Route', row => element('span', 'image-label', row.route || row.url || '—')],
        ['State', row => statusBadge(row.sleeping ? 'sleeping' : row.status || 'running')],
        ['Auth', row => element('span', 'workload-type', (row.authMode || 'public').toUpperCase())],
        ['Idle timeout', row => row.idleTimeout || '5m'],
        ['Schedule', row => row.schedule || '—'],
        [
          'Run',
          row =>
            Button({
              label: 'Invoke',
              onClick: () => {
                invokeDrawer.hidden = false;
                invokeDrawer.replaceChildren(
                  buildFunctionInvokePanel(ctx, {name: row.name, route: row.route || row.url || ''})
                );
              },
            }),
        ],
      ],
      filtered,
      {
        emptyTitle: 'No serverless functions deployed yet',
        emptyDescription: 'Register a container-backed function in the Register function tab or scaffold a zero-Dockerfile Go/Minion function.',
      }
    ),
    invokeDrawer
  );

  if (registerPanel) {
    const tabs = Tabs(
      [
        {id: 'functions', label: 'Deployed functions', count: list.length, panel: panel.node},
        {id: 'register', label: 'Register function', panel: registerPanel},
      ],
      {active: activeTab, onChange: onTabChange, ariaLabel: 'Functions sections'}
    );
    root.append(tabs.node);
    return;
  }
  root.append(panel.node);
}
