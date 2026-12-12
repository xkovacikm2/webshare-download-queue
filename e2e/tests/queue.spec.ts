import { randomUUID } from 'node:crypto';
import { expect, test, type Page } from '@playwright/test';
import SftpClient from 'ssh2-sftp-client';

type Job = { id: number; ident: string; name: string; round: number; attempt: number; status: string; sizeBytes: number; destPath: string; error: string | null; failedStage: string | null };
const live = process.env.E2E_LIVE_URL;
const fixture = (id: string) => `https://webshare.cz/#/file/${id}/fixture`;
const remoteDir = `upload/wdq-e2e-${randomUUID()}`;
async function login(page: Page) {
  await page.goto('/');
  await page.getByLabel('Password', { exact: true }).fill(process.env.E2E_APP_PASSWORD!);
  await page.getByLabel('Remember this browser').check();
  await page.getByRole('button', { name: 'Sign in' }).click();
  await expect(page.getByRole('heading', { name: 'Add a download' })).toBeVisible();
}
async function jobs(page: Page): Promise<Job[]> {
  const res = await page.request.get('/api/downloads');
  await expect(res).toBeOK();
  return res.json();
}
async function withSftp(fn: (s: SftpClient) => Promise<void>) {
  const client = new SftpClient();
  try {
    await client.connect({ host: process.env.E2E_SFTP_HOST, port: Number(process.env.E2E_SFTP_PORT),
      username: process.env.E2E_SFTP_USERNAME, password: process.env.E2E_SFTP_PASSWORD });
    await fn(client);
  } finally { await client.end(); }
}
test.afterAll(async () => {
  await withSftp(async client => { if (await client.exists(remoteDir)) await client.rmdir(remoteDir, true); });
});

test('sign in, remember the browser, manage paths and deliver without overwriting', async ({ browser, page }) => {
  await login(page);
  const state = await page.context().storageState();
  expect(state.cookies.some(c => c.httpOnly && c.expires > Date.now() / 1000 + 29 * 86400)).toBe(true);
  const reopened = await browser.newContext({ storageState: state });
  try {
    const tab = await reopened.newPage();
    await tab.goto('/');
    await expect(tab.getByRole('heading', { name: 'Add a download' })).toBeVisible();
  } finally { await reopened.close(); }
  const manage = page.getByRole('button', { name: 'Download paths' });
  const dialog = page.getByRole('dialog');
  await manage.click();
  await dialog.getByLabel('Path name').fill('Delivery');
  await dialog.getByLabel('Remote directory').fill(`${remoteDir}/original`);
  await dialog.getByRole('button', { name: 'Add path' }).click();
  await dialog.getByRole('button', { name: 'Edit Delivery' }).click();
  await dialog.getByLabel('Remote directory').fill(`${remoteDir}/nested`);
  await dialog.getByRole('button', { name: 'Save changes' }).click();
  await expect(dialog.getByText(`${remoteDir}/nested`, { exact: true })).toBeVisible();
  await dialog.getByRole('button', { name: 'Close' }).click();
  const add = async () => {
    await page.getByLabel('Download URL').fill(live || fixture('ok1'));
    await page.getByRole('button', { name: 'Add to queue' }).click();
  };
  await page.getByLabel('Destination path').selectOption({ label: 'Delivery' });
  await add();
  const completed = page.getByRole('region', { name: 'Completed' });
  await expect.poll(async () => {
    const [job] = await jobs(page);
    if (!job) return 'no job in queue';
    return `${job.status}: ${job.error ?? ''} (${job.failedStage ?? ''})`;
  }, { timeout: 45_000 }).toBe('completed:  ()');
  await expect(completed.getByRole('article')).toHaveCount(1);
  const [delivered] = (await jobs(page)).filter(j => j.status === 'completed');
  expect(delivered.destPath).toBe(`${remoteDir}/nested/${delivered.name}`);
  await withSftp(async client => {
    expect((await client.stat(delivered.destPath)).size).toBe(delivered.sizeBytes);
    if (!live) {
      await add();
      await expect(completed.getByRole('article')).toHaveCount(2);
      const copy = `${remoteDir}/nested/ok1 (1).bin`;
      await expect(completed.getByText(copy, { exact: true })).toBeVisible();
      expect(await client.get(copy)).toEqual(await client.get(delivered.destPath));
    }
  });
  await manage.click();
  page.on('dialog', d => d.accept());
  await dialog.getByRole('button', { name: 'Delete Delivery' }).click();
  await expect(dialog.getByRole('button', { name: 'Edit Delivery' })).toHaveCount(0);
  await dialog.getByRole('button', { name: 'Close' }).click();
  await completed.getByRole('button', { name: 'Clear all' }).click();
  await expect(completed.getByRole('article')).toHaveCount(0);
  await withSftp(async client => {
    expect((await client.stat(delivered.destPath)).size).toBe(delivered.sizeBytes);
  });
  await page.getByRole('button', { name: 'Sign out' }).click();
  await expect(page.getByRole('button', { name: 'Sign in' })).toBeVisible();
});

test('two slots, five retries per round, queue fairness and failed-item actions', async ({ page }) => {
  test.skip(Boolean(live), 'fault injection is only available on the local Webshare fixture');
  // Use the production backoff, not a shortened test-only code path.
  test.setTimeout(11 * 60_000);
  await login(page);
  const created = await page.request.post('/api/paths', { data: { name: 'Retry fixture', path: `${remoteDir}/retry` } });
  await expect(created).toBeOK();
  const pathId = (await created.json()).id;
  for (const id of ['truncate1', 'truncate2', 'slow1', 'slow2']) {
    const res = await page.request.post('/api/downloads', { data: { url: fixture(id), pathId } });
    await expect(res).toBeOK();
  }
  let observedTwo = false, yielded = false;
  await expect.poll(async () => {
    const list = await jobs(page);
    const active = list.filter(j => j.status === 'downloading');
    expect(active.length).toBeLessThanOrEqual(2);
    if (active.length === 2) observedTwo = true;
    const bad = list.find(j => j.ident === 'truncate1')!;
    if (bad.round === 2 && bad.status === 'queued' && active.some(j => j.ident.startsWith('slow'))) yielded = true;
    return bad.status;
  }, { timeout: 10 * 60_000, intervals: [300] }).toBe('failed');
  expect(observedTwo).toBe(true);
  expect(yielded).toBe(true);
  const failed = (await jobs(page)).find(j => j.ident === 'truncate1');
  expect(failed?.round).toBe(2);
  expect(failed?.attempt).toBe(6);
  expect(failed?.failedStage).toBe('download');
  const fakePort = Number(process.env.E2E_PORT || 18308) + 1;
  const statsResponse = await page.request.get(`http://127.0.0.1:${fakePort}/stats`);
  await expect(statsResponse).toBeOK();
  const stats = await statsResponse.json() as { attempts: Record<string, number>; maxActive: number };
  expect(stats.attempts.truncate1).toBe(12);
  expect(stats.maxActive).toBeLessThanOrEqual(2);
  const article = page.getByRole('article', { name: 'truncate1.bin', exact: true });
  await article.getByRole('button', { name: 'Requeue' }).click();
  page.on('dialog', d => d.accept());
  await article.getByRole('button', { name: 'Cancel' }).click();
  await expect(article).toHaveCount(0);
  const other = page.getByRole('article', { name: 'truncate2.bin', exact: true });
  await other.getByRole('button', { name: 'Remove' }).click();
  await expect(other).toHaveCount(0);
});
