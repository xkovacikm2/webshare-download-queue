import { randomUUID } from 'node:crypto';
import { mkdtemp, rm } from 'node:fs/promises';
import { tmpdir } from 'node:os';
import { join } from 'node:path';
import { spawn, spawnSync } from 'node:child_process';
import { once } from 'node:events';
import { fileURLToPath } from 'node:url';

const root = fileURLToPath(new URL('../', import.meta.url));
const database = process.env.E2E_DATABASE_URL || process.env.TEST_DATABASE_URL;
if (!database) throw new Error('Set E2E_DATABASE_URL or TEST_DATABASE_URL to a disposable PostgreSQL database');
for (const key of ['E2E_APP_PASSWORD', 'E2E_SFTP_PORT', 'E2E_SFTP_PASSWORD']) {
  if (!process.env[key]) throw new Error(`${key} is required`);
}
const port = Number(process.env.E2E_PORT || 18308);
const addr = `127.0.0.1:${port}`;
const fake = `127.0.0.1:${port + 1}`;
const sftp = `127.0.0.1:${port + 2}`;
const schema = `wdq_e2e_${randomUUID().replaceAll('-', '')}`;
const scoped = new URL(database);
scoped.searchParams.set('search_path', schema);
const dir = await mkdtemp(join(tmpdir(), 'wdq-e2e-'));
const env = { ...process.env, DATABASE_URL: scoped.href, APP_PASSWORD: process.env.E2E_APP_PASSWORD,
  LISTEN_ADDR: addr, STAGING_DIR: join(dir, 'staging'), MAX_PARALLEL_DOWNLOADS: '2',
  SFTP_HOST: '127.0.0.1', SFTP_PORT: String(port + 2), SFTP_USERNAME: 'fixture', SFTP_PASSWORD: process.env.E2E_SFTP_PASSWORD,
  WEBSHARE_BASE_URL: process.env.E2E_LIVE_URL ? 'https://webshare.cz' : `http://${fake}` };
function run(file, args, cwd, extra = {}) {
  const result = spawnSync(file, args, { cwd, env: { ...env, ...extra }, stdio: 'inherit' });
  if (result.error) throw result.error;
  if (result.status !== 0) throw new Error(`${file} failed (${result.status})`);
}
function ddl(sql) {
  run('psql', ['-X', '-q', '-v', 'ON_ERROR_STOP=1', database, '-c', sql], root);
}
const children = [];
function start(file, args) {
  const child = spawn(join(dir, file), args, { env, stdio: 'inherit' });
  children.push(child);
  return once(child, 'exit').then(([code, signal]) => { throw new Error(`${file} exited: ${signal ?? code}`); });
}
let created = false;
let stopping = false;
try {
  run('npm', ['run', 'build'], join(root, 'web'));
  run('go', ['build', '-o', join(dir, 'app'), './cmd/webshare-download-queue'], join(root, 'server'));
  run('go', ['build', '-o', join(dir, 'fake'), './cmd/fakeshare'], join(root, 'server'));
  run('go', ['build', '-o', join(dir, 'fakesftp'), './cmd/fakesftp'], join(root, 'server'));
  ddl(`CREATE SCHEMA ${schema}`); created = true;
  run(join(dir, 'app'), ['migrate'], root);
  const stop = new Promise(resolve => {
    for (const signal of ['SIGINT', 'SIGTERM']) process.once(signal, () => { stopping = true; resolve(); });
  });
  const processes = [stop];
  if (!process.env.E2E_LIVE_URL) processes.push(start('fake', ['-addr', fake]));
  processes.push(start('fakesftp', ['-addr', sftp, '-root', join(dir, 'sftp-root'), '-password', process.env.E2E_SFTP_PASSWORD]));
  processes.push(start('app', ['serve']));
  await Promise.race(processes);
} catch (error) {
  if (!stopping) throw error;
} finally {
  await Promise.all(children.map(async child => {
    if (child.exitCode !== null || child.signalCode !== null) return;
    const exited = once(child, 'exit');
    child.kill('SIGTERM');
    await exited;
  }));
  if (created) ddl(`DROP SCHEMA ${schema} CASCADE`);
  await rm(dir, { recursive: true, force: true });
}
