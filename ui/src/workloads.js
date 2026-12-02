// Specialized views for Memory exports, Cron jobs, Durable Workflows, and Serverless Functions.
import {Button, EmptyState, StatusBadge, text} from './components.js';
import {element, routeLink, Panel, Facts, InventoryTable, CommandCard, JsonDetails, humanTime} from './primitives.js';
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

// Render the `/workflows` inventory page (runs + installed packages).
export function renderWorkflowsInventory(root, {runs, packages, filter, onFilter}) {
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
  root.append(runsPanel.node);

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
  root.append(pkgPanel.node);
}

// Render `/workflows/:id` detail + durable event timeline.
export function renderWorkflowDetail(root, {run, history, command, actionsPanel = null}) {
  const durationText =
    run.createdAt && run.updatedAt && run.updatedAt >= run.createdAt
      ? formatDuration((run.updatedAt - run.createdAt) / 1000)
      : '—';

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
  root.append(summary.node);
  if (actionsPanel) root.append(actionsPanel);

  const timeline = Panel('Execution timeline', 'Durable checkpoints, activity transitions, and timers.');
  const events = Array.isArray(history) ? history : [];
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
  root.append(timeline.node);

  const cli = element('details', 'settings-disclosure');
  cli.append(element('summary', '', 'Manage workflow from the CLI'));
  const cliBody = element('div', 'panel-body');
  cliBody.append(
    CommandCard('Inspect status', ['workflow', 'status', run.id], command),
    CommandCard('Deliver external signal', ['workflow', 'signal', run.id, run.waitingSignal || 'SIGNAL_NAME', '--file', 'payload.json'], command),
    CommandCard('Export history', ['workflow', 'history', run.id], command),
    CommandCard('Cancel workflow', ['workflow', 'cancel', run.id], command)
  );
  cli.append(cliBody);
  root.append(cli);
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

// Render the `/functions` inventory page with KPIs, function table, and inline quick-invoke drawer.
export function renderFunctionsInventory(root, {functions = [], ctx}) {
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

  panel.content.append(
    InventoryTable(
      [
        ['Function', row => routeLink(row.name, appPath(row.name))],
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
      list,
      {
        emptyTitle: 'No serverless functions deployed yet',
        emptyDescription: 'Register a container-backed function below or scaffold a zero-Dockerfile Go/Minion function.',
      }
    ),
    invokeDrawer
  );
  root.append(panel.node);
}
