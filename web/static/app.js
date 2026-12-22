const $ = (id) => document.getElementById(id);
const composer = $('composer'), textBox = $('text'), fileInput = $('files');
const search = $('search'), kind = $('kind'), list = $('items');
const PAGE = 60;
let limit = PAGE;

// --- Small helpers

function el(tag, props = {}, ...children) {
  const node = Object.assign(document.createElement(tag), props);
  node.append(...children);
  return node;
}

let toastTimer;
function toast(message) {
  $('toast').textContent = message;
  $('toast').hidden = false;
  clearTimeout(toastTimer);
  toastTimer = setTimeout(() => { $('toast').hidden = true; }, 3500);
}

// Runs an action and shows what went wrong, if anything
async function attempt(action) {
  try {
    await action();
  } catch (err) {
    toast(err.message || String(err));
  }
}

async function api(path, options) {
  const res = await fetch(path, options);
  if (!res.ok) throw new Error((await res.text()).trim() || res.statusText);
  return res;
}

function formatSize(bytes) {
  const units = ['B', 'kB', 'MB', 'GB'];
  let i = 0;
  while (bytes >= 1000 && i < units.length - 1) { bytes /= 1000; i++; }
  return `${i && bytes < 10 ? bytes.toFixed(1) : Math.round(bytes)} ${units[i]}`;
}

const dateFormat = new Intl.DateTimeFormat(undefined, { dateStyle: 'medium', timeStyle: 'short' });

// --- Saving

// XMLHttpRequest because fetch has no upload progress
function upload(form) {
  const bar = $('progress');
  return new Promise((resolve, reject) => {
    const xhr = new XMLHttpRequest();
    xhr.upload.onprogress = (e) => {
      bar.hidden = false;
      bar.value = e.lengthComputable ? e.loaded / e.total : 0;
    };
    xhr.onload = () => (xhr.status === 201 ? resolve() : reject(new Error(xhr.responseText.trim() || 'Could not save')));
    xhr.onerror = () => reject(new Error('Could not reach Stash. Is Tailscale connected?'));
    xhr.onloadend = () => { bar.hidden = true; };
    xhr.open('POST', '/api/items');
    xhr.send(form);
  });
}

async function save({ text = '', files = [] }) {
  const form = new FormData();
  if (text.trim()) form.append('text', text);
  for (const file of files) form.append('file', file, file.name || 'file');
  if ([...form.keys()].length === 0) {
    toast('Nothing to save');
    return;
  }
  await upload(form);
  toast('Saved');
  await refresh();
}

composer.addEventListener('submit', (e) => {
  e.preventDefault();
  attempt(async () => {
    const text = textBox.value;
    await save({ text });
    // Keep anything typed while it was saving
    if (textBox.value === text) textBox.value = '';
  });
});
textBox.addEventListener('keydown', (e) => {
  if (e.key === 'Enter' && (e.ctrlKey || e.metaKey)) composer.requestSubmit();
});

$('choose').addEventListener('click', () => fileInput.click());
fileInput.addEventListener('change', () => {
  const files = [...fileInput.files];
  fileInput.value = '';
  if (files.length) attempt(() => save({ files }));
});

document.addEventListener('paste', (e) => {
  const data = e.clipboardData;
  const text = data.getData('text/plain');
  // Office apps add a picture of the copied text; the text is what's wanted
  const isRichText = text && data.types.includes('text/html');
  if (data.files.length && !isRichText) {
    e.preventDefault();
    const files = [...data.files];
    attempt(() => save({ files }));
  } else if (text && !e.target.closest?.('input, textarea')) {
    e.preventDefault();
    attempt(() => save({ text }));
  }
});

// For phones, which have no Ctrl+V
$('paste').addEventListener('click', () => attempt(async () => {
  if (!navigator.clipboard?.read) throw new Error('This browser has no paste button support; paste into the text box');
  let items;
  try {
    items = await navigator.clipboard.read();
  } catch {
    throw new Error('The browser did not allow reading the clipboard');
  }
  const files = [];
  let text = '';
  for (const item of items) {
    const image = item.types.find((t) => t.startsWith('image/'));
    if (item.types.includes('text/plain')) {
      text += await (await item.getType('text/plain')).text();
    } else if (image) {
      files.push(new File([await item.getType(image)], `pasted.${image.split('/')[1].split('+')[0]}`, { type: image }));
    }
  }
  await save({ text, files });
}));

let dragDepth = 0;
let ownDrag = false; // something from this page, which is already saved
const showDrop = (depth) => { dragDepth = depth; $('drop').hidden = ownDrag || depth <= 0; };
document.addEventListener('dragstart', () => { ownDrag = true; });
document.addEventListener('dragend', () => { ownDrag = false; });
document.addEventListener('dragenter', () => showDrop(dragDepth + 1));
document.addEventListener('dragleave', () => showDrop(dragDepth - 1));
document.addEventListener('dragover', (e) => e.preventDefault());
document.addEventListener('drop', (e) => {
  e.preventDefault();
  showDrop(0);
  if (ownDrag) return;
  const files = [...e.dataTransfer.files];
  const text = files.length ? '' : e.dataTransfer.getData('text/uri-list') || e.dataTransfer.getData('text/plain');
  attempt(() => save({ text, files }));
});

// --- Showing items

function linkify(text) {
  const parts = [];
  let end = 0;
  for (const m of text.matchAll(/https?:\/\/[^\s<>"]+[^\s<>".,;:!?)\]']/g)) {
    parts.push(text.slice(end, m.index), el('a', { href: m[0], target: '_blank', rel: 'noreferrer', textContent: m[0] }));
    end = m.index + m[0].length;
  }
  parts.push(text.slice(end));
  return parts;
}

function fileBody(item, src) {
  const name = el('div', { className: 'sub', textContent: `${item.filename} · ${formatSize(item.size)}` });
  if (item.kind === 'image') {
    const img = el('img', { src, alt: item.filename, loading: 'lazy' });
    // Formats this browser cannot show, like HEIC outside Safari
    img.addEventListener('error', () => img.remove());
    return [el('a', { href: src, target: '_blank' }, img), name];
  }
  if (item.mime.startsWith('video/')) return [el('video', { src, controls: true, preload: 'metadata' }), name];
  if (item.mime.startsWith('audio/')) return [el('audio', { src, controls: true, preload: 'none' }), name];
  return [el('a', { className: 'title', href: src, target: '_blank', textContent: item.filename }),
    el('div', { className: 'sub', textContent: `${item.mime} · ${formatSize(item.size)}` })];
}

function textBody(item) {
  const text = el('p', { className: 'text' }, ...linkify(item.text));
  const body = item.title ? [el('div', { className: 'title', textContent: item.title }), text] : [text];
  if (item.text.length > 1200 || item.text.split('\n').length > 12) {
    text.classList.add('clamped');
    const toggle = el('button', { type: 'button', textContent: 'Show all' });
    toggle.addEventListener('click', () => {
      toggle.textContent = text.classList.toggle('clamped') ? 'Show all' : 'Show less';
    });
    body.push(toggle);
  }
  return body;
}

function linkBody(item) {
  const props = { href: item.text, target: '_blank', rel: 'noreferrer' };
  const body = [el('a', { ...props, className: 'title', textContent: item.title || item.text })];
  if (item.title) body.push(el('div', { className: 'sub', textContent: item.text }));
  return body;
}

// Clipboards only take PNG, so other formats are converted
async function asPng(src) {
  const blob = await (await api(src)).blob();
  if (blob.type === 'image/png') return blob;
  const bitmap = await createImageBitmap(blob);
  const canvas = el('canvas', { width: bitmap.width, height: bitmap.height });
  canvas.getContext('2d').drawImage(bitmap, 0, 0);
  return new Promise((resolve, reject) => {
    canvas.toBlob((png) => (png ? resolve(png) : reject(new Error('Could not convert the picture'))), 'image/png');
  });
}

function render(item) {
  const src = `/files/${item.id}`;
  const hasFile = item.kind === 'image' || item.kind === 'file';
  const body = hasFile ? fileBody(item, src) : item.kind === 'link' ? linkBody(item) : textBody(item);

  const action = (label, run) => {
    const button = el('button', { type: 'button', textContent: label });
    button.addEventListener('click', () => attempt(run));
    return button;
  };
  const actions = el('div', { className: 'actions' },
    el('time', { className: 'sub', dateTime: new Date(item.created).toISOString(), textContent: dateFormat.format(item.created) }));
  if (item.kind !== 'file') {
    actions.append(action('Copy', async () => {
      // The picture is passed as a promise: Safari only allows clipboard
      // writes that start directly in the click
      if (hasFile) await navigator.clipboard.write([new ClipboardItem({ 'image/png': asPng(src) })]);
      else await navigator.clipboard.writeText(item.text);
      toast('Copied');
    }));
  }
  if (hasFile) actions.append(el('a', { href: `${src}?download`, textContent: 'Download' }));
  actions.append(
    action(item.pinned ? 'Unpin' : 'Pin', async () => {
      await api(`/api/items/${item.id}/pin`, { method: item.pinned ? 'DELETE' : 'PUT' });
      await refresh();
    }),
    action('Delete', async () => {
      if (!confirm('Delete this for all devices?')) return;
      await api(`/api/items/${item.id}`, { method: 'DELETE' });
      await refresh();
    }),
  );
  return el('li', { className: item.pinned ? 'item pinned' : 'item' }, ...body, actions);
}

// Unchanged items keep their element, so a refresh does not stop a playing
// video or fold up an opened text
let shown = new Map();
let latest = 0;
async function refresh() {
  const request = ++latest;
  const params = new URLSearchParams({ limit: limit + 1, q: search.value.trim(), kind: kind.value });
  const items = await (await api(`/api/items?${params}`)).json();
  if (request !== latest) return; // a newer refresh is on its way

  const next = new Map();
  items.slice(0, limit).forEach((item, i) => {
    const key = JSON.stringify(item);
    const node = shown.get(key) ?? render(item);
    next.set(key, node);
    if (list.children[i] !== node) list.insertBefore(node, list.children[i] ?? null);
  });
  while (list.children.length > next.size) list.lastChild.remove();
  shown = next;

  $('more').hidden = items.length <= limit;
  $('empty').hidden = items.length > 0;
  $('empty').textContent = search.value.trim() || kind.value ? 'Nothing matches.' : 'Nothing saved yet.';
}

let searchTimer;
search.addEventListener('input', () => {
  clearTimeout(searchTimer);
  searchTimer = setTimeout(() => { limit = PAGE; attempt(refresh); }, 200);
});
kind.addEventListener('change', () => { limit = PAGE; attempt(refresh); });
$('more').addEventListener('click', () => { limit += PAGE; attempt(refresh); });

// --- Live updates

// Only while visible: the gateway speaks HTTP/1.1, where browsers allow six
// connections per site, so streams from background tabs would block new ones
let stream;
function connect() {
  stream?.close();
  stream = undefined;
  if (document.hidden) return;
  stream = new EventSource('/api/events');
  stream.onopen = () => attempt(refresh); // also catches up after a reconnect
  stream.onmessage = () => attempt(refresh);
}
document.addEventListener('visibilitychange', connect);
connect();
attempt(refresh);
