'use strict';
const $ = (selector) => document.querySelector(selector);
const form = $('#site-form');
let api;
let catalog;
let sites = [];
let editingID = null;
let lastRender = '';
let polling = false;

function notice(message) {
  $('#notice').textContent = String(message);
  $('#notice').hidden = !message;
}

function options(select, values, value) {
  select.replaceChildren(...values.map((item) => {
    const option = document.createElement('option');
    option.value = item;
    option.textContent = item;
    return option;
  }));
  select.value = values.includes(value) ? value : values[0];
}

function databaseOptions(version) {
  options(form.elements.databaseVersion, catalog.databases[form.elements.database.value], version);
}

function sourceFields() {
  const kind = form.elements.sourceType.value;
  $('#source-field').hidden = kind === 'fresh';
  $('#browse').hidden = kind === 'github';
  form.elements.source.required = kind !== 'fresh' && !editingID;
  form.elements.source.readOnly = kind === 'zip' || kind === 'folder';
  form.elements.source.placeholder = kind === 'github' ? 'https://github.com/owner/repository' : 'Select a project';
}

function openForm(site = null) {
  form.reset();
  editingID = site ? site.id : null;
  const versions = site ? site.versions : catalog.defaults;
  options(form.elements.php, catalog.php, versions.php);
  form.elements.wordpress.value = versions.wordpress;
  form.elements.database.value = versions.database;
  databaseOptions(versions.databaseVersion);
  $('#name-label').hidden = !!site;
  $('#import-fields').hidden = !!site;
  $('#admin-fields').hidden = !!site;
  $('#version-note').hidden = !site;
  for (const name of ['name', 'adminUser', 'adminPassword', 'adminEmail']) form.elements[name].required = !site;
  $('#dialog-title').textContent = site ? `Versions: ${site.name}` : 'Create installation';
  $('#submit-site').textContent = site ? 'Apply and start' : 'Create and start';
  $('#form-error').hidden = true;
  sourceFields();
  $('#site-dialog').showModal();
}

function icon(paths) {
  const ns = 'http://www.w3.org/2000/svg';
  const svg = document.createElementNS(ns, 'svg');
  for (const [key, value] of Object.entries({viewBox: '0 0 24 24', fill: 'none', stroke: 'currentColor', 'stroke-width': '1.8', 'stroke-linecap': 'round', 'stroke-linejoin': 'round', 'aria-hidden': 'true', focusable: 'false'})) svg.setAttribute(key, value);
  for (const d of paths) { const path = document.createElementNS(ns, 'path'); path.setAttribute('d', d); svg.append(path); }
  return svg;
}

function button(text, action, id, disabled = false) {
  const node = document.createElement('button');
  const paths = {start: ['M8 5v14l11-7Z'], stop: ['M6 6h12v12H6Z'], open: ['M14 3h7v7M21 3l-9 9M10 3H5a2 2 0 0 0-2 2v14a2 2 0 0 0 2 2h14a2 2 0 0 0 2-2v-5'], versions: ['M4 7h16M4 12h16M4 17h16M8 5v4M15 10v4M10 15v4']};
  node.append(icon(paths[action]), document.createTextNode(text));
  node.dataset.action = action;
  node.dataset.id = id;
  node.disabled = disabled;
  return node;
}

function render() {
  const serialized = JSON.stringify(sites);
  if (serialized === lastRender) return;
  lastRender = serialized;
  $('#empty').hidden = sites.length !== 0;
  $('#sites').replaceChildren(...sites.map((site) => {
    const node = document.createElement('article');
    node.className = 'site';
    const top = document.createElement('div'); top.className = 'site-top';
    const name = document.createElement('h3'); name.textContent = site.name;
    const badge = document.createElement('span'); badge.className = `badge ${site.status}`; badge.textContent = site.status;
    const identity = document.createElement('div'); identity.className = 'site-identity';
    const mark = document.createElement('span'); mark.className = 'site-icon'; mark.append(icon(['M22 12a10 10 0 1 1-20 0 10 10 0 0 1 20 0Z','M2 12h20M12 2a15 15 0 0 1 0 20M12 2a15 15 0 0 0 0 20']));
    const details = document.createElement('div'); details.className = 'site-name';
    const address = document.createElement('span'); address.className = 'url'; address.textContent = `localhost:${site.port}`;
    details.append(name, address); identity.append(mark, details); top.append(identity, badge);
    const versions = document.createElement('div'); versions.className = 'versions';
    for (const value of [`PHP ${site.versions.php}`, `WordPress ${site.versions.wordpress}`, `${site.versions.database === 'mysql' ? 'MySQL' : 'MariaDB'} ${site.versions.databaseVersion}`]) {
      const chip = document.createElement('span'); chip.className = 'version-chip'; chip.textContent = value; versions.append(chip);
    }
    const message = document.createElement('p'); message.className = 'message'; message.textContent = site.message;
    const actions = document.createElement('div'); actions.className = 'site-actions';
    const busy = site.status === 'working' || site.status === 'stopping';
    actions.append(button('Start', 'start', site.id, busy || site.status === 'running'), button('Stop', 'stop', site.id, site.status === 'stopped' || site.status === 'stopping'), button('Open site', 'open', site.id, site.status !== 'running'), button('Versions', 'versions', site.id, busy || !site.initialized));
    node.append(top, versions, message, actions);
    return node;
  }));
}

async function refresh() {
  if (polling) return;
  polling = true;
  try {
    const state = await api.GetState();
    sites = state.sites;
    catalog = state.catalog;
    $('#new-site').disabled = !state.ready;
    $('#stop-all').disabled = !state.ready || sites.every((site) => site.status === 'stopped');
    $('#loading').hidden = state.ready;
    $('#runtime-banner').hidden = !state.runtimeError;
    $('#runtime-message').textContent = state.runtimeError;
    render();
  } catch (error) { notice(error); }
  finally { polling = false; }
}

$('#new-site').addEventListener('click', () => openForm());
$('#close-dialog').addEventListener('click', () => $('#site-dialog').close());
$('#cancel-dialog').addEventListener('click', () => $('#site-dialog').close());
form.elements.database.addEventListener('change', () => databaseOptions());
form.elements.sourceType.addEventListener('change', () => { form.elements.source.value = ''; sourceFields(); });
$('#browse').addEventListener('click', async () => {
  try { const path = await api.ChooseSource(form.elements.sourceType.value); if (path) form.elements.source.value = path; }
  catch (error) { $('#form-error').textContent = String(error); $('#form-error').hidden = false; }
});
$('#retry-runtime').addEventListener('click', async (event) => {
  event.target.disabled = true;
  try { await api.CheckRuntime(); await refresh(); } catch (error) { notice(error); }
  finally { event.target.disabled = false; }
});
$('#stop-all').addEventListener('click', async () => {
  try { await api.StopAll(); notice(''); } catch (error) { notice(error); }
  await refresh();
});
$('#sites').addEventListener('click', async (event) => {
  const target = event.target.closest('button[data-action]');
  if (!target) return;
  const id = target.dataset.id;
  if (target.dataset.action === 'versions') { openForm(sites.find((site) => site.id === id)); return; }
  target.disabled = true;
  try {
    const methods = { start: 'Start', stop: 'Stop', open: 'OpenSite' };
    await api[methods[target.dataset.action]](id);
    notice('');
  } catch (error) { notice(error); target.disabled = false; }
  finally { if (target.dataset.action === 'open') target.disabled = false; }
  await refresh();
});
form.addEventListener('submit', async (event) => {
  event.preventDefault();
  $('#submit-site').disabled = true;
  const data = Object.fromEntries(new FormData(form));
  const versions = { php: data.php, wordpress: data.wordpress.trim(), database: data.database, databaseVersion: data.databaseVersion };
  try {
    if (editingID) await api.ChangeVersions(editingID, versions);
    else await api.Create({ name: data.name.trim(), sourceType: data.sourceType, source: data.source.trim(), versions, adminUser: data.adminUser.trim(), adminPassword: data.adminPassword, adminEmail: data.adminEmail.trim() });
    $('#site-dialog').close();
    notice('');
    await refresh();
  } catch (error) { $('#form-error').textContent = String(error); $('#form-error').hidden = false; }
  finally { $('#submit-site').disabled = false; }
});

async function connect() {
  api = window.go && window.go.main && window.go.main.App;
  if (!api) { setTimeout(connect, 100); return; }
  await refresh();
  setInterval(refresh, 1000);
}
connect();
