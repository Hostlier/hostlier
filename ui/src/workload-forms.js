// Interactive registration, execution, signal, invocation, and pod resource editing forms.
import { Button, StatusBadge, text } from './components.js';
import { element, routeLink, Panel, CommandCard, JsonDetails } from './primitives.js';
import { shortHash } from './format.js';
import {
  checkboxControl,
  formField,
  secretSelectOptions,
  selectControl,
  submitProposal,
  textareaControl,
  textInput,
} from './proposals.js';

function parseOptionalJSON(raw, requireObject = false) {
  const trimmed = String(raw || '').trim();
  if (!trimmed) return {};
  const parsed = JSON.parse(trimmed);
  if (requireObject && (parsed === null || typeof parsed !== 'object' || Array.isArray(parsed))) {
    throw new Error('Payload must be a JSON object such as {"key":"value"}');
  }
  return parsed;
}

function showInlineError(feedback, message) {
  feedback.hidden = false;
  feedback.className = 'proposal-feedback is-error';
  feedback.replaceChildren(element('p', '', message));
}

// Register or update a consolidated `kind: workflow` deployment (schedule + optional HTTP API).
export function buildWorkflowRegisterPanel(ctx, { packages = [], secrets = [], defaultSwarm = '' }) {
  const panel = Panel(
    'Register durable workflow',
    'Deploy a kind: workflow with optional cron scheduling and a user-exposed HTTPS API. Reviewed and applied via passkey approval.'
  );
  const pkgList = Array.isArray(packages) ? packages : [];
  const form = element('form', 'inline-form workflow-register-form');
  const grid = element('div', 'token-form-grid');

  const nameInput = textInput('name', { placeholder: 'order-fulfillment', required: true });
  const swarmInput = textInput('swarm', { value: defaultSwarm, placeholder: 'default (optional swarm)' });
  const pkgSelect = selectControl(
    'package',
    pkgList.length
      ? pkgList.map(p => [p.name, `${p.name}${p.digest ? ` (${shortHash(p.digest)})` : ''}`])
      : [['', 'No installed packages yet — enter below']],
    pkgList[0]?.name || ''
  );
  const customPkgInput = textInput('customPackage', { placeholder: 'installed-package-name' });
  const scheduleInput = textInput('schedule', { placeholder: '0 2 * * * (optional cron)' });
  const tzInput = textInput('timeZone', { placeholder: 'Etc/UTC' });
  const apiRouteInput = textInput('apiRoute', { placeholder: 'https://api.example.com/orders (optional)' });
  const authModeSelect = selectControl(
    'authMode',
    [
      ['controller', 'Controller credentials (default)'],
      ['bearer', 'Bearer token secret'],
      ['hmac', 'HMAC-SHA256 webhook signature'],
      ['public', 'Public (unauthenticated)'],
    ],
    'controller'
  );
  const secretSelect = selectControl('authSecret', secretSelectOptions(secrets, 'Select secret…'));
  const secretFallback = textInput('authSecretCustom', { placeholder: 'or type secret name' });
  const headerInput = textInput('authHeader', { placeholder: 'X-Hostlier-Signature-256' });
  const syncWaitInput = textInput('syncWaitSeconds', { type: 'number', min: 0, max: 60, value: '0' });
  const timeoutInput = textInput('timeoutSeconds', { type: 'number', min: 0, max: 3600, value: '0', placeholder: 'Default' });
  const cpuInput = textInput('cpu', { placeholder: '0.5' });
  const memInput = textInput('memory', { placeholder: '256Mi' });

  const signalsCheck = checkboxControl('allowSignals', 'Allow external signals (POST /{runId}/signal/{name})', true);
  const cancelCheck = checkboxControl('allowCancel', 'Allow run cancellation (POST /{runId}/cancel)', false);

  grid.append(
    formField('Workflow name', nameInput),
    formField('Swarm (optional)', swarmInput, 'Defaults to the default swarm'),
    pkgList.length ? formField('Installed package', pkgSelect) : formField('Workflow package', customPkgInput),
    formField('Cron schedule (optional)', scheduleInput, '5-field cron expression'),
    formField('Time zone', tzInput, 'Required only with schedule'),
    formField('Exposed API route (optional)', apiRouteInput, 'HTTPS hostname or path prefix'),
    formField('API auth mode', authModeSelect),
    formField('Auth secret', secrets.length ? secretSelect : secretFallback),
    formField('HMAC header', headerInput, 'Used only with HMAC mode'),
    formField('Sync wait cap (0–60s)', syncWaitInput, 'Allows ?wait= synchronous responses'),
    formField('Pod timeout (seconds)', timeoutInput, '0 uses controller default'),
    formField('Pod CPU limit', cpuInput, 'e.g. 0.5 or 1'),
    formField('Pod memory limit', memInput, 'e.g. 256Mi or 1Gi')
  );

  const toggleRow = element('div', 'inline-form-actions');
  toggleRow.append(signalsCheck.wrap, cancelCheck.wrap);

  const syncAuthFields = () => {
    const hasRoute = Boolean(apiRouteInput.value.trim());
    authModeSelect.disabled = !hasRoute;
    syncWaitInput.disabled = !hasRoute;
    signalsCheck.input.disabled = !hasRoute;
    cancelCheck.input.disabled = !hasRoute;
    const needsSecret = hasRoute && (authModeSelect.value === 'bearer' || authModeSelect.value === 'hmac');
    secretSelect.disabled = !needsSecret;
    secretFallback.disabled = !needsSecret;
    headerInput.disabled = !(hasRoute && authModeSelect.value === 'hmac');
  };
  apiRouteInput.addEventListener('input', syncAuthFields);
  authModeSelect.addEventListener('change', syncAuthFields);
  syncAuthFields();

  const submit = Button({ label: 'Register workflow', variant: 'primary' });
  submit.type = 'submit';
  const actions = element('div', 'inline-form-actions');
  actions.append(submit);
  const feedback = element('div', 'proposal-feedback');
  feedback.hidden = true;

  form.append(grid, toggleRow, actions, feedback);
  form.addEventListener('submit', event => {
    event.preventDefault();
    const pkgName = pkgList.length ? pkgSelect.value.trim() : customPkgInput.value.trim();
    if (!pkgName) {
      showInlineError(feedback, 'Install or specify a workflow package name first.');
      return;
    }
    const selectedPkg = pkgList.find(p => p.name === pkgName);
    const payload = {
      name: nameInput.value.trim(),
      package: pkgName,
      digest: selectedPkg?.digest || '',
      schedule: scheduleInput.value.trim(),
      timeZone: tzInput.value.trim(),
      apiRoute: apiRouteInput.value.trim(),
      cpu: cpuInput.value.trim(),
      memory: memInput.value.trim(),
    };
    if (swarmInput.value.trim()) payload.swarm = swarmInput.value.trim();
    const timeoutVal = parseInt(timeoutInput.value, 10);
    if (Number.isFinite(timeoutVal) && timeoutVal > 0) payload.timeoutSeconds = timeoutVal;
    if (payload.apiRoute) {
      payload.authMode = authModeSelect.value;
      const secretVal = (secrets.length ? secretSelect.value : secretFallback.value).trim();
      if (secretVal) payload.authSecret = secretVal;
      if (payload.authMode === 'hmac' && headerInput.value.trim()) payload.authHeader = headerInput.value.trim();
      const syncWait = parseInt(syncWaitInput.value, 10);
      if (Number.isFinite(syncWait) && syncWait > 0) payload.syncWaitSeconds = syncWait;
      payload.allowSignals = signalsCheck.input.checked;
      payload.allowCancel = cancelCheck.input.checked;
    }
    submitProposal(ctx, {
      endpoint: '/api/workflows/register',
      payload,
      feedback,
      submitButton: submit,
      successMessage: `Workflow "${payload.name}" deployment accepted.`,
      onSuccess: (_res, box) => {
        box.append(routeLink(`Open ${payload.name} →`, '/deployments/' + encodeURIComponent(payload.name), 'text-link'));
      },
    });
  });

  panel.content.append(form);
  return panel.node;
}

// Start a single durable workflow execution against an installed package.
export function buildWorkflowRunPanel(ctx, { packages = [], defaultPackage = '', defaultDigest = '' }) {
  const panel = Panel(
    'Run a durable workflow',
    'Start an execution with JSON input. The controller pins the exact package digest for approval before running.'
  );
  const pkgList = Array.isArray(packages) ? packages : [];
  const form = element('form', 'inline-form workflow-run-form');
  const grid = element('div', 'token-form-grid');

  const useSelect = !defaultPackage && pkgList.length > 0;
  const pkgSelect = selectControl(
    'package',
    pkgList.map(p => [p.name, `${p.name}${p.digest ? ` (${shortHash(p.digest)})` : ''}`]),
    pkgList[0]?.name || ''
  );
  const pkgInput = textInput('package', { value: defaultPackage, placeholder: 'workflow-package-name', required: true });
  const cpuInput = textInput('cpu', { placeholder: 'Default' });
  const memInput = textInput('memory', { placeholder: 'Default' });
  const timeoutInput = textInput('timeoutSeconds', { type: 'number', min: 0, max: 3600, placeholder: 'Default' });
  const inputArea = textareaControl('input', { value: '{\n  \n}', rows: 4, placeholder: '{"orderId": "123"}' });

  grid.append(
    formField('Workflow package', useSelect ? pkgSelect : pkgInput),
    formField('Pod CPU limit (optional)', cpuInput),
    formField('Pod memory limit (optional)', memInput),
    formField('Timeout seconds (optional)', timeoutInput)
  );

  const submit = Button({ label: 'Start workflow run', variant: 'primary' });
  submit.type = 'submit';
  const actions = element('div', 'inline-form-actions');
  actions.append(submit);
  const feedback = element('div', 'proposal-feedback');
  feedback.hidden = true;

  form.append(grid, formField('JSON input payload', inputArea), actions, feedback);
  form.addEventListener('submit', event => {
    event.preventDefault();
    const pkgName = (useSelect ? pkgSelect.value : pkgInput.value).trim();
    if (!pkgName) {
      showInlineError(feedback, 'Select or enter an installed workflow package name.');
      return;
    }
    let parsedInput;
    try {
      parsedInput = parseOptionalJSON(inputArea.value, false);
    } catch (err) {
      showInlineError(feedback, `Invalid JSON input: ${err.message}`);
      return;
    }
    const matched = pkgList.find(p => p.name === pkgName);
    const payload = {
      package: pkgName,
      digest: defaultDigest || matched?.digest || '',
      input: parsedInput,
    };
    if (cpuInput.value.trim()) payload.cpu = cpuInput.value.trim();
    if (memInput.value.trim()) payload.memory = memInput.value.trim();
    const tSec = parseInt(timeoutInput.value, 10);
    if (Number.isFinite(tSec) && tSec > 0) payload.timeoutSeconds = tSec;

    submitProposal(ctx, {
      endpoint: '/api/workflows/run',
      payload,
      feedback,
      submitButton: submit,
      successMessage: `Started workflow run for "${pkgName}".`,
      onSuccess: (result, box) => {
        if (result?.id) {
          box.append(routeLink(`Inspect run ${shortHash(result.id)} →`, '/workflows/' + encodeURIComponent(result.id), 'text-link'));
        }
      },
    });
  });

  panel.content.append(form);
  return panel.node;
}

// Send an external signal or cancel an active/waiting durable workflow run.
export function buildWorkflowRunActionsPanel(ctx, run) {
  const panel = Panel(
    'Signal or cancel run',
    run.waitingSignal
      ? `This run is currently paused waiting for signal "${run.waitingSignal}".`
      : 'Deliver a buffered JSON signal or cancel this active durable run.'
  );
  const form = element('form', 'inline-form workflow-signal-form');
  const sigInput = textInput('signal', {
    value: run.waitingSignal || '',
    placeholder: 'manager-approval',
    required: true,
  });
  const payloadArea = textareaControl('payload', { value: '{}', rows: 3, placeholder: '{"approved": true}' });
  const sendBtn = Button({ label: 'Send signal', variant: 'primary' });
  sendBtn.type = 'submit';
  const cancelBtn = Button({
    label: 'Cancel run',
    onClick: () => {
      submitProposal(ctx, {
        endpoint: '/api/workflows/' + encodeURIComponent(run.id) + '/cancel',
        payload: {},
        feedback,
        submitButton: cancelBtn,
        successMessage: `Cancellation submitted for run ${shortHash(run.id)}.`,
      });
    },
  });
  const actions = element('div', 'inline-form-actions');
  actions.append(sendBtn, cancelBtn);
  const feedback = element('div', 'proposal-feedback');
  feedback.hidden = true;

  form.append(formField('Signal name', sigInput), formField('JSON object payload', payloadArea), actions, feedback);
  form.addEventListener('submit', event => {
    event.preventDefault();
    const signal = sigInput.value.trim();
    if (!signal) {
      showInlineError(feedback, 'Enter a signal name.');
      return;
    }
    let parsed;
    try {
      parsed = parseOptionalJSON(payloadArea.value, true);
    } catch (err) {
      showInlineError(feedback, `Invalid JSON signal payload: ${err.message}`);
      return;
    }
    submitProposal(ctx, {
      endpoint: '/api/workflows/' + encodeURIComponent(run.id) + '/signal',
      payload: { signal, payload: parsed },
      feedback,
      submitButton: sendBtn,
      successMessage: `Delivered signal "${signal}" to run ${shortHash(run.id)}.`,
    });
  });

  panel.content.append(form);
  return panel.node;
}

// Register a container-backed `kind: function` directly or generate zero-Dockerfile Go/Minion CLI scaffolding.
export function buildFunctionRegisterPanel(ctx, { secrets = [], command, defaultSwarm = '' }) {
  const panel = Panel(
    'Register serverless function',
    'Deploy a scale-to-zero kind: function directly from a container image, or generate local Go/Minion scaffolding.'
  );

  const modeBar = element('div', 'pill-group');
  const imageWrap = element('div');
  const codeWrap = element('div');
  codeWrap.hidden = true;

  const imgTab = element('button', 'pill-button active', 'Container image (deploy now)');
  imgTab.type = 'button';
  const codeTab = element('button', 'pill-button', 'Go / Minion code (CLI)');
  codeTab.type = 'button';
  imgTab.addEventListener('click', () => {
    imgTab.classList.add('active');
    codeTab.classList.remove('active');
    imageWrap.hidden = false;
    codeWrap.hidden = true;
  });
  codeTab.addEventListener('click', () => {
    codeTab.classList.add('active');
    imgTab.classList.remove('active');
    codeWrap.hidden = false;
    imageWrap.hidden = true;
  });
  modeBar.append(imgTab, codeTab);

  // 1. Direct container-image function registration form.
  const form = element('form', 'inline-form function-register-form');
  const grid = element('div', 'token-form-grid');
  const nameInput = textInput('name', { placeholder: 'image-resize', required: true });
  const swarmInput = textInput('swarm', { value: defaultSwarm, placeholder: 'default (optional swarm)' });
  const routeInput = textInput('route', { placeholder: 'https://fn.example.com/resize', required: true });
  const imageInput = textInput('image', { placeholder: 'ghcr.io/acme/resize:1.0', required: true });
  const portInput = textInput('port', { type: 'number', min: 1, max: 65535, value: '8080' });
  const idleInput = textInput('idleTimeout', { value: '5m', placeholder: '5m' });
  const timeoutInput = textInput('timeoutSeconds', { type: 'number', min: 1, max: 300, value: '30' });
  const authModeSelect = selectControl(
    'authMode',
    [
      ['public', 'Public (unauthenticated)'],
      ['bearer', 'Bearer token secret'],
      ['hmac', 'HMAC-SHA256 webhook signature'],
    ],
    'public'
  );
  const secretSelect = selectControl('authSecret', secretSelectOptions(secrets, 'Select secret…'));
  const secretFallback = textInput('authSecretCustom', { placeholder: 'secret name' });
  const headerInput = textInput('authHeader', { placeholder: 'X-Hostlier-Signature-256' });
  const scheduleInput = textInput('schedule', { placeholder: '*/15 * * * * (optional cron)' });
  const tzInput = textInput('timeZone', { placeholder: 'Etc/UTC' });
  const cpuInput = textInput('cpu', { placeholder: '0.5', value: '0.5' });
  const memInput = textInput('memory', { placeholder: '256Mi', value: '256Mi' });

  grid.append(
    formField('Function name', nameInput),
    formField('Swarm (optional)', swarmInput, 'Defaults to the default swarm'),
    formField('HTTPS route', routeInput, 'Root hostname or /path mount'),
    formField('Container image', imageInput),
    formField('Container port', portInput),
    formField('Idle scale-to-zero timeout', idleInput, 'e.g. 30s, 5m, 1h (1s–720h)'),
    formField('Request timeout (seconds)', timeoutInput, '1–300 seconds'),
    formField('Gateway auth mode', authModeSelect, 'Verified before cold-start wake'),
    formField('Auth secret', secrets.length ? secretSelect : secretFallback),
    formField('HMAC header', headerInput, 'Used only with HMAC mode'),
    formField('Cron schedule (optional)', scheduleInput),
    formField('Time zone', tzInput),
    formField('Pod CPU limit', cpuInput),
    formField('Pod memory limit', memInput)
  );

  const syncAuth = () => {
    const needsSecret = authModeSelect.value === 'bearer' || authModeSelect.value === 'hmac';
    secretSelect.disabled = !needsSecret;
    secretFallback.disabled = !needsSecret;
    headerInput.disabled = authModeSelect.value !== 'hmac';
  };
  authModeSelect.addEventListener('change', syncAuth);
  syncAuth();

  const submit = Button({ label: 'Register function', variant: 'primary' });
  submit.type = 'submit';
  const actions = element('div', 'inline-form-actions');
  actions.append(submit);
  const feedback = element('div', 'proposal-feedback');
  feedback.hidden = true;

  form.append(grid, actions, feedback);
  form.addEventListener('submit', event => {
    event.preventDefault();
    const payload = {
      name: nameInput.value.trim(),
      route: routeInput.value.trim(),
      image: imageInput.value.trim(),
      port: parseInt(portInput.value, 10) || 8080,
      idleTimeout: idleInput.value.trim(),
      timeoutSeconds: parseInt(timeoutInput.value, 10) || 30,
      authMode: authModeSelect.value,
      schedule: scheduleInput.value.trim(),
      timeZone: tzInput.value.trim(),
      cpu: cpuInput.value.trim(),
      memory: memInput.value.trim(),
    };
    if (swarmInput.value.trim()) payload.swarm = swarmInput.value.trim();
    const secretVal = (secrets.length ? secretSelect.value : secretFallback.value).trim();
    if ((payload.authMode === 'bearer' || payload.authMode === 'hmac') && secretVal) payload.authSecret = secretVal;
    if (payload.authMode === 'hmac' && headerInput.value.trim()) payload.authHeader = headerInput.value.trim();

    submitProposal(ctx, {
      endpoint: '/api/functions/register',
      payload,
      feedback,
      submitButton: submit,
      successMessage: `Function "${payload.name}" deployment accepted.`,
      onSuccess: (_res, box) => {
        box.append(routeLink(`Open ${payload.name} →`, '/deployments/' + encodeURIComponent(payload.name), 'text-link'));
      },
    });
  });
  imageWrap.append(form);

  // 2. Zero-Dockerfile Go / Minion scaffold command generator.
  const scaffoldGrid = element('div', 'token-form-grid');
  const rtSelect = selectControl('runtime', [['go', 'Go (pkg/functionkit)'], ['minion', 'TypeScript / Minion']], 'go');
  const fnName = textInput('fnName', { value: 'hello-fn', placeholder: 'hello-fn' });
  const fnRoute = textInput('fnRoute', { value: 'https://fn.example.com/hello', placeholder: 'https://fn.example.com/hello' });
  const fnAuth = selectControl('fnAuth', [['public', 'public'], ['bearer', 'bearer'], ['hmac', 'hmac']], 'public');
  scaffoldGrid.append(
    formField('Runtime', rtSelect),
    formField('Function name', fnName),
    formField('HTTPS route', fnRoute),
    formField('Auth mode', fnAuth)
  );
  const cmdHost = element('div', 'panel-body');
  const renderScaffoldCommands = () => {
    const n = fnName.value.trim() || 'hello-fn';
    const r = fnRoute.value.trim() || 'https://fn.example.com/hello';
    const rt = rtSelect.value;
    const auth = fnAuth.value;
    const initArgs = ['init', '--kind', 'function', '--name', n, '--route', r, '--runtime', rt];
    if (auth !== 'public') initArgs.push('--auth', auth, '--auth-secret', `${n}-secret`);
    cmdHost.replaceChildren(
      CommandCard('1. Scaffold zero-Dockerfile function locally', initArgs, command),
      CommandCard('2. Build and deploy to this controller', ['deploy', '--file', 'hostlier.yaml'], command)
    );
  };
  for (const ctrl of [rtSelect, fnName, fnRoute, fnAuth]) ctrl.addEventListener('input', renderScaffoldCommands);
  rtSelect.addEventListener('change', renderScaffoldCommands);
  fnAuth.addEventListener('change', renderScaffoldCommands);
  renderScaffoldCommands();
  codeWrap.append(
    element('p', 'muted', 'Zero-Dockerfile Go and TypeScript functions compile local source files before pushing an immutable digest to the controller.'),
    scaffoldGrid,
    cmdHost
  );

  panel.content.append(modeBar, imageWrap, codeWrap);
  return panel.node;
}

// Interactive test-invocation panel for any deployed `kind: function`.
export function buildFunctionInvokePanel(ctx, { name, route = '' }) {
  const panel = Panel(
    'Run / Test invoke function',
    `Send an authenticated test request through the controller to "${name}"${route ? ` (${route})` : ''}. Wakes sleeping functions automatically.`
  );
  const form = element('form', 'inline-form function-invoke-form');
  const grid = element('div', 'token-form-grid');
  const methodSelect = selectControl(
    'method',
    [['POST', 'POST'], ['GET', 'GET'], ['PUT', 'PUT'], ['PATCH', 'PATCH'], ['DELETE', 'DELETE']],
    'POST'
  );
  const pathInput = textInput('path', { value: '/', placeholder: '/ or /subpath' });
  const headersArea = textareaControl('headers', { value: '{"Content-Type": "application/json"}', rows: 2 });
  const bodyArea = textareaControl('body', { value: '{}', rows: 4, placeholder: '{"hello": "world"}' });

  grid.append(formField('HTTP method', methodSelect), formField('Relative path', pathInput));

  const runBtn = Button({ label: 'Invoke function', variant: 'primary' });
  runBtn.type = 'submit';
  const actions = element('div', 'inline-form-actions');
  actions.append(runBtn);

  const feedback = element('div', 'proposal-feedback');
  feedback.hidden = true;
  const outputBox = element('div', 'invoke-result-box');
  outputBox.hidden = true;

  form.append(grid, formField('Headers (JSON object)', headersArea), formField('Request body', bodyArea), actions, feedback, outputBox);
  form.addEventListener('submit', async event => {
    event.preventDefault();
    let headers = {};
    try {
      headers = parseOptionalJSON(headersArea.value, true);
    } catch (err) {
      showInlineError(feedback, `Invalid headers JSON: ${err.message}`);
      return;
    }
    const payload = {
      method: methodSelect.value,
      path: pathInput.value.trim() || '/',
      headers,
      body: methodSelect.value === 'GET' ? '' : bodyArea.value,
    };
    runBtn.disabled = true;
    feedback.hidden = false;
    feedback.className = 'proposal-feedback';
    feedback.replaceChildren(element('p', 'muted', 'Invoking function (cold start may take a moment)…'));
    try {
      const res = await ctx.api('/api/functions/' + encodeURIComponent(name) + '/invoke', payload);
      if (!ctx.current()) return;
      feedback.hidden = true;
      outputBox.hidden = false;
      outputBox.replaceChildren();
      const head = element('div', 'proposal-pending-head');
      const badge = StatusBadge();
      const ok = res.status >= 200 && res.status < 400;
      badge.update(`HTTP ${res.status}`, ok ? 'active' : 'attention');
      head.append(badge.node, element('span', 'hash-chip', `${res.durationMs ?? 0} ms`));
      let formatted = res.body || '';
      try {
        if (formatted.trim().startsWith('{') || formatted.trim().startsWith('[')) {
          formatted = JSON.stringify(JSON.parse(formatted), null, 2);
        }
      } catch {
        /* Render raw text when body is not JSON. */
      }
      outputBox.append(
        head,
        element('pre', 'code-block', formatted || '(empty response body)'),
        JsonDetails('Response headers', res.headers || {})
      );
    } catch (err) {
      if (!ctx.current()) return;
      outputBox.hidden = true;
      showInlineError(feedback, err.message || 'Function invocation failed');
    } finally {
      if (ctx.current()) runBtn.disabled = false;
    }
  });

  panel.content.append(form);
  return panel.node;
}

// Edit pod CPU/memory limits, optional requests, and optional replica count for a deployed workload.
export function buildPodResourcesPanel(ctx, data) {
  const spec = data?.spec || {};
  if (spec.kind === 'memory' || (spec.kind === 'cron' && Boolean(spec.http))) return null;

  const isStandardService = !spec.kind;
  const supportsRequests = spec.version === 1 || spec.kind === 'workflow' || Boolean(spec.requests);

  const panel = Panel(
    'Edit pod resources',
    'Adjust CPU and memory limits for this deployment. Changes create a controller plan and require passkey approval before rolling out.'
  );
  const form = element('form', 'inline-form pod-resources-form');
  const grid = element('div', 'token-form-grid');

  const cpuInput = textInput('cpu', { value: spec.resources?.cpu || '', placeholder: 'e.g. 0.5, 1, 2' });
  const memInput = textInput('memory', { value: spec.resources?.memory || '', placeholder: 'e.g. 256Mi, 512Mi, 1Gi' });
  grid.append(
    formField('CPU limit (cores)', cpuInput, 'Hard CPU ceiling per pod'),
    formField('Memory limit', memInput, 'Hard RAM ceiling (Mi or Gi)')
  );

  let reqCpuInput = null;
  let reqMemInput = null;
  let clearReqCheck = null;
  if (supportsRequests) {
    reqCpuInput = textInput('requestCpu', { value: spec.requests?.cpu || '', placeholder: 'e.g. 0.25' });
    reqMemInput = textInput('requestMemory', { value: spec.requests?.memory || '', placeholder: 'e.g. 128Mi' });
    grid.append(
      formField('CPU request (optional)', reqCpuInput, 'Guaranteed scheduler CPU'),
      formField('Memory request (optional)', reqMemInput, 'Guaranteed scheduler RAM')
    );
    clearReqCheck = checkboxControl('clearRequests', 'Reset custom resource requests to controller defaults', false);
  }

  let replicasInput = null;
  if (isStandardService) {
    const autoManaged = Boolean(spec.autoscaling || spec.sleepAfter);
    replicasInput = textInput('replicas', {
      type: 'number',
      min: 0,
      max: 100,
      value: autoManaged ? '' : spec.replicas != null ? String(spec.replicas) : '',
      placeholder: autoManaged ? 'Leave blank to keep autoscaling / sleep' : '1',
    });
    grid.append(
      formField(
        'Replicas (optional)',
        replicasInput,
        autoManaged ? 'Setting a fixed number disables autoscaling and idle sleep' : 'Number of running pods'
      )
    );
  }

  const submit = Button({ label: 'Review & apply resource change', variant: 'primary' });
  submit.type = 'submit';
  const actions = element('div', 'inline-form-actions');
  actions.append(submit);
  const feedback = element('div', 'proposal-feedback');
  feedback.hidden = true;

  form.append(grid);
  if (clearReqCheck) form.append(clearReqCheck.wrap);
  form.append(actions, feedback);

  form.addEventListener('submit', event => {
    event.preventDefault();
    const payload = {};
    if (cpuInput.value.trim()) payload.cpu = cpuInput.value.trim();
    if (memInput.value.trim()) payload.memory = memInput.value.trim();
    if (clearReqCheck?.input.checked) {
      payload.clearRequests = true;
    } else if (supportsRequests) {
      if (reqCpuInput.value.trim()) payload.requestCpu = reqCpuInput.value.trim();
      if (reqMemInput.value.trim()) payload.requestMemory = reqMemInput.value.trim();
    }
    if (replicasInput && replicasInput.value.trim() !== '') {
      const count = parseInt(replicasInput.value.trim(), 10);
      if (!Number.isFinite(count) || count < 0) {
        showInlineError(feedback, 'Replicas must be a nonnegative integer.');
        return;
      }
      payload.replicas = count;
    }
    if (Object.keys(payload).length === 0) {
      showInlineError(feedback, 'Enter at least one CPU, memory, request, or replica value to update.');
      return;
    }
    submitProposal(ctx, {
      endpoint: '/api/deployments/' + encodeURIComponent(data.name) + '/resources',
      payload,
      feedback,
      submitButton: submit,
      successMessage: `Resource update accepted for "${data.name}".`,
    });
  });

  panel.content.append(form);
  return panel.node;
}
