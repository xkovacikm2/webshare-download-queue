import { LitElement, html, nothing } from 'lit';
import { property, state } from 'lit/decorators.js';
import { repeat } from 'lit/directives/repeat.js';
import { errorMessage, type Destination, type Id } from './api';

type Fields = Pick<Destination, 'name' | 'path'>;
export type PathCommand =
  | { method: 'POST'; data: Fields }
  | { method: 'PATCH'; id: Id; data: Fields }
  | { method: 'DELETE'; id: Id };

class PathsDialog extends LitElement {
  @property({ attribute: false }) paths: Destination[] = [];
  @property({ attribute: false }) loadError = '';
  @property({ attribute: false }) runCommand!: (command: PathCommand) => Promise<void>;
  @property({ attribute: false }) retry!: () => void;
  @property({ attribute: false }) dismiss!: () => void;
  @state() private editing: Id | null = null;
  @state() private nameValue = '';
  @state() private directory = '';
  @state() private busy = false;
  @state() private message = '';

  protected override createRenderRoot() { return this; }

  protected override firstUpdated() { this.querySelector('dialog')?.showModal(); }

  private edit(path?: Destination) {
    this.editing = path?.id ?? null;
    this.nameValue = path?.name ?? '';
    this.directory = path?.path ?? '';
    this.message = '';
    this.querySelector('input')?.focus();
  }

  private async submitCommand(command: PathCommand) {
    if (this.busy) return;
    this.busy = true;
    this.message = '';
    try {
      await this.runCommand(command);
      if (command.method !== 'DELETE' || this.editing === command.id) this.edit();
    } catch (error) {
      this.message = errorMessage(error);
    } finally {
      this.busy = false;
    }
  }

  private save(event: SubmitEvent) {
    event.preventDefault();
    const data = { name: this.nameValue.trim(), path: this.directory.trim() };
    if (!data.name || !data.path) {
      this.message = 'Enter a path name and a remote directory.';
      return;
    }
    return this.submitCommand(this.editing === null ? { method: 'POST', data } : { method: 'PATCH', id: this.editing, data });
  }

  protected override render() {
    const disabled = this.busy || Boolean(this.loadError);
    return html`
      <dialog aria-labelledby="dialog-title" @close=${() => this.dismiss()}>
        <div class="dialog-heading">
          <h2 id="dialog-title">Download paths</h2>
          <button type="button" class="quiet" @click=${() => this.querySelector('dialog')?.close()}>Close</button>
        </div>
        <p>Save a remote directory to use as an SFTP destination.</p>
        ${this.loadError ? html`<div class="notice" role="alert">${this.loadError}
          <button @click=${this.retry}>Retry paths</button></div>` : nothing}
        ${this.message ? html`<p class="notice" role="alert">${this.message}</p>` : nothing}
        ${this.paths.length ? html`<ul class="path-list">${repeat(this.paths, p => p.id, p => html`
          <li>
            <div><strong>${p.name}</strong><code>${p.path}</code></div>
            <div class="actions">
              <button ?disabled=${disabled} aria-label=${`Edit ${p.name}`} @click=${() => this.edit(p)}>Edit</button>
              <button class="quiet" ?disabled=${disabled} aria-label=${`Delete ${p.name}`}
                @click=${() => this.submitCommand({ method: 'DELETE', id: p.id })}>Delete</button>
            </div>
          </li>`)}
        </ul>` : html`<p class="empty">No saved paths.</p>`}
        <form aria-label="Path details" @submit=${this.save}>
          <h3>${this.editing === null ? 'New path' : 'Edit path'}</h3>
          <label for="path-name">Path name</label>
          <input id="path-name" required .value=${this.nameValue} ?disabled=${disabled} placeholder="Movies"
            @input=${(e: Event) => { this.nameValue = (e.currentTarget as HTMLInputElement).value; }}>
          <label for="remote-directory">Remote directory</label>
          <input id="remote-directory" required .value=${this.directory} ?disabled=${disabled} placeholder="/media/movies"
            @input=${(e: Event) => { this.directory = (e.currentTarget as HTMLInputElement).value; }}>
          <div class="actions">
            <button type="submit" class="primary" ?disabled=${disabled}>${this.editing === null ? 'Add path' : 'Save changes'}</button>
            ${this.editing === null ? nothing :
              html`<button type="button" ?disabled=${this.busy} @click=${() => this.edit()}>Cancel edit</button>`}
          </div>
        </form>
      </dialog>`;
  }
}

customElements.define('paths-dialog', PathsDialog);
