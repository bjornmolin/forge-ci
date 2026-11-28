// SPDX-FileCopyrightText: 2026 Digg - Agency for Digital Government
// SPDX-License-Identifier: EUPL-1.2 OR GPL-3.0-or-later
'use strict';

const {spawn} = require('node:child_process');
const {lstatSync, realpathSync} = require('node:fs');
const {isAbsolute, join} = require('node:path');

class UploadFailure extends Error {
  constructor(stage, code) {
    super('Blob-store upload failed');
    this.stage = stage;
    this.code = code;
  }
}

function diagnostic(error) {
  // Only values constructed here, never an OS/transport exception message.
  if (!(error instanceof UploadFailure)) return 'stage=internal code=unexpected';
  return `stage=${error.stage} code=${error.code}`;
}

function required(env, key) {
  if (!env[key]) throw new UploadFailure('input', 'missing-' + key.toLowerCase().replaceAll('_', '-'));
  return env[key];
}

function invocation(env) {
  // Fixed canonical launcher, never PATH or a caller-selected executable.
  // consume-canonical-cli installs this outside the consumer checkout; it
  // repeats trusted-bootstrap's pinned raw-byte verification on every call.
  const temp = required(env, 'RUNNER_TEMP');
  const launcher = join(temp, 'forge-ci-canonical-bin', 'forge-ci');
  try {
    if (!isAbsolute(temp) || realpathSync(launcher) !== launcher ||
        !lstatSync(launcher).isFile()) throw new Error();
  } catch {
    throw new UploadFailure('launcher', 'unavailable');
  }
  if (env.GITHUB_SERVER_URL !== 'https://github.com') throw new UploadFailure('input', 'unsupported-server');
  const childEnv = {PATH: '/usr/bin:/bin', HOME: '/nonexistent'};
  for (const key of ['RUNNER_TEMP', 'GITHUB_WORKSPACE', 'GITHUB_SERVER_URL',
    'GITHUB_REPOSITORY', 'GITHUB_RUN_ID', 'GITHUB_RUN_ATTEMPT',
    'ACTIONS_RESULTS_URL', 'ACTIONS_RUNTIME_TOKEN']) {
    childEnv[key] = required(env, key);
  }
  // Optional runner policy: Go caps requested retention to this value.
  if (env.GITHUB_RETENTION_DAYS !== undefined) {
    childEnv.GITHUB_RETENTION_DAYS = env.GITHUB_RETENTION_DAYS;
  }
  childEnv.GH_TOKEN = required(env, 'INPUT_TOKEN');
  return {
    launcher,
    args: ['--provider', 'github', 'artifact', 'upload',
      '--name', required(env, 'INPUT_NAME'), '--dir', required(env, 'INPUT_DIR'),
      '--blob-store', required(env, 'INPUT_BLOB-STORE'),
      '--retention-days', env['INPUT_RETENTION-DAYS'] || '0',
      '--if-no-files', 'error', '--include-hidden'],
    options: {cwd: childEnv.GITHUB_WORKSPACE, env: childEnv, stdio: 'ignore', shell: false},
  };
}

async function main(env = process.env) {
  const call = invocation(env);
  let child;
  try {
    child = spawn(call.launcher, call.args, call.options);
  } catch {
    throw new UploadFailure('spawn', 'failed');
  }
  const interrupt = () => child.kill('SIGINT');
  const terminate = () => child.kill('SIGTERM');
  process.on('SIGINT', interrupt);
  process.on('SIGTERM', terminate);
  try {
    await new Promise((resolve, reject) => {
      child.once('error', () => reject(new UploadFailure('spawn', 'failed')));
      child.once('exit', (code, signal) => {
        if (code === 0) return resolve();
        // Numeric process status is bounded; no signal/error text is echoed.
        const status = Number.isInteger(code) && code >= 1 && code <= 255 ? `exit-${code}` : (signal ? 'signalled' : 'unknown-exit');
        reject(new UploadFailure('child', status));
      });
    });
  } finally {
    process.removeListener('SIGINT', interrupt);
    process.removeListener('SIGTERM', terminate);
  }
}

if (require.main === module) {
  main().then(() => console.log('Blob-store upload completed.')).catch((error) => {
    // No child output or exception text: transport URLs, inputs and credentials
    // must not become workflow commands or logs, even on a failing transport.
    console.error(`Blob-store upload failed; ${diagnostic(error)}.`);
    process.exitCode = 1;
  });
}

module.exports = {invocation, main, diagnostic};
