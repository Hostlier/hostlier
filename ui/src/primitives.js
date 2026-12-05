import { text } from './components.js';
// All reusable page primitives assign controller-provided values as text, including diagnostic JSON.
export function element(tag, className = '', value) {
  const node = document.createElement(tag); node.className = className;
  if (value !== undefined) text(node, value);
  return node;
}
export function routeLink(label, path, className = 'text-link') {
  const node = element('a', className, label); node.href = path; node.dataset.route = ''; return node;
}
export function Panel(title, caption) {
  const node = element('section', 'detail-panel'); const head = element('div', 'panel-heading');
  head.append(element('h2', '', title)); if (caption) head.append(element('p', '', caption));
  const content = element('div', 'panel-body'); node.append(head, content); return { node, content };
}
export function Facts(values) {
  const node = element('dl', 'facts');
  for (const [label, value] of values) {
    const row = element('div'), dd = element('dd');
    if (value?.nodeType) dd.append(value); else text(dd, value ?? '—');
    row.append(element('dt', '', label), dd); node.append(row);
  }
  return node;
}
export function JsonDetails(label, value, open = false) {
  const node = element('details', 'json-details'); node.open = open;
  node.append(element('summary', '', label), element('pre', 'code-block', JSON.stringify(value ?? {}, null, 2))); return node;
}

// Quote every dynamic CLI argument as data; the browser never executes a shell command.
export function shellArgument(value) {
  const text = String(value ?? ''); return /^[a-zA-Z0-9_./:@+=,-]+$/.test(text) ? text : "'" + text.replace(/'/g, "'\"'\"'") + "'";
}
export function commandLine(args, connection = {}, host) {
  const suffix = connection.name ? ['--server', connection.name] : connection.url ? ['--server', 'SAVED_PROFILE'] : ['--server', 'PROFILE'];
  const context = connection.cli || {}; const prefix = []; if (context.home) prefix.push('HOSTLIER_HOME=' + shellArgument(context.home)); if (context.caFile) prefix.push('HOSTLIER_CA_FILE=' + shellArgument(context.caFile));
  return [...prefix, [context.binary || 'hostlier', ...args, ...suffix, ...(host ? ['--on', host] : [])].map(shellArgument).join(' ')].join(' ');
}
export function CommandCard(title, args, command, description = 'Run in your terminal. Replace uppercase placeholders and review changes before approving.', host) {
  const node = element('section', 'command-card'); const header = element('div', 'command-heading');
  header.append(element('h3', '', title)); const button = element('button', 'button', 'Copy command'); button.type = 'button'; header.append(button);
  const code = element('code', 'cli-command', command(args)); code.dataset.cliArgs = JSON.stringify(args); if (host) code.dataset.cliHost = host;
  button.addEventListener('click', async () => { try { await navigator.clipboard.writeText(code.textContent); text(button, 'Copied'); } catch { text(button, 'Select and copy below'); } });
  node.append(header, element('p', '', description), code); return node;
}
export function LinkList(items, empty = 'None recorded') {
  const node = element('div', 'related-links'); if (!items.length) node.append(element('span', 'muted', empty));
  for (const item of items) node.append(routeLink(item.label, item.path)); return node;
}
export function PaginationBar({ total, page, pageSize, pageSizes = [10, 25, 50], onPage, onPageSize }) {
  const totalPages = Math.max(1, Math.ceil(total / pageSize));
  const safePage = Math.min(Math.max(1, page), totalPages);
  const start = total ? (safePage - 1) * pageSize + 1 : 0;
  const end = Math.min(total, safePage * pageSize);

  const bar = element('div', 'pagination-bar');
  bar.setAttribute('role', 'navigation');
  bar.setAttribute('aria-label', 'Pagination');

  const summary = element('span', 'pagination-summary', `Showing ${start}–${end} of ${total}`);
  const controls = element('div', 'pagination-controls');

  if (onPageSize && pageSizes.length > 1) {
    const sizeSelect = element('select', 'filter-input pagination-size');
    sizeSelect.setAttribute('aria-label', 'Items per page');
    for (const size of pageSizes) {
      const opt = element('option', '', `${size} / page`);
      opt.value = String(size);
      opt.selected = size === pageSize;
      sizeSelect.append(opt);
    }
    sizeSelect.addEventListener('change', () => onPageSize(Number(sizeSelect.value) || pageSizes[0]));
    controls.append(sizeSelect);
  }

  const prev = element('button', 'button pagination-prev', '← Previous');
  prev.type = 'button';
  prev.disabled = safePage <= 1;
  prev.addEventListener('click', () => { if (safePage > 1) onPage(safePage - 1); });

  const indicator = element('span', 'pagination-page', `Page ${safePage} of ${totalPages}`);

  const next = element('button', 'button pagination-next', 'Next →');
  next.type = 'button';
  next.disabled = safePage >= totalPages;
  next.addEventListener('click', () => { if (safePage < totalPages) onPage(safePage + 1); });

  controls.append(prev, indicator, next);
  bar.append(summary, controls);
  return bar;
}

export function InventoryTable(columns, rows, { emptyTitle = 'Nothing here yet', emptyDescription = 'Records will appear when configured.', pageSize = 10, pageSizes = [10, 25, 50] } = {}) {
  const wrapper = element('div', 'table-container');
  if (!rows.length) { const empty = element('div', 'empty-state'); empty.append(element('strong', '', emptyTitle), element('p', '', emptyDescription)); wrapper.append(empty); return wrapper; }
  const table = element('table', 'inventory-table'); const head = element('thead'); const line = element('tr');
  for (const [title] of columns) { const th = element('th', '', title); th.scope = 'col'; line.append(th); } head.append(line); table.append(head);
  const body = element('tbody');
  table.append(body);
  wrapper.append(table);

  let currentPage = 1;
  let currentSize = pageSize > 0 ? pageSize : rows.length;
  let pagerNode = null;

  const renderPage = () => {
    const totalPages = Math.max(1, Math.ceil(rows.length / currentSize));
    if (currentPage > totalPages) currentPage = totalPages;
    const start = pageSize > 0 ? (currentPage - 1) * currentSize : 0;
    const slice = pageSize > 0 ? rows.slice(start, start + currentSize) : rows;
    body.replaceChildren();
    for (const row of slice) {
      const tr = element('tr');
      for (const [, render] of columns) {
        const td = element('td');
        const value = render(row);
        if (value?.nodeType) td.append(value); else text(td, value);
        tr.append(td);
      }
      body.append(tr);
    }
    if (pagerNode) { pagerNode.remove(); pagerNode = null; }
    if (pageSize > 0 && rows.length > Math.min(...pageSizes, pageSize)) {
      pagerNode = PaginationBar({
        total: rows.length,
        page: currentPage,
        pageSize: currentSize,
        pageSizes,
        onPage: next => { currentPage = next; renderPage(); },
        onPageSize: size => { currentSize = size; currentPage = 1; renderPage(); },
      });
      wrapper.append(pagerNode);
    }
  };
  renderPage();
  return wrapper;
}
export function humanTime(value) {
  return value && new Date(value).getUTCFullYear() > 2000 ? new Date(value).toLocaleString() : '—';
}
export function values(object) { return Array.isArray(object) ? object : Object.entries(object || {}).map(([id, value]) => ({ ...value, id: value?.id || id, name: value?.name || id })); }

// Accessible underline tab bar keeping tab panels mounted (toggled with hidden) so form state survives tab switches.
export function Tabs(items, { active, onChange, ariaLabel = 'Sections' } = {}) {
  const valid = items.filter(Boolean);
  let current = valid.some(item => item.id === active) ? active : valid[0]?.id || '';
  const root = element('div', 'tabs-container');
  const bar = element('div', 'tab-bar');
  bar.setAttribute('role', 'tablist');
  bar.setAttribute('aria-label', ariaLabel);
  const panelsHost = element('div', 'tab-panels');
  const buttons = new Map();
  const panels = new Map();

  const select = (id, notify = true) => {
    if (!panels.has(id)) return;
    current = id;
    for (const [key, btn] of buttons) {
      const isSelected = key === id;
      btn.classList.toggle('active', isSelected);
      btn.setAttribute('aria-selected', String(isSelected));
      btn.tabIndex = isSelected ? 0 : -1;
    }
    for (const [key, panel] of panels) {
      panel.hidden = key !== id;
    }
    if (notify && onChange) onChange(id);
  };

  for (const item of valid) {
    const btn = element('button', 'tab-button');
    btn.type = 'button';
    btn.setAttribute('role', 'tab');
    btn.dataset.tab = item.id;
    btn.append(element('span', '', item.label));
    if (item.count !== undefined && item.count !== null) {
      btn.append(element('span', 'count', String(item.count)));
    }
    btn.addEventListener('click', () => select(item.id, true));
    btn.addEventListener('keydown', event => {
      const keys = [...buttons.keys()];
      const index = keys.indexOf(item.id);
      let next = null;
      if (event.key === 'ArrowRight') next = keys[(index + 1) % keys.length];
      else if (event.key === 'ArrowLeft') next = keys[(index - 1 + keys.length) % keys.length];
      else if (event.key === 'Home') next = keys[0];
      else if (event.key === 'End') next = keys[keys.length - 1];
      if (next) {
        event.preventDefault();
        select(next, true);
        buttons.get(next)?.focus();
      }
    });
    bar.append(btn);
    buttons.set(item.id, btn);

    const panel = element('div', 'tab-panel');
    panel.setAttribute('role', 'tabpanel');
    panel.dataset.tab = item.id;
    const nodes = Array.isArray(item.panel) ? item.panel : [item.panel];
    for (const node of nodes) if (node) panel.append(node);
    panelsHost.append(panel);
    panels.set(item.id, panel);
  }

  select(current, false);
  root.append(bar, panelsHost);
  return {
    node: root,
    select: id => select(id, false),
    active: () => current,
    setCount(id, count) {
      const btn = buttons.get(id);
      if (!btn) return;
      let badge = btn.querySelector('.count');
      if (count === undefined || count === null) {
        badge?.remove();
        return;
      }
      if (!badge) {
        badge = element('span', 'count', String(count));
        btn.append(badge);
      } else {
        text(badge, String(count));
      }
    },
  };
}
