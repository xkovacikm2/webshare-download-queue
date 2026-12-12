import { html, nothing } from 'lit';
import { repeat } from 'lit/directives/repeat.js';
import type { Destination, Download } from './api';

type Status = Download['status'];
export type QueueAction = 'cancel' | 'remove' | 'requeue';
type OnAction = (item: Download, action: QueueAction) => void;

const groups: { title: string; id: string; statuses: Status[]; empty: string }[] = [
  { title: 'Downloading/Uploading', id: 'active', statuses: ['downloading', 'uploading'], empty: 'No transfers in progress.' },
  { title: 'Queue', id: 'queue', statuses: ['queued', 'downloaded'], empty: 'No files waiting.' },
  { title: 'Failed', id: 'failed', statuses: ['failed'], empty: 'No failed transfers.' },
  { title: 'Completed', id: 'completed', statuses: ['completed'], empty: 'No files delivered yet.' },
];

const labels: Record<Status, string> = {
  downloading: 'Downloading', uploading: 'Uploading', queued: 'Queued', downloaded: 'Awaiting upload',
  failed: 'Failed', completed: 'Completed',
};
const units = ['B', 'KiB', 'MiB', 'GiB', 'TiB', 'PiB'];
const number = new Intl.NumberFormat('en', { maximumFractionDigits: 1 });

function bytes(value: number): string {
  if (!Number.isFinite(value) || value < 0) return '—';
  const unit = Math.min(units.length - 1, Math.floor(Math.log2(Math.max(1, value)) / 10));
  return `${number.format(value / (1024 ** unit))} ${units[unit]}`;
}

function remaining(seconds: number | null): string {
  if (seconds === null || !Number.isFinite(seconds) || seconds < 0) return '—';
  const s = Math.ceil(seconds);
  if (s >= 3600) return `${Math.floor(s / 3600)}h ${Math.floor(s % 3600 / 60)}m`;
  return s >= 60 ? `${Math.floor(s / 60)}m ${s % 60}s` : `${s}s`;
}

function transfer(item: Download, name: string) {
  const percent = item.sizeBytes > 0 ? Math.max(0, Math.min(100, Math.floor(item.bytesDone * 100 / item.sizeBytes))) : null;
  return html`
    <div class="transfer">
      ${percent === null ? html`<progress aria-label=${`${name} progress`}></progress>` :
        html`<progress aria-label=${`${name} progress`} max="100" .value=${percent}></progress>`}
      <div class="metrics">
        <strong>${percent === null ? '—' : `${percent}%`}</strong>
        <span>${bytes(item.bytesDone)} / ${bytes(item.sizeBytes)}</span>
        <span>${bytes(item.speed)}/s</span><span>ETA ${remaining(item.eta)}</span>
      </div>
    </div>`;
}

function downloadCard(item: Download, destination: string | undefined, busy: boolean, onAction: OnAction) {
  const name = item.name || item.ident;
  const active = item.status === 'downloading' || item.status === 'uploading';
  const failed = item.status === 'failed';
  const finished = item.status === 'completed';
  return html`
    <article class="download-card" aria-label=${name}>
      <div class="card-heading">
        <h3>${name}</h3><span class="badge ${item.status}">${labels[item.status]}</span>
      </div>
      <div class="details">
        ${destination ? html`<span>${destination}</span>` : nothing}
        ${!active ? html`<span>${bytes(item.sizeBytes)}</span>` : nothing}
        ${!finished && item.round > 0 ? html`<span>Round ${item.round}</span>` : nothing}
        ${!finished && item.attempt > 1 ? html`<span>Retry ${item.attempt - 1}/5</span>` : nothing}
      </div>
      ${active ? transfer(item, name) : nothing}
      ${finished && item.destPath ? html`<p class="dest-path">${item.destPath}</p>` : nothing}
      ${failed || (active && item.error) ? html`<p class="failure">
        ${item.failedStage ? html`<strong>${item.failedStage === 'upload' ? 'Upload' : 'Download'} error:</strong>` : nothing}
        <span>${item.error || 'Transfer failed.'}</span>
      </p>` : nothing}
      <div class="actions">
        ${failed ? html`<button ?disabled=${busy} @click=${() => onAction(item, 'requeue')}>Requeue</button>` : nothing}
        <button class="quiet" ?disabled=${busy} @click=${() => onAction(item, failed || finished ? 'remove' : 'cancel')}>
          ${failed || finished ? 'Remove' : 'Cancel'}
        </button>
      </div>
    </article>`;
}

export function downloadSections(downloads: Download[], paths: Destination[], busy: boolean, onAction: OnAction, onClearCompleted: () => void) {
  const names = new Map(paths.map(p => [p.id, p.name]));
  return groups.map(group => {
    const items = downloads.filter(d => group.statuses.includes(d.status));
    return html`
      <section class="queue-section" aria-labelledby=${`title-${group.id}`}>
        <header class="section-heading">
          <h2 id=${`title-${group.id}`}>${group.title}</h2><span class="count">${items.length}</span>
          ${group.id === 'completed' ? html`
            <button class="quiet" ?disabled=${busy || !items.length} @click=${onClearCompleted}>Clear all</button>` : nothing}
        </header>
        ${items.length ? html`<div class="card-list">${repeat(items, d => d.id,
          d => downloadCard(d, d.pathId === null ? undefined : names.get(d.pathId), busy, onAction))}</div>` :
          html`<p class="empty">${group.empty}</p>`}
      </section>`;
  });
}
