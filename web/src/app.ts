import { LitElement, html, nothing } from 'lit';
import { state } from 'lit/decorators.js';
import { change, errorMessage, HttpError, read, type Destination, type Download } from './api';
import { downloadSections, type QueueAction } from './downloads';
import './paths-dialog';
import type { PathCommand } from './paths-dialog';

const storageKey = 'webshare-queue.destination';

function rememberedPath() {
  try { return localStorage.getItem(storageKey) ?? ''; } catch { return ''; }
}

class QueueApp extends LitElement {
  @state() private page: 'checking' | 'login' | 'queue' = 'checking';
  @state() private paths: Destination[] | null = null;
  @state() private downloads: Download[] | null = null;
  @state() private selected = '';
  @state() private draft = '';
  @state() private dialog = false;
  @state() private busy = false;
  @state() private message = '';
  @state() private pathsError = '';
  @state() private downloadsError = '';

  private lifetime = new AbortController();
  private pathsRequest?: AbortController;
  private downloadsRequest: AbortController | undefined;
  private timer?: number;

  protected override createRenderRoot() { return this; }

  override connectedCallback() {
    super.connectedCallback();
    void this.checkSession();
  }

  override disconnectedCallback() {
    super.disconnectedCallback();
    this.stopRequests();
  }

  private stopRequests() {
    window.clearInterval(this.timer);
    this.lifetime.abort();
    this.pathsRequest?.abort();
    this.downloadsRequest?.abort();
    this.downloadsRequest = undefined;
  }

  private reset() {
    this.stopRequests();
    this.lifetime = new AbortController();
    this.dialog = this.busy = false;
    this.paths = this.downloads = null;
    this.message = this.pathsError = this.downloadsError = this.draft = '';
    this.selected = rememberedPath();
  }

  private async checkSession() {
    this.reset();
    this.page = 'checking';
    const { signal } = this.lifetime;
    try {
      const session = await read<{ authenticated: boolean }>('/session', signal);
      if (signal.aborted) return;
      if (session.authenticated) this.showQueue();
      else this.page = 'login';
    } catch (error) {
      if (signal.aborted) return;
      if (error instanceof HttpError && error.status === 401) this.page = 'login';
      else this.message = errorMessage(error);
    }
  }

  private showQueue() {
    this.page = 'queue';
    this.message = '';
    void this.loadPaths();
    void this.loadDownloads();
    this.timer = window.setInterval(() => { void this.loadDownloads(); }, 1000);
  }

  private showLogin(message = '') {
    this.reset();
    this.page = 'login';
    this.message = message;
  }

  private expired(error: unknown) {
    if (this.page !== 'queue' || !(error instanceof HttpError) || error.status !== 401) return false;
    this.showLogin('Your session expired. Sign in again.');
    return true;
  }

  private choosePath(id: string) {
    this.selected = id;
    try {
      if (id) localStorage.setItem(storageKey, id);
      else localStorage.removeItem(storageKey);
    } catch { /* The selection still works when browser storage is unavailable. */ }
  }

  private async loadPaths() {
    this.pathsRequest?.abort();
    this.pathsRequest = new AbortController();
    const { signal } = this.pathsRequest;
    try {
      const paths = await read<Destination[]>('/paths', signal);
      if (signal.aborted) return;
      this.paths = paths;
      this.pathsError = '';
      if (!paths.some(p => String(p.id) === this.selected)) {
        this.choosePath(paths[0] ? String(paths[0].id) : '');
      }
    } catch (error) {
      if (!signal.aborted && !this.expired(error)) this.pathsError = errorMessage(error);
    }
  }

  private async loadDownloads(afterChange = false) {
    if (this.downloadsRequest && !afterChange) return;
    // A snapshot taken before a successful mutation must not replace its result.
    this.downloadsRequest?.abort();
    const request = new AbortController();
    this.downloadsRequest = request;
    const { signal } = request;
    try {
      const downloads = await read<Download[]>('/downloads', signal);
      if (signal.aborted) return;
      this.downloads = downloads;
      this.downloadsError = '';
    } catch (error) {
      if (!signal.aborted && !this.expired(error)) this.downloadsError = errorMessage(error);
    } finally {
      if (this.downloadsRequest === request) this.downloadsRequest = undefined;
    }
  }

  private async perform(action: (signal: AbortSignal) => Promise<void>) {
    if (this.busy) return;
    const { signal } = this.lifetime;
    this.busy = true;
    this.message = '';
    try {
      await action(signal);
    } catch (error) {
      if (!signal.aborted && !this.expired(error)) this.message = errorMessage(error);
    } finally {
      if (!signal.aborted) this.busy = false;
    }
  }

  private login(event: SubmitEvent) {
    event.preventDefault();
    const data = new FormData(event.currentTarget as HTMLFormElement);
    return this.perform(async signal => {
      await change('/session', 'POST', signal, { password: data.get('password'), remember: data.has('remember') });
      if (!signal.aborted) this.showQueue();
    });
  }

  private logout() {
    return this.perform(async signal => {
      await change('/session', 'DELETE', signal);
      if (!signal.aborted) this.showLogin();
    });
  }

  private addDownload(event: SubmitEvent) {
    event.preventDefault();
    const destination = this.paths?.find(p => String(p.id) === this.selected);
    const url = this.draft.trim();
    if (!destination || !url) return;
    return this.perform(async signal => {
      await change('/downloads', 'POST', signal, { url, pathId: destination.id });
      if (signal.aborted) return;
      this.draft = '';
      await this.loadDownloads(true);
    });
  }

  private changeDownloads(path: string, method: 'POST' | 'DELETE') {
    return this.perform(async signal => {
      await change(path, method, signal);
      if (!signal.aborted) await this.loadDownloads(true);
    });
  }

  private updateDownload(item: Download, action: QueueAction) {
    const path = `/downloads/${encodeURIComponent(item.id)}`;
    return action === 'requeue' ? this.changeDownloads(`${path}/requeue`, 'POST') : this.changeDownloads(path, 'DELETE');
  }

  private async updatePath(command: PathCommand) {
    const { signal } = this.lifetime;
    try {
      await change('id' in command ? `/paths/${encodeURIComponent(command.id)}` : '/paths',
        command.method, signal, 'data' in command ? command.data : undefined);
      if (!signal.aborted) await this.loadPaths();
    } catch (error) {
      if (!signal.aborted && !this.expired(error)) throw error;
    }
  }

  private alert() {
    return this.message ? html`<p class="notice" role="alert">${this.message}</p>` : nothing;
  }

  private loginView() {
    return html`
      <main class="auth-panel panel">
        <span class="eyebrow">Private queue</span><h2>Sign in</h2>
        <p>Enter your app password to manage transfers.</p>
        ${this.alert()}
        <form aria-label="Sign in" @submit=${this.login}>
          <label for="password">Password</label>
          <input id="password" name="password" type="password" autocomplete="current-password" required>
          <label class="checkbox"><input type="checkbox" name="remember"> Remember this browser</label>
          <button class="primary" type="submit" ?disabled=${this.busy}>Sign in</button>
        </form>
      </main>`;
  }

  private addView() {
    const paths = this.paths ?? [];
    return html`
      <section class="panel composer" aria-labelledby="add-title">
        <div class="section-heading">
          <h2 id="add-title">Add a download</h2>
          <button id="manage-paths" ?disabled=${this.busy} @click=${() => { this.dialog = true; }}>Download paths</button>
        </div>
        ${this.pathsError ? html`<div role="alert" class="notice">Could not load destinations: ${this.pathsError}
          <button @click=${this.loadPaths}>Retry paths</button></div>` : nothing}
        <form aria-labelledby="add-title" @submit=${this.addDownload}>
          <div>
            <label for="source-url">Download URL</label>
            <input id="source-url" type="url" required placeholder="Paste a file URL" spellcheck="false"
              autocomplete="off" ?disabled=${this.busy} .value=${this.draft}
              @input=${(e: Event) => { this.draft = (e.currentTarget as HTMLInputElement).value; }}>
          </div>
          <div>
            <label for="destination">Destination path</label>
            <select id="destination" ?disabled=${!paths.length || !!this.pathsError || this.busy}
              @change=${(e: Event) => this.choosePath((e.currentTarget as HTMLSelectElement).value)}>
              ${paths.length ? paths.map(p => html`
                <option value=${String(p.id)} .selected=${String(p.id) === this.selected}>${p.name}</option>`) :
                html`<option value="">${this.pathsError ? 'Destinations unavailable' :
                  this.paths === null ? 'Loading destinations…' : 'Create a download path first'}</option>`}
            </select>
          </div>
          <button class="primary" type="submit" ?disabled=${!paths.length || !!this.pathsError || this.busy}>Add to queue</button>
        </form>
        ${this.paths?.length === 0 ? html`<p>Open <strong>Download paths</strong> to add your first destination.</p>` : nothing}
      </section>`;
  }

  private queueView() {
    return html`
      <main>
        ${this.alert()}${this.addView()}
        <div class="section-heading feed-heading"><h2>Transfers</h2><small>Updates every second</small></div>
        ${this.downloadsError ? html`<p class="notice" role="alert">
          Could not refresh transfers: ${this.downloadsError}. Retrying automatically.
        </p>` : nothing}
        ${this.downloads === null
          ? this.downloadsError ? nothing : html`<p role="status">Loading transfers…</p>`
          : downloadSections(this.downloads, this.paths ?? [], this.busy, (item, action) => this.updateDownload(item, action),
            () => this.changeDownloads('/downloads/completed', 'DELETE'))}
      </main>
      ${this.dialog ? html`<paths-dialog .paths=${this.paths ?? []} .loadError=${this.pathsError}
        .retry=${() => this.loadPaths()} .runCommand=${(cmd: PathCommand) => this.updatePath(cmd)}
        .dismiss=${() => {
          this.dialog = false;
          this.querySelector<HTMLButtonElement>('#manage-paths')?.focus();
        }}></paths-dialog>` : nothing}`;
  }

  protected override render() {
    return html`
      <header class="masthead">
        <div class="brand"><img src="/icon.svg" width="44" height="44" alt="">
          <div><span class="eyebrow">Transfer console</span><h1>Webshare download queue</h1></div>
        </div>
        ${this.page === 'queue' ? html`<button ?disabled=${this.busy} @click=${this.logout}>Sign out</button>` : nothing}
      </header>
      ${this.page === 'queue' ? this.queueView() : this.page === 'login' ? this.loginView() : html`
        <main class="auth-panel panel">
          ${this.message ? html`${this.alert()}<button @click=${this.checkSession}>Retry</button>` :
            html`<p role="status">Checking session…</p>`}
        </main>`}`;
  }
}

customElements.define('queue-app', QueueApp);
