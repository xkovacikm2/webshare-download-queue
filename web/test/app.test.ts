import { fireEvent, screen, waitFor, within } from '@testing-library/dom';
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import '../src/app';

const movies = { id: 21, name: 'Movies', path: '/media/movies' };
const shows = { id: 75, name: 'Shows', path: '/media/shows' };
const url = 'https://hellspy.to/video/84864e299028473a/2461091';

function item(id: number, status: string, name: string) {
  return {
    id, status, name, ident: `demo${id}`, sourceUrl: url, pathId: movies.id,
    sizeBytes: 4194304, bytesDone: 1048576, speed: 524288, eta: 65 as number | null,
    round: 1, attempt: 3, error: '', failedStage: '', destPath: '',
  };
}

const json = (body: unknown, status = 200) =>
  new Response(JSON.stringify(body), { status, headers: { 'Content-Type': 'application/json' } });

type RequestRecord = { method: string; path: string; body: Record<string, unknown> | null };
let authenticated: boolean;
let paths: typeof movies[];
let downloads: ReturnType<typeof item>[];
let requests: RequestRecord[];
let intercept: (req: RequestRecord) => Response | Promise<Response> | undefined;

function mount() {
  document.body.replaceChildren(document.createElement('queue-app'));
}

function enter(field: HTMLElement, value: string) {
  fireEvent.input(field, { target: { value } });
}

const button = (name: string) => screen.getByRole('button', { name });
const section = (name: string) => within(screen.getByRole('region', { name }));
const card = (name: string) => within(screen.getByRole('article', { name }));
const calls = (method: string, path: string) => requests.filter(r => r.method === method && r.path === path);

async function clickAction(file: string, name: string) {
  const action = card(file).getByRole('button', { name });
  await waitFor(() => expect(action).toHaveProperty('disabled', false));
  fireEvent.click(action);
}

beforeEach(() => {
  authenticated = true;
  paths = [{ ...movies }, { ...shows }];
  downloads = [];
  requests = [];
  intercept = () => undefined;
  localStorage.clear();
  vi.stubGlobal('fetch', vi.fn(async (input: string, init?: RequestInit) => {
    const req = {
      method: init?.method ?? 'GET',
      path: input,
      body: typeof init?.body === 'string' ? JSON.parse(init.body) as Record<string, unknown> : null,
    };
    requests.push(req);
    const result = intercept(req);
    if (result !== undefined) return result;
    if (req.path === '/api/session' && req.method === 'POST') {
      authenticated = true;
      return json({ authenticated: true });
    }
    if (!authenticated) return json({ error: 'Sign in required' }, 401);
    if (req.path === '/api/session') {
      if (req.method === 'DELETE') {
        authenticated = false;
        return new Response(null, { status: 204 });
      }
      return json({ authenticated: true });
    }
    if (req.method === 'GET' && req.path === '/api/paths') return json(paths);
    if (req.method === 'GET' && req.path === '/api/downloads') return json(downloads);
    throw new Error(`Unexpected ${req.method} ${req.path}`);
  }));
});

afterEach(() => {
  document.body.replaceChildren();
  vi.useRealTimers();
  vi.unstubAllGlobals();
});

describe('session', () => {
  it('retries an unavailable session check and does not fetch private data before login', async () => {
    authenticated = false;
    intercept = () => json({ error: 'Service unavailable' }, 503);
    mount();
    expect(await screen.findByRole('alert')).toHaveProperty('textContent', expect.stringContaining('Service unavailable'));
    intercept = () => undefined;
    fireEvent.click(button('Retry'));
    expect(await screen.findByLabelText('Password')).toBeDefined();
    expect(requests.map(r => r.path)).toEqual(['/api/session', '/api/session']);
  });

  it('reports an invalid password, logs in with remember enabled, and signs out', async () => {
    authenticated = false;
    paths = [];
    intercept = r => r.body?.password === 'bad' ? json({ error: 'Invalid password' }, 401) : undefined;
    mount();
    const password = await screen.findByLabelText('Password');
    enter(password, 'bad');
    fireEvent.click(button('Sign in'));
    expect((await screen.findByRole('alert')).textContent).toContain('Invalid password');
    enter(password, 'correct');
    fireEvent.click(screen.getByLabelText('Remember this browser'));
    fireEvent.click(button('Sign in'));
    await screen.findByRole('option', { name: 'Create a download path first' });
    expect(calls('POST', '/api/session').map(r => r.body)).toEqual([
      { password: 'bad', remember: false }, { password: 'correct', remember: true },
    ]);
    expect(button('Add to queue')).toHaveProperty('disabled', true);
    fireEvent.click(button('Sign out'));
    expect(await screen.findByLabelText('Password')).toHaveProperty('value', '');
    expect(screen.queryByRole('region', { name: 'Queue' })).toBeNull();
    expect(calls('DELETE', '/api/session')).toHaveLength(1);
  });
});

describe('destinations and submissions', () => {
  it('remembers a chosen path after remount and preserves the URL after a failed submission', async () => {
    mount();
    await screen.findByRole('option', { name: 'Shows' });
    fireEvent.change(screen.getByLabelText('Destination path'), { target: { value: String(shows.id) } });
    mount();
    await screen.findByRole('option', { name: 'Shows' });
    expect(screen.getByLabelText('Destination path')).toHaveProperty('value', String(shows.id));
    intercept = r => r.method === 'POST' ? json({ error: 'File unavailable' }, 422) : undefined;
    enter(screen.getByLabelText('Download URL'), url);
    fireEvent.click(button('Add to queue'));
    expect((await screen.findByRole('alert')).textContent).toContain('File unavailable');
    expect(screen.getByLabelText('Download URL')).toHaveProperty('value', url);
    intercept = r => {
      if (r.method !== 'POST') return;
      downloads = [item(1, 'queued', 'example.mkv')];
      return new Response(null, { status: 201 });
    };
    fireEvent.click(button('Add to queue'));
    await screen.findByRole('article', { name: 'example.mkv' });
    expect(calls('POST', '/api/downloads').at(-1)?.body).toEqual({ url, pathId: shows.id });
    expect(screen.getByLabelText('Download URL')).toHaveProperty('value', '');
    expect(screen.queryByRole('alert')).toBeNull();
  });

  it('adds, edits and deletes paths, showing an in-use error without losing the selection', async () => {
    paths = [];
    mount();
    await screen.findByRole('option', { name: 'Create a download path first' });
    fireEvent.click(button('Download paths'));
    const dialog = within(await screen.findByRole('dialog', { name: 'Download paths' }));
    enter(dialog.getByLabelText('Path name'), 'Movies');
    enter(dialog.getByLabelText('Remote directory'), '/media/movies');
    intercept = r => {
      if (r.method === 'POST') { paths = [{ ...movies }]; return new Response(null, { status: 201 }); }
    };
    fireEvent.click(dialog.getByRole('button', { name: 'Add path' }));
    await dialog.findByText('Movies');
    expect(calls('POST', '/api/paths')[0]?.body).toEqual({ name: 'Movies', path: '/media/movies' });
    fireEvent.click(dialog.getByRole('button', { name: 'Edit Movies' }));
    await waitFor(() => expect(dialog.getByLabelText('Remote directory')).toHaveProperty('value', movies.path));
    enter(dialog.getByLabelText('Path name'), 'Cinema');
    intercept = r => {
      if (r.method === 'PATCH') { paths = [{ ...movies, name: 'Cinema' }]; return new Response(null, { status: 204 }); }
    };
    fireEvent.click(dialog.getByRole('button', { name: 'Save changes' }));
    await dialog.findByText('Cinema');
    expect(calls('PATCH', '/api/paths/21')[0]?.body).toEqual({ name: 'Cinema', path: movies.path });
    intercept = r => r.method === 'DELETE' ? json({ error: 'Path is in use' }, 409) : undefined;
    fireEvent.click(dialog.getByRole('button', { name: 'Delete Cinema' }));
    expect((await dialog.findByRole('alert')).textContent).toContain('Path is in use');
    intercept = r => {
      if (r.method === 'DELETE') { paths = []; return new Response(null, { status: 204 }); }
    };
    fireEvent.click(dialog.getByRole('button', { name: 'Delete Cinema' }));
    await waitFor(() => expect(dialog.queryByText('Cinema')).toBeNull());
    fireEvent.click(dialog.getByRole('button', { name: 'Close' }));
    await waitFor(() => expect(screen.queryByRole('dialog')).toBeNull());
    expect(calls('DELETE', '/api/paths/21')).toHaveLength(2);
    expect(screen.getByRole('option', { name: 'Create a download path first' })).toBeDefined();
  });

  it('can retry loading paths independently of a successful queue refresh', async () => {
    intercept = r => r.path === '/api/paths' ? json({ error: 'Path service unavailable' }, 503) : undefined;
    mount();
    expect((await screen.findByRole('alert')).textContent).toContain('Path service unavailable');
    intercept = () => undefined;
    fireEvent.click(button('Retry paths'));
    expect(await screen.findByRole('option', { name: 'Movies' })).toBeDefined();
    expect(screen.queryByRole('alert')).toBeNull();
  });
});

describe('live queue', () => {
  it('clears completed history from the section header and allows retry after an error', async () => {
    downloads = [item(1, 'completed', 'first.bin'), item(2, 'queued', 'waiting.bin'), item(3, 'completed', 'last.bin')];
    mount();
    const completed = within(await screen.findByRole('region', { name: 'Completed' }));
    const clear = completed.getByRole('button', { name: 'Clear all' });
    expect(clear.closest('header')).not.toBeNull();
    intercept = r => r.method === 'DELETE' ? json({ error: 'Could not clear history' }, 503) : undefined;
    fireEvent.click(clear);
    expect((await screen.findByRole('alert')).textContent).toContain('Could not clear history');
    expect(completed.getAllByRole('article')).toHaveLength(2);
    intercept = r => {
      if (r.method === 'DELETE' && r.path === '/api/downloads/completed') {
        downloads = downloads.filter(d => d.status !== 'completed');
        return new Response(null, { status: 204 });
      }
    };
    fireEvent.click(clear);
    await completed.findByText('No files delivered yet.');
    expect(clear).toHaveProperty('disabled', true);
    expect(section('Queue').getByRole('article', { name: 'waiting.bin' })).toBeDefined();
    expect(calls('DELETE', '/api/downloads/completed')).toHaveLength(2);
  });

  it('groups transfer states, displays progress and delivery details, and lets users retry, remove or cancel', async () => {
    downloads = [
      item(1, 'queued', 'queued.bin'), item(2, 'downloading', 'active.bin'),
      { ...item(3, 'uploading', 'upload.bin'), eta: null },
      item(4, 'downloaded', 'staged.bin'),
      { ...item(5, 'failed', 'bad.bin'), failedStage: 'upload', error: 'Disk full' },
      { ...item(6, 'completed', 'done.bin'), destPath: '/files/done (1).bin' },
    ];
    mount();
    await screen.findByRole('article', { name: 'active.bin' });
    expect(section('Downloading/Uploading').getAllByRole('article')).toHaveLength(2);
    expect(section('Queue').getAllByRole('article')).toHaveLength(2);
    expect(card('staged.bin').getByText('Awaiting upload')).toBeDefined();
    const active = card('active.bin');
    expect(active.getByRole('progressbar')).toHaveProperty('value', 25);
    for (const text of ['25%', '512 KiB/s', 'ETA 1m 5s', 'Retry 2/5']) {
      expect(active.getByText(text)).toBeDefined();
    }
    expect(card('upload.bin').getByText('ETA —')).toBeDefined();
    expect(section('Failed').getByText('Disk full')).toBeDefined();
    expect(section('Completed').getByText('/files/done (1).bin')).toBeDefined();
    expect(section('Completed').getByText('4 MiB')).toBeDefined();
    intercept = r => {
      if (r.method === 'POST') { downloads[4] = item(5, 'downloaded', 'bad.bin'); }
      else if (r.method === 'DELETE') { downloads = downloads.filter(d => !r.path.endsWith(`/${d.id}`)); }
      else return;
      return new Response(null, { status: 204 });
    };
    await clickAction('bad.bin', 'Requeue');
    await section('Queue').findByRole('article', { name: 'bad.bin' });
    expect(calls('POST', '/api/downloads/5/requeue')).toHaveLength(1);
    await clickAction('active.bin', 'Cancel');
    await waitFor(() => expect(screen.queryByRole('article', { name: 'active.bin' })).toBeNull());
    expect(calls('DELETE', '/api/downloads/2')).toHaveLength(1);
    downloads.push(item(7, 'failed', 'broken.bin'));
    await clickAction('upload.bin', 'Cancel');
    await screen.findByRole('article', { name: 'broken.bin' });
    await clickAction('broken.bin', 'Remove');
    await waitFor(() => expect(screen.queryByRole('article', { name: 'broken.bin' })).toBeNull());
    expect(calls('DELETE', '/api/downloads/7')).toHaveLength(1);
  });

  it('keeps the previous queue during a polling error, recovers, and stops polling after expiry', async () => {
    vi.useFakeTimers();
    downloads = [item(1, 'queued', 'first.bin')];
    mount();
    await vi.advanceTimersByTimeAsync(0);
    expect(card('first.bin')).toBeDefined();
    intercept = r => r.path === '/api/downloads' ? json({ error: 'Temporarily offline' }, 503) : undefined;
    await vi.advanceTimersByTimeAsync(1000);
    expect(screen.getByRole('alert').textContent).toContain('Temporarily offline');
    expect(card('first.bin')).toBeDefined();
    intercept = () => undefined;
    downloads = [item(2, 'queued', 'next.bin')];
    await vi.advanceTimersByTimeAsync(1000);
    expect(screen.queryByRole('alert')).toBeNull();
    expect(card('next.bin')).toBeDefined();
    authenticated = false;
    await vi.advanceTimersByTimeAsync(1000);
    expect(screen.getByLabelText('Password')).toBeDefined();
    expect(screen.queryByRole('article')).toBeNull();
    await vi.advanceTimersByTimeAsync(5000);
    expect(calls('GET', '/api/downloads')).toHaveLength(4);
  });

  it('avoids overlapping polls and discards an old poll response after cancellation', async () => {
    vi.useFakeTimers();
    downloads = [item(1, 'downloading', 'old.bin')];
    mount();
    await vi.advanceTimersByTimeAsync(0);
    let finishPoll: ((response: Response) => void) | undefined;
    intercept = r => {
      if (r.method === 'DELETE') { downloads = []; return new Response(null, { status: 204 }); }
      if (r.path === '/api/downloads' && !finishPoll) {
        return new Promise<Response>(resolve => { finishPoll = resolve; });
      }
    };
    await vi.advanceTimersByTimeAsync(3500);
    expect(calls('GET', '/api/downloads')).toHaveLength(2);
    fireEvent.click(card('old.bin').getByRole('button', { name: 'Cancel' }));
    await vi.advanceTimersByTimeAsync(0);
    expect(screen.queryByRole('article', { name: 'old.bin' })).toBeNull();
    finishPoll?.(json([item(1, 'downloading', 'old.bin')]));
    await vi.advanceTimersByTimeAsync(1000);
    expect(screen.queryByRole('article', { name: 'old.bin' })).toBeNull();
  });
});
