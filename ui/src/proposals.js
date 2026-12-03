// Shared passkey-approved proposal submission and form control helpers for Hostlier dashboard views.
import {Button} from './components.js';
import {element} from './primitives.js';

export function formField(labelText, control, hint = '') {
  const wrap = element('label', 'field-label');
  wrap.append(element('span', '', labelText), control);
  if (hint) wrap.append(element('span', 'field-hint', hint));
  return wrap;
}

export function textInput(name, {placeholder = '', value = '', required = false, type = 'text', min, max} = {}) {
  const input = element('input', 'filter-input');
  input.name = name;
  input.type = type;
  input.placeholder = placeholder;
  input.value = value ?? '';
  input.required = required;
  input.autocomplete = 'off';
  if (min !== undefined) input.min = String(min);
  if (max !== undefined) input.max = String(max);
  return input;
}

export function selectControl(name, options, selectedValue = '') {
  const sel = element('select', 'filter-input');
  sel.name = name;
  for (const [val, label] of options) {
    const opt = Object.assign(element('option', '', label), {value: val});
    if (val === selectedValue) opt.selected = true;
    sel.append(opt);
  }
  return sel;
}

export function textareaControl(name, {placeholder = '', value = '', rows = 4} = {}) {
  const area = element('textarea', 'filter-input code-textarea');
  area.name = name;
  area.rows = rows;
  area.placeholder = placeholder;
  area.value = value ?? '';
  area.spellcheck = false;
  return area;
}

export function checkboxControl(name, labelText, checked = false) {
  const wrap = element('label', 'checkbox-field');
  const box = document.createElement('input');
  box.type = 'checkbox';
  box.name = name;
  box.checked = Boolean(checked);
  wrap.append(box, element('span', '', labelText));
  return {wrap, input: box};
}

export function secretSelectOptions(secrets = [], emptyLabel = 'Select a secret…') {
  const list = Array.isArray(secrets) ? secrets : [];
  const options = [['', emptyLabel]];
  for (const item of list) {
    const name = typeof item === 'string' ? item : item?.name;
    if (name) options.push([name, name]);
  }
  return options;
}

// Submit a controller-validated mutation through /v1/approvals, auto-executing if pre-authorized
// or showing passkey review details and polling until approved, rejected, or dismissed.
export async function submitProposal(ctx, {endpoint, payload, feedback, submitButton, successMessage, onSuccess}) {
  submitButton.disabled = true;
  feedback.hidden = false;
  feedback.className = 'proposal-feedback';
  feedback.replaceChildren(element('p', 'muted', 'Submitting request to controller…'));
  try {
    const approval = await ctx.api(endpoint, payload);
    if (!ctx.current()) return;
    if (approval.status === 'approved') {
      const result = await ctx.api('/api/approvals/' + encodeURIComponent(approval.id) + '/execute', {});
      if (!ctx.current()) return;
      feedback.className = 'proposal-feedback is-success';
      feedback.replaceChildren(element('p', '', successMessage));
      submitButton.disabled = false;
      onSuccess?.(result, feedback);
      ctx.onComplete?.();
      return;
    }
    showPendingApproval(ctx, approval, {feedback, submitButton, successMessage, onSuccess});
  } catch (error) {
    if (!ctx.current()) return;
    feedback.className = 'proposal-feedback is-error';
    feedback.replaceChildren(element('p', '', error.message || 'Request failed'));
    submitButton.disabled = false;
  }
}

export function showPendingApproval(ctx, approval, {feedback, submitButton, successMessage, onSuccess}) {
  feedback.className = 'proposal-feedback is-pending';
  feedback.replaceChildren();
  const title = element('div', 'proposal-pending-head');
  title.append(element('strong', '', 'Approval required'), element('span', 'hash-chip', 'Code ' + approval.code));
  const detail = element('p', 'muted', 'Approve this exact request with your passkey or trusted terminal to apply it. Waiting automatically…');
  feedback.append(title, detail);
  const controllerUrl = (ctx.connection?.()?.url || '').replace(/\/+$/, '');
  const actions = element('div', 'proposal-pending-actions');
  if (controllerUrl.startsWith('https://')) {
    const link = element('a', 'button button-primary', 'Approve with passkey ↗');
    link.href = controllerUrl + '/approve?request=' + encodeURIComponent(approval.id);
    link.target = '_blank';
    link.rel = 'noopener noreferrer';
    actions.append(link);
  }
  let cancelled = false;
  let activeTimer = null;
  const timers = ctx.timers;
  const stopPolling = () => {
    if (activeTimer !== null) {
      clearTimeout(activeTimer);
      timers?.delete(activeTimer);
      activeTimer = null;
    }
  };
  const dismissBtn = Button({
    label: 'Dismiss',
    onClick: () => {
      cancelled = true;
      stopPolling();
      feedback.hidden = true;
      submitButton.disabled = false;
      ctx.onSettled?.();
    },
  });
  actions.append(dismissBtn);
  feedback.append(actions);

  const poll = async () => {
    activeTimer = null;
    if (cancelled || !ctx.current()) return;
    try {
      const latest = await ctx.api('/api/approvals/' + encodeURIComponent(approval.id));
      if (cancelled || !ctx.current()) return;
      if (latest.status === 'approved') {
        const result = await ctx.api('/api/approvals/' + encodeURIComponent(approval.id) + '/execute', {});
        if (!ctx.current()) return;
        feedback.className = 'proposal-feedback is-success';
        feedback.replaceChildren(element('p', '', successMessage));
        submitButton.disabled = false;
        onSuccess?.(result, feedback);
        ctx.onComplete?.();
        return;
      }
      if (['rejected', 'expired', 'completed'].includes(latest.status)) {
        feedback.className = 'proposal-feedback is-error';
        feedback.replaceChildren(element('p', '', `Request ${latest.status}. Submit again if needed.`));
        submitButton.disabled = false;
        ctx.onSettled?.();
        return;
      }
    } catch {
      /* Keep polling until approved, rejected, or dismissed. */
    }
    const timer = setTimeout(() => {
      timers?.delete(timer);
      poll();
    }, 1500);
    activeTimer = timer;
    timers?.add(timer);
  };
  const timer = setTimeout(() => {
    timers?.delete(timer);
    poll();
  }, 1500);
  activeTimer = timer;
  timers?.add(timer);
}
