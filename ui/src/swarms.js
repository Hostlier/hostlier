// First-class Swarm workspace views (/swarms, /swarms/:name) and Secrets inventory (/secrets).
import {Button, EmptyState, Icon, StatusBadge} from './components.js';
import {element, routeLink, Panel, Facts, InventoryTable, CommandCard, LinkList, Tabs, PaginationBar, humanTime} from './primitives.js';
import {hashBadge, shortHash} from './format.js';
import {appPath} from './navigation.js';

const statusTone = value => {
  const v = String(value || '').toLowerCase();
  if (['failed', 'interrupted', 'revoked', 'expired', 'unavailable', 'canceled'].includes(v)) return 'attention';
  if (['running', 'ready', 'succeeded', 'active', 'scheduled', 'completed'].includes(v)) return 'active';
  return 'default';
};

const statusNode = value => {
  const badge = StatusBadge();
  badge.update(value || 'unknown', statusTone(value));
  return badge.node;
};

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

// Normalize a swarm identifier against the controller's swarm directory (defaulting empty IDs to 'default').
export function resolveSwarmName(swarmId, swarms = []) {
  if (!swarmId || swarmId === 'default') return 'default';
  const match = swarms.find(s => s.id === swarmId || s.name === swarmId);
  return match ? match.name : swarmId;
}

export function belongsToSwarm(itemSwarm, group, swarms = []) {
  const targetId = group.id || group.name;
  const targetName = group.name || group.id;
  if (!itemSwarm) return targetId === 'default' || targetName === 'default';
  if (itemSwarm === targetId || itemSwarm === targetName) return true;
  return resolveSwarmName(itemSwarm, swarms) === targetName;
}

// Compute consistent swarm-scoped slices shared by both `/swarms` cards and `/swarms/:name` tabs.
export function collectSwarmInventory(group, swarms, {apps = [], explicitApps = null, runs = [], functions = [], resources = [], secrets = []}) {
  const swarmApps = explicitApps ?? apps.filter(a => belongsToSwarm(a.swarmId, group, swarms));
  const swarmAppNames = new Set(swarmApps.map(a => a.name));
  const swarmWorkflowApps = swarmApps.filter(a => a.spec?.kind === 'workflow');
  const swarmRuns = runs.filter(r => r.application && swarmAppNames.has(r.application));
  const swarmFunctions = functions.filter(f => belongsToSwarm(f.swarmId, group, swarms) || swarmAppNames.has(f.name));
  const swarmResources = resources.filter(r => belongsToSwarm(r.swarmId, group, swarms) || (r.dependents || []).some(dep => swarmAppNames.has(dep)));
  const swarmSecrets = secrets.filter(s => s.swarm === group.name || (s.owner && swarmAppNames.has(s.owner)));
  return {swarmApps, swarmAppNames, swarmWorkflowApps, swarmRuns, swarmFunctions, swarmResources, swarmSecrets};
}

export function renderSecretsTable(secrets, {swarms = [], showSwarm = true, emptyTitle = 'No secret references', emptyDescription = 'Store encrypted secret values through the CLI.'} = {}) {
  const columns = [
    ['Secret', row => element('span', 'image-label', row.name)],
    ...(showSwarm
      ? [['Swarm', row => row.swarm ? routeLink(row.swarm, '/swarms/' + encodeURIComponent(row.swarm) + '?tab=secrets', 'workload-type text-link') : element('span', 'muted', 'Global')]]
      : []),
    ['Owner', row => row.owner ? routeLink(row.owner, appPath(row.owner)) : element('span', 'muted', 'Shared')],
    ['Revision', row => hashBadge(row.revision)],
  ];
  if (!secrets.length) {
    return InventoryTable(columns, secrets, {emptyTitle, emptyDescription});
  }

  const host = element('div', 'secrets-table-host');
  const form = element('form', 'log-search-form secrets-search-form');
  const input = element('input', 'filter-input log-search-input');
  input.type = 'search';
  input.name = 'q';
  input.placeholder = showSwarm ? 'Search secrets by name, swarm, owner, or revision…' : 'Search secrets by name, owner, or revision…';
  input.autocomplete = 'off';
  input.setAttribute('aria-label', 'Search secret references');
  const clearBtn = Button({
    label: 'Clear',
    onClick: () => {
      input.value = '';
      renderRows();
      input.focus();
    },
  });
  clearBtn.hidden = true;
  const countNote = element('span', 'muted secrets-search-count', '');
  countNote.hidden = true;
  form.append(input, clearBtn, countNote);

  const tableHost = element('div');
  const renderRows = () => {
    const raw = input.value.trim();
    const q = raw.toLowerCase();
    clearBtn.hidden = !raw;
    const matched = q
      ? secrets.filter(row => [row.name, row.swarm, row.owner, row.revision].filter(Boolean).some(val => String(val).toLowerCase().includes(q)))
      : secrets;
    countNote.hidden = !raw;
    if (raw) countNote.textContent = `${matched.length} of ${secrets.length} matching`;
    tableHost.replaceChildren(
      InventoryTable(columns, matched, {
        emptyTitle: raw ? `No secrets matching "${raw}"` : emptyTitle,
        emptyDescription: raw ? 'Try a different search term or clear the filter.' : emptyDescription,
      })
    );
  };

  form.addEventListener('submit', event => { event.preventDefault(); renderRows(); });
  input.addEventListener('input', renderRows);
  input.addEventListener('search', renderRows);
  renderRows();
  host.append(form, tableHost);
  return host;
}

// Render `/secrets` — Swarm-scoped & global encrypted secret references.
export function renderSecretsPage(root, {secrets = [], swarms = [], filter = 'all', onFilter, command}) {
  const swarmNames = [...new Set([
    ...swarms.map(s => s.name).filter(Boolean),
    ...secrets.map(s => s.swarm).filter(Boolean),
  ])].sort((a, b) => (a === 'default' ? -1 : b === 'default' ? 1 : a.localeCompare(b)));

  const swarmScoped = secrets.filter(s => Boolean(s.swarm)).length;
  const appOwned = secrets.filter(s => Boolean(s.owner)).length;
  const globalCount = secrets.filter(s => !s.swarm && !s.owner).length;

  root.append(
    kpiStrip([
      {label: 'Secret references', value: String(secrets.length), detail: 'Encrypted values never enter the dashboard', meta: 'Metadata'},
      {label: 'Swarm-scoped', value: String(swarmScoped), detail: `Across ${swarmNames.length || 1} swarm${swarmNames.length === 1 ? '' : 's'}`},
      {label: 'App-owned', value: String(appOwned), detail: 'Dedicated to a single workload'},
      {label: 'Global', value: String(globalCount), detail: 'Available controller-wide'},
    ])
  );

  const panel = Panel('Secret references', 'Secret names, swarm scopes, and active revisions. Encrypted values remain on the controller.');

  const toolbar = element('div', 'metric-toolbar');
  const scopeGroup = element('div', 'pill-group');
  scopeGroup.setAttribute('role', 'group');
  scopeGroup.setAttribute('aria-label', 'Filter secrets by swarm');
  const options = [['all', 'All'], ['global', 'Global'], ...swarmNames.map(name => [name, name])];
  const current = options.some(([id]) => id === filter) ? filter : 'all';
  for (const [id, label] of options) {
    const btn = element('button', 'pill-button' + (current === id ? ' active' : ''), label);
    btn.type = 'button';
    btn.addEventListener('click', () => onFilter(id));
    scopeGroup.append(btn);
  }
  toolbar.append(scopeGroup);
  panel.content.append(toolbar);

  const filtered = secrets.filter(row => {
    if (current === 'all') return true;
    if (current === 'global') return !row.swarm;
    return row.swarm === current;
  });

  panel.content.append(
    renderSecretsTable(filtered, {
      swarms,
      showSwarm: true,
      emptyTitle: current === 'all' ? 'No secret references' : `No secrets in "${current}"`,
      emptyDescription: current === 'all' || current === 'global'
        ? 'Store encrypted secret values through the CLI.'
        : `Store a secret scoped to "${current}" using --swarm ${current} in your terminal.`,
    })
  );
  root.append(panel.node);

  const cli = element('details', 'settings-disclosure');
  cli.append(element('summary', '', 'Manage secrets from the CLI'));
  const cliBody = element('div', 'panel-body');
  const targetSwarm = current !== 'all' && current !== 'global' ? current : 'SWARM_NAME';
  cliBody.append(
    CommandCard('Store a swarm-scoped secret', ['secret', 'set', 'SECRET_NAME', '--swarm', targetSwarm, '--stdin'], command, 'Read the value securely from stdin in your terminal. Never pass secrets as arguments.'),
    CommandCard('Store a controller-wide secret', ['secret', 'set', 'SECRET_NAME', '--stdin'], command)
  );
  cli.append(cliBody);
  root.append(cli);
}

// Render `/swarms` — First-class swarm directory & creator.
export function renderSwarmsIndex(root, {swarms = [], apps = [], functions = [], resources = [], secrets = [], submitProposal, command}) {
  const list = swarms.length ? swarms : [{id: 'default', name: 'default'}];
  const sorted = [...list].sort((a, b) => (a.name === 'default' ? -1 : b.name === 'default' ? 1 : a.name.localeCompare(b.name)));

  root.append(
    kpiStrip([
      {label: 'Swarms', value: String(sorted.length), detail: 'Isolated workload & secret groups', meta: 'First-class'},
      {label: 'Workloads', value: String(apps.length), detail: `${functions.length} function${functions.length === 1 ? '' : 's'}`},
      {label: 'Databases & caches', value: String(resources.length), detail: 'Private managed data services'},
      {label: 'Secret references', value: String(secrets.length), detail: 'Swarm & global secret metadata'},
    ])
  );

  // Create swarm panel (compact inline form).
  const createPanel = Panel('Create swarm', 'Group applications, functions, workflows, databases, and secrets under a dedicated swarm boundary.');
  const form = element('form', 'inline-form swarm-create-form');
  form.noValidate = true;
  const input = element('input', 'filter-input');
  input.name = 'name';
  input.placeholder = 'production';
  input.autocomplete = 'off';
  input.setAttribute('aria-label', 'Swarm name');
  const submit = Button({label: 'Create swarm', variant: 'primary'});
  submit.type = 'submit';
  const feedback = element('div', 'proposal-feedback');
  feedback.hidden = true;
  const row = element('div', 'inline-form-row');
  row.append(input, submit);
  form.append(row, feedback);
  form.addEventListener('submit', event => {
    event.preventDefault();
    const name = input.value.trim();
    if (!name) {
      feedback.hidden = false;
      feedback.className = 'proposal-feedback is-error';
      feedback.replaceChildren(element('p', '', 'Enter a lowercase swarm name (letters, digits, and hyphens).'));
      input.focus();
      return;
    }
    submitProposal({
      endpoint: '/api/swarms',
      payload: {name},
      feedback,
      submitButton: submit,
      successMessage: `Swarm "${name}" created.`,
      onSuccess: () => { input.value = ''; },
    });
  });
  createPanel.content.append(form);
  root.append(createPanel.node);

  // Paginated Swarms card grid.
  const gridHost = element('div');
  const pageSize = 12;
  let currentPage = 1;
  const renderSwarmPage = () => {
    gridHost.replaceChildren();
    const grid = element('div', 'application-grid swarm-grid');
    const start = (currentPage - 1) * pageSize;
    for (const group of sorted.slice(start, start + pageSize)) {
      const {swarmApps, swarmFunctions, swarmWorkflowApps, swarmResources, swarmSecrets} = collectSwarmInventory(group, sorted, {apps, functions, resources, secrets});

      const card = routeLink('', '/swarms/' + encodeURIComponent(group.name), 'application-card swarm-card');
      card.dataset.swarm = group.name;
      const top = element('div', 'application-card-top');
      const iconWrap = element('span', 'settings-destination-icon');
      iconWrap.append(Icon('layers'));
      const badge = StatusBadge();
      badge.update(group.id === 'default' || group.name === 'default' ? 'default' : 'swarm', 'active');
      top.append(iconWrap, badge.node);

      const titleRow = element('div', 'application-name-row');
      titleRow.append(element('h2', 'app-name', group.name));
      if (group.id && group.id !== group.name) titleRow.append(hashBadge(group.id));

      const stats = element('div', 'application-stats swarm-stats');
      const addStat = (k, v) => {
        const item = element('div', 'application-stat');
        item.append(element('span', '', k), element('strong', '', String(v)));
        stats.append(item);
      };
      addStat('Apps', swarmApps.length);
      addStat('Functions', swarmFunctions.length);
      addStat('Workflows', swarmWorkflowApps.length);
      addStat('Databases', swarmResources.length);
      addStat('Secrets', swarmSecrets.length);

      const bottom = element('div', 'application-card-bottom');
      bottom.append(
        element('span', '', group.id === 'default' ? 'Controller default group' : 'Isolated swarm group'),
        element('span', '', 'Open swarm →')
      );

      card.append(top, titleRow, stats, bottom);
      grid.append(card);
    }
    gridHost.append(grid);
    if (sorted.length > pageSize) {
      const pager = PaginationBar({
        total: sorted.length,
        page: currentPage,
        pageSize,
        pageSizes: [12],
        onPage: next => { currentPage = next; renderSwarmPage(); },
      });
      pager.classList.add('pagination-bar--grid');
      gridHost.append(pager);
    }
  };
  renderSwarmPage();
  root.append(gridHost);

  const cli = element('details', 'settings-disclosure');
  cli.append(element('summary', '', 'Manage swarms from the CLI'));
  const cliBody = element('div', 'panel-body');
  cliBody.append(
    CommandCard('List swarms', ['swarm', 'list'], command),
    CommandCard('Create a swarm', ['swarm', 'create', 'SWARM_NAME'], command),
    CommandCard('Move an app into a swarm', ['swarm', 'move', 'APP_NAME', 'SWARM_NAME'], command)
  );
  cli.append(cliBody);
  root.append(cli);
}

// Render `/swarms/:name` — Tabbed Swarm workspace owning Apps, Workflows, Functions, Databases, Secrets, and Settings.
export function renderSwarmDetail(root, {
  swarm,
  swarms = [],
  apps = [],
  allApps = [],
  runs = [],
  functions = [],
  resources = [],
  secrets = [],
  activeTab,
  onTabChange,
  onDeleted,
  submitProposal,
  command,
}) {
  const {swarmApps, swarmAppNames, swarmWorkflowApps, swarmRuns, swarmFunctions, swarmResources, swarmSecrets} = collectSwarmInventory(swarm, swarms, {
    explicitApps: apps,
    runs,
    functions,
    resources,
    secrets,
  });

  root.append(
    kpiStrip([
      {label: 'Applications', value: String(swarmApps.length), detail: `${swarmWorkflowApps.length} workflow · ${swarmFunctions.length} function`, meta: swarm.name},
      {label: 'Workflow runs', value: String(swarmRuns.length), detail: `${swarmRuns.filter(r => ['running', 'queued'].includes(r.status)).length} active`},
      {label: 'Databases & caches', value: String(swarmResources.length), detail: 'Attached private resources'},
      {label: 'Secret references', value: String(swarmSecrets.length), detail: 'Scoped to this swarm'},
    ])
  );

  // Tab 1: Apps in this swarm (+ move app into this swarm).
  const appsPanel = Panel('Applications in ' + swarm.name, 'All workloads assigned to this swarm.');
  appsPanel.content.append(
    InventoryTable(
      [
        ['Application', row => routeLink(row.name, appPath(row.name))],
        ['Kind', row => element('span', 'workload-type', row.spec?.kind || 'service')],
        ['Status', row => statusNode(row.status || 'running')],
        ['Route / Address', row => row.url || row.spec?.route || 'Private'],
        ['Revision', row => hashBadge(row.revision)],
      ],
      swarmApps,
      {emptyTitle: 'No applications in this swarm yet', emptyDescription: `Deploy with swarm: ${swarm.name} in .hostlier or move an existing app below.`}
    )
  );
  const movableApps = allApps.filter(a => !swarmAppNames.has(a.name));
  if (movableApps.length) {
    const moveForm = element('form', 'inline-form swarm-move-form');
    const select = element('select', 'filter-input');
    select.name = 'app';
    select.setAttribute('aria-label', 'Application to move into swarm');
    for (const app of movableApps) {
      const opt = element('option', '', `${app.name} (${resolveSwarmName(app.swarmId, swarms)})`);
      opt.value = app.name;
      select.append(opt);
    }
    const moveBtn = Button({label: `Move into ${swarm.name}`, variant: 'primary'});
    moveBtn.type = 'submit';
    const moveFeedback = element('div', 'proposal-feedback');
    moveFeedback.hidden = true;
    const moveRow = element('div', 'inline-form-row');
    moveRow.append(select, moveBtn);
    moveForm.append(element('h3', 'subheading', 'Move an existing app into this swarm'), moveRow, moveFeedback);
    moveForm.addEventListener('submit', event => {
      event.preventDefault();
      const appName = select.value;
      if (!appName) return;
      submitProposal({
        endpoint: `/api/swarms/${encodeURIComponent(swarm.name)}/members/${encodeURIComponent(appName)}`,
        payload: {},
        feedback: moveFeedback,
        submitButton: moveBtn,
        successMessage: `Moved "${appName}" into swarm "${swarm.name}".`,
      });
    });
    appsPanel.content.append(moveForm);
  }

  // Tab 2: Workflows in this swarm.
  const wfPanel = Panel('Workflows', 'Durable workflow deployments and recent runs for applications in this swarm.');
  if (swarmWorkflowApps.length) {
    wfPanel.content.append(
      element('h3', 'subheading', 'Workflow deployments'),
      InventoryTable(
        [
          ['Workflow', row => routeLink(row.name, appPath(row.name))],
          ['Package', row => row.spec?.source?.workflow?.package || '—'],
          ['Schedule', row => row.spec?.schedule || 'On-demand'],
          ['Status', row => statusNode(row.status || 'running')],
        ],
        swarmWorkflowApps
      )
    );
  }
  wfPanel.content.append(
    element('h3', 'subheading', 'Recent runs'),
    InventoryTable(
      [
        ['Run', row => routeLink(shortHash(row.id), '/workflows/' + encodeURIComponent(row.id), 'hash-chip text-link')],
        ['Application', row => row.application ? routeLink(row.application, appPath(row.application)) : '—'],
        ['Status', row => statusNode(row.status)],
        ['Steps', row => String(row.steps ?? 0)],
        ['Updated', row => humanTime(row.updatedAt || row.createdAt)],
      ],
      swarmRuns,
      {emptyTitle: 'No workflow runs in this swarm', emptyDescription: 'Runs for workflows and cron jobs inside this swarm appear here.'}
    ),
    element('div', 'panel-footer-actions')
  );
  wfPanel.content.lastChild.append(routeLink('Open all workflows & packages →', '/workflows'));

  // Tab 3: Functions in this swarm.
  const fnPanel = Panel('Serverless functions', 'Scale-to-zero HTTP and scheduled functions inside this swarm.');
  fnPanel.content.append(
    InventoryTable(
      [
        ['Function', row => routeLink(row.name, appPath(row.name))],
        ['Route', row => element('span', 'image-label', row.route || row.url || '—')],
        ['State', row => statusNode(row.sleeping ? 'sleeping' : row.status || 'running')],
        ['Auth', row => element('span', 'workload-type', (row.authMode || 'public').toUpperCase())],
        ['Idle timeout', row => row.idleTimeout || '5m'],
      ],
      swarmFunctions,
      {emptyTitle: 'No serverless functions in this swarm', emptyDescription: 'Deploy a function into this swarm to manage it here.'}
    )
  );
  const fnFooter = element('div', 'panel-footer-actions');
  fnFooter.append(routeLink('Open all serverless functions →', '/functions'));
  fnPanel.content.append(fnFooter);

  // Tab 4: Databases & caches in this swarm.
  const resPanel = Panel('Databases & caches', 'Private resources scoped to or used by apps in this swarm.');
  resPanel.content.append(
    InventoryTable(
      [
        ['Resource', row => routeLink(row.name, '/resources/' + encodeURIComponent(row.name))],
        ['Engine', row => row.type],
        ['State', row => statusNode(row.status)],
        ['Used by', row => LinkList((row.dependents || []).map(name => ({label: name, path: appPath(name)})))],
      ],
      swarmResources,
      {emptyTitle: 'No databases or caches in this swarm', emptyDescription: 'Private resources owned by or bound to apps in this swarm appear here.'}
    )
  );

  // Tab 5: Secrets in this swarm.
  const secPanel = Panel('Secret references', `Encrypted secret metadata scoped to "${swarm.name}". Secret values never leave the controller.`);
  secPanel.content.append(
    renderSecretsTable(swarmSecrets, {
      swarms,
      showSwarm: false,
      emptyTitle: `No secrets in "${swarm.name}"`,
      emptyDescription: `Store a secret scoped to "${swarm.name}" from the CLI using --swarm ${swarm.name}.`,
    }),
    CommandCard('Store a secret in this swarm', ['secret', 'set', 'SECRET_NAME', '--swarm', swarm.name, '--stdin'], command, 'Read the value securely in your terminal.')
  );

  // Tab 6: Swarm settings & lifecycle.
  const cfgPanel = Panel('Swarm settings', 'Identity, CLI commands, and swarm removal.');
  cfgPanel.content.append(
    Facts([
      ['Name', swarm.name],
      ['Swarm ID', hashBadge(swarm.id || swarm.name, {length: 16})],
      ['Type', swarm.id === 'default' ? 'Default controller swarm (permanent)' : 'Custom swarm'],
    ])
  );
  if (swarm.id !== 'default' && swarm.name !== 'default') {
    const deleteFeedback = element('div', 'proposal-feedback');
    deleteFeedback.hidden = true;
    const deleteBtn = Button({
      label: `Delete swarm "${swarm.name}"`,
      onClick: () => {
        submitProposal({
          endpoint: `/api/swarms/${encodeURIComponent(swarm.name)}/delete`,
          payload: {},
          feedback: deleteFeedback,
          submitButton: deleteBtn,
          successMessage: `Swarm "${swarm.name}" deleted.`,
          onSuccess: () => { if (onDeleted) onDeleted(); },
        });
      },
    });
    const dangerRow = element('div', 'panel-footer-actions');
    dangerRow.append(element('span', 'muted', 'A swarm can be deleted once all of its apps, active operations, and secrets are removed.'), deleteBtn);
    cfgPanel.content.append(dangerRow, deleteFeedback);
  }
  cfgPanel.content.append(
    CommandCard('Inspect swarm apps', ['swarm', 'apps', swarm.name], command),
    CommandCard('Grant swarm-scoped access', ['token', 'create', 'ci-deployer', '--preset', 'swarm-operator', '--swarm', swarm.name], command)
  );

  const tabs = Tabs(
    [
      {id: 'apps', label: 'Apps', count: swarmApps.length, panel: appsPanel.node},
      {id: 'workflows', label: 'Workflows', count: swarmWorkflowApps.length + swarmRuns.length, panel: wfPanel.node},
      {id: 'functions', label: 'Functions', count: swarmFunctions.length, panel: fnPanel.node},
      {id: 'resources', label: 'Databases & caches', count: swarmResources.length, panel: resPanel.node},
      {id: 'secrets', label: 'Secrets', count: swarmSecrets.length, panel: secPanel.node},
      {id: 'settings', label: 'Settings', panel: cfgPanel.node},
    ],
    {active: activeTab, onChange: onTabChange, ariaLabel: `${swarm.name} sections`}
  );
  root.append(tabs.node);
}
