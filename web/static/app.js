// The list, filters, tags and buttons are htmx, in web/templates. This file is
// what htmx cannot do: the clipboard, dropped files and live updates.

const $ = (id) => document.getElementById(id);
const composer = $('composer');

const reload = () => htmx.trigger(document.body, 'stash-changed');

const UNREACHABLE = 'Could not reach Stash. Is Tailscale connected?';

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

// --- htmx

// What the server's version of the list must not undo: folded out parts,
// hidden broken pictures, the cards' places, and whatever is being typed
Idiomorph.defaults.ignoreActiveValue = true;
Idiomorph.defaults.callbacks.beforeAttributeUpdated = (name, node) => !(
  (name === 'open' && node.matches('details')) || (name === 'class' && node.matches('img.broken'))
  || (name === 'style' && node.matches('.item'))
);

document.addEventListener('htmx:responseError', (e) => toast(e.detail.xhr.responseText.trim() || 'Something went wrong'));
document.addEventListener('htmx:sendError', () => toast(UNREACHABLE));

document.addEventListener('htmx:afterRequest', (e) => {
  const form = e.detail.elt;
  if (!e.detail.successful || !form.matches('#composer, .add-tag form')) return;
  form.reset();
  if (form === composer) toast('Saved');
  else form.closest('details').open = false;
});

$('text').addEventListener('keydown', (e) => {
  if (e.key === 'Enter' && (e.ctrlKey || e.metaKey)) composer.requestSubmit();
});

// --- Saving pasted, dropped and chosen things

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
    xhr.onerror = () => reject(new Error(UNREACHABLE));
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
  const tags = $('tags').value;
  form.append('tags', tags);
  await upload(form);
  if ($('tags').value === tags) $('tags').value = '';
  toast('Saved');
  reload();
}

$('choose').addEventListener('click', () => $('files').click());
$('files').addEventListener('change', () => {
  const files = [...$('files').files];
  $('files').value = '';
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

// --- Layout

// Grid rows are 1px, so cards of different heights fit closely together, still
// in reading order
const GAP = 16;
const sizes = new ResizeObserver((entries) => {
  for (const { target } of entries) {
    target.style.gridRowEnd = `span ${Math.ceil(target.getBoundingClientRect().height) + GAP}`;
  }
});
function pack() {
  sizes.disconnect(); // also lets go of removed cards
  for (const item of document.querySelectorAll('.item')) sizes.observe(item);
}
$('list').classList.add('packed');
new MutationObserver(pack).observe($('list'), { childList: true, subtree: true });
pack();

// --- Copying

// Clipboards only take PNG, so other formats are converted
async function asPng(src) {
  const blob = await (await api(src)).blob();
  if (blob.type === 'image/png') return blob;
  const bitmap = await createImageBitmap(blob);
  const canvas = Object.assign(document.createElement('canvas'), { width: bitmap.width, height: bitmap.height });
  canvas.getContext('2d').drawImage(bitmap, 0, 0);
  return new Promise((resolve, reject) => {
    canvas.toBlob((png) => (png ? resolve(png) : reject(new Error('Could not convert the picture'))), 'image/png');
  });
}

document.addEventListener('click', (e) => {
  const button = e.target.closest('[data-copy], [data-copy-image]');
  if (!button) return;
  attempt(async () => {
    const { copy, copyImage } = button.dataset;
    // The picture is passed as a promise: Safari only allows clipboard writes
    // that start directly in the click
    if (copyImage) await navigator.clipboard.write([new ClipboardItem({ 'image/png': asPng(copyImage) })]);
    else await navigator.clipboard.writeText(copy);
    toast('Copied');
  });
});

// Pictures this browser cannot show, like HEIC outside Safari. Error events
// do not bubble, hence the capture.
document.addEventListener('error', (e) => {
  if (e.target.matches?.('.item img')) e.target.classList.add('broken');
}, true);

// --- Live updates

// Only while visible: the gateway speaks HTTP/1.1, where browsers allow six
// connections per site, so streams from background tabs would block new ones
let stream;
function connect() {
  stream?.close();
  stream = undefined;
  if (document.hidden) return;
  stream = new EventSource('/api/events');
  stream.onopen = reload; // catches up on what was missed
  stream.onmessage = reload;
}
document.addEventListener('visibilitychange', connect);
connect();
