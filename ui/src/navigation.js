import { Icon, text } from './components.js';
import { element, routeLink } from './primitives.js';

export const destinations = [
 { key: 'swarms', label: 'Swarms', group: 'Swarm', icon: 'layers', description: 'Organize workloads, databases, workflows, functions, and secrets by swarm.' },
 { key: 'overview', label: 'Apps & tunnels', group: 'Swarm', icon: 'box', description: 'Your apps and tunnels, in one place.' },
 { key: 'deployments', label: 'Apps & tunnels', group: 'Swarm', icon: 'box', description: 'Your apps and tunnels, in one place.' },
 { key: 'tunnels', label: 'Tunnel', group: 'Swarm', icon: 'arrow', description: 'Connection status and access details.' },
 { key: 'workflows', label: 'Workflows', group: 'Swarm', icon: 'activity', description: 'Durable workflow runs, timers, signals, and installed packages.' },
 { key: 'functions', label: 'Functions', group: 'Swarm', icon: 'play', description: 'Scale-to-zero HTTP and scheduled FaaS workloads.' },
 { key: 'resources', label: 'Databases & caches', group: 'Swarm', icon: 'database', description: 'Shared private databases and caches.' },
 { key: 'secrets', label: 'Secrets', group: 'Swarm', icon: 'key', description: 'Encrypted secret references scoped to swarms and applications.' },
 { key: 'observability', label: 'Observability', group: 'Monitor', icon: 'activity', description: 'Controller-wide metrics, logs, and collector health.' },
 { key: 'logs', label: 'Logs', group: 'Monitor', icon: 'history', description: 'Search application logs collected by this controller.' },
 { key: 'operations', label: 'Activity', group: 'Monitor', icon: 'history', description: 'Recent changes across your controller.' },
 { key: 'hosts', label: 'Servers & fleet', group: 'Controller', icon: 'server', description: 'Your controller and enrolled servers.' },
 { key: 'access', label: 'Access & devices', group: 'Controller', icon: 'shield', description: 'Connected devices, API keys, and permissions.' },
 { key: 'recovery', label: 'Backups & recovery', group: 'Controller', icon: 'restart', description: 'Backup schedules and recovery history.' },
 { key: 'settings', label: 'Settings', group: 'Controller', icon: 'settings', description: 'Domains, Fused Engine, secrets, and controller configuration.' },
];
export const sidebarGroups = [
 { label: 'Swarms', keys: ['swarms', 'overview'] },
 { label: 'Monitor', keys: ['observability', 'logs', 'operations'] },
 { label: 'Controller', keys: ['hosts', 'access', 'recovery', 'settings'] },
];
export const appDestinations = [
 { key: 'overview', label: 'Overview', icon: 'grid', description: 'Health and deployment details for this app.' },
 { key: 'metrics', label: 'Metrics', icon: 'activity', description: 'Live measurements for this app.' },
 { key: 'logs', label: 'Logs', icon: 'history', description: 'Runtime output from this app and its components.' },
 { key: 'activity', label: 'Activity', icon: 'history', description: 'Deployments and changes for this app.' },
 { key: 'resources', label: 'Resources', icon: 'database', description: 'The databases and caches this app uses.' },
 { key: 'settings', label: 'Settings', icon: 'settings', description: 'Configuration, endpoints, and revision history.' },
];
export const swarmDestinations = [
 { key: 'apps', label: 'Apps & tunnels', icon: 'box', description: 'Applications and workloads running in this swarm.' },
 { key: 'workflows', label: 'Workflows', icon: 'activity', description: 'Durable workflows and runs inside this swarm.' },
 { key: 'functions', label: 'Functions', icon: 'play', description: 'Serverless functions inside this swarm.' },
 { key: 'resources', label: 'Databases & caches', icon: 'database', description: 'Private databases and caches in this swarm.' },
 { key: 'secrets', label: 'Secrets', icon: 'key', description: 'Encrypted secret references scoped to this swarm.' },
 { key: 'settings', label: 'Swarm settings', icon: 'settings', description: 'Identity, access handoffs, and lifecycle for this swarm.' },
];
export const appPath = (name, view = 'overview') => '/deployments/' + encodeURIComponent(name) + (view === 'overview' ? '' : '?view=' + view);
export const swarmPath = (name, tab = 'apps') => '/swarms/' + encodeURIComponent(name) + (tab === 'apps' ? '' : '?tab=' + tab);
export const destination = key => destinations.find(item => item.key === key);
export function Navigation(root) {
 const toggle = document.getElementById('navigation-toggle'); let context;
 toggle?.addEventListener('click', () => { const open = toggle.getAttribute('aria-expanded') !== 'true'; toggle.setAttribute('aria-expanded', String(open)); root.classList.toggle('is-open', open); });
 root.addEventListener('keydown', event => { if (event.key === 'Escape') { toggle?.setAttribute('aria-expanded', 'false'); root.classList.remove('is-open'); toggle?.focus(); } });
 return {
  select(key, app = null, view = 'overview', swarm = null, swarmTab = 'apps') {
   const next = app ? 'app:' + app : swarm ? 'swarm:' + swarm : '';
   if (context !== next) {
    context = next; root.replaceChildren();
    if (app) {
     root.append(routeLink('← All applications', '/overview', 'back-to-controller'));
     const section = element('div', 'nav-group'); section.append(element('h2', 'nav-group-label', app));
     for (const item of appDestinations) { const link = routeLink('', appPath(app, item.key), 'nav-link'); link.dataset.key = item.key; link.append(Icon(item.icon), element('span', 'nav-title', item.label)); section.append(link); }
     root.append(section);
    } else if (swarm) {
     root.append(routeLink('← All swarms', '/swarms', 'back-to-controller'));
     const section = element('div', 'nav-group'); section.append(element('h2', 'nav-group-label', swarm));
     for (const item of swarmDestinations) { const link = routeLink('', swarmPath(swarm, item.key), 'nav-link'); link.dataset.key = item.key; link.append(Icon(item.icon), element('span', 'nav-title', item.label)); section.append(link); }
     root.append(section);
    } else {
     for (const group of sidebarGroups) {
      const section = element('div', 'nav-group'); section.append(element('h2', 'nav-group-label', group.label));
      for (const itemKey of group.keys) {
       const item = destination(itemKey); if (!item) continue;
       const link = routeLink('', '/' + item.key, 'nav-link'); link.dataset.key = item.key; link.append(Icon(item.icon), element('span', 'nav-title', item.label)); section.append(link);
      }
      root.append(section);
     }
    }
    const note = document.querySelector('.sidebar-note'); if (note) text(note, app ? 'Monitoring this application' : swarm ? 'Managing resources inside this swarm' : 'Select a swarm or open an app to inspect its workloads.');
   }
   const topKeys = new Set(sidebarGroups.flatMap(group => group.keys));
   const activeSwarmTab = swarmDestinations.some(item => item.key === swarmTab) ? swarmTab : 'apps';
   const selected = app ? view : swarm ? activeSwarmTab : ['overview', 'deployments', 'tunnels'].includes(key) ? 'overview' : topKeys.has(key) ? key : destination(key)?.group === 'Swarm' ? 'swarms' : 'settings';
   for (const link of root.querySelectorAll('.nav-link')) { const current = link.dataset.key === selected; link.classList.toggle('selected', current); if (current) link.setAttribute('aria-current', 'page'); else link.removeAttribute('aria-current'); }
   const label = document.getElementById('current-section'); if (label) text(label, app ? app + ' / ' + (appDestinations.find(item => item.key === view)?.label || 'Overview') : swarm ? swarm + ' / ' + (swarmDestinations.find(item => item.key === activeSwarmTab)?.label || 'Apps & tunnels') : destination(selected)?.label || 'Navigation');
   toggle?.setAttribute('aria-expanded', 'false'); root.classList.remove('is-open');
  }
 };
}
