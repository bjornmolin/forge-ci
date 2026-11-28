// SPDX-FileCopyrightText: 2026 Digg - Agency for Digital Government
// SPDX-License-Identifier: EUPL-1.2 OR GPL-3.0-or-later
'use strict';
const {test} = require('node:test');
const assert = require('node:assert/strict');
const fs = require('node:fs');
const os = require('node:os');
const path = require('node:path');
const {spawnSync} = require('node:child_process');
const {invocation} = require('./index.cjs');

function fixture(t) {
  const root = fs.mkdtempSync(path.join(os.tmpdir(), 'blob-action-'));
  t.after(() => fs.rmSync(root, {recursive: true, force: true}));
  const bin = path.join(root, 'forge-ci-canonical-bin');
  fs.mkdirSync(bin);
  const launcher = path.join(bin, 'forge-ci');
  // A recorder stands in for the canonical launcher; admission itself is
  // covered by scripts/ci's Go tests, not simulated by this glue test.
  fs.writeFileSync(launcher, `#!${process.execPath}
const fs = require('node:fs');
fs.writeFileSync(process.env.RUNNER_TEMP + '/capture.json', JSON.stringify({args: process.argv.slice(2), env: process.env}));
console.log(process.env.ACTIONS_RUNTIME_TOKEN);
console.error(process.env.GH_TOKEN);
process.exit(process.argv.includes('fail') ? 7 : 0);
`, {mode: 0o700});
  const env = {
    RUNNER_TEMP: root, GITHUB_WORKSPACE: root, GITHUB_SERVER_URL: 'https://github.com',
    GITHUB_REPOSITORY: 'hanklankorg/offline-fixture', GITHUB_RUN_ID: '123', GITHUB_RUN_ATTEMPT: '1',
    ACTIONS_RESULTS_URL: 'https://results.invalid', ACTIONS_RUNTIME_TOKEN: 'runtime-canary',
    INPUT_TOKEN: 'rest-canary', INPUT_NAME: 'layout', INPUT_DIR: root,
    'INPUT_BLOB-STORE': 'images-blob', 'INPUT_RETENTION-DAYS': '7',
    GITHUB_ENV: path.join(root, 'env'), GITHUB_OUTPUT: path.join(root, 'output'),
    GITHUB_PATH: path.join(root, 'path'), BASH_ENV: '/untrusted', NODE_OPTIONS: '',
    GITHUB_TOKEN: 'unrelated-canary', REGISTRY_PASSWORD: 'registry-canary',
  };
  return {root, launcher, env};
}

test('executes only fixed launcher, literal argv, narrow credentials, no exports or child logs', (t) => {
  const {env, root} = fixture(t);
  env.INPUT_NAME = 'layout; $(touch injected)\n::warning::literal';
  const result = spawnSync(process.execPath, [path.join(__dirname, 'index.cjs')], {env, encoding: 'utf8'});
  assert.equal(result.status, 0, result.stderr);
  const capture = JSON.parse(fs.readFileSync(path.join(root, 'capture.json')));
  assert.deepEqual(capture.args, ['--provider', 'github', 'artifact', 'upload', '--name', env.INPUT_NAME,
    '--dir', root, '--blob-store', 'images-blob', '--retention-days', '7', '--if-no-files', 'error', '--include-hidden']);
  assert.equal(capture.env.ACTIONS_RUNTIME_TOKEN, 'runtime-canary');
  assert.equal(capture.env.GH_TOKEN, 'rest-canary');
  assert.equal(Object.hasOwn(capture.env, 'GITHUB_RETENTION_DAYS'), false);
  for (const key of ['GITHUB_ENV', 'GITHUB_OUTPUT', 'GITHUB_PATH', 'BASH_ENV', 'NODE_OPTIONS', 'GITHUB_TOKEN', 'REGISTRY_PASSWORD']) {
    assert.equal(capture.env[key], undefined, key);
  }
  for (const key of ['GITHUB_ENV', 'GITHUB_OUTPUT', 'GITHUB_PATH']) assert.equal(fs.existsSync(env[key]), false);
  assert.doesNotMatch(result.stdout + result.stderr, /canary|::warning::/);
});

test('forwards the optional runner retention cap without broadening the credential environment', (t) => {
  const {env, root} = fixture(t);
  env.GITHUB_RETENTION_DAYS = '3';
  const result = spawnSync(process.execPath, [path.join(__dirname, 'index.cjs')], {env, encoding: 'utf8'});
  assert.equal(result.status, 0, result.stderr);
  const capture = JSON.parse(fs.readFileSync(path.join(root, 'capture.json')));
  assert.equal(capture.env.GITHUB_RETENTION_DAYS, '3');
  assert.equal(capture.args[capture.args.indexOf('--retention-days') + 1], '7');
  for (const key of ['GITHUB_ENV', 'GITHUB_OUTPUT', 'GITHUB_PATH', 'BASH_ENV', 'NODE_OPTIONS', 'GITHUB_TOKEN', 'REGISTRY_PASSWORD']) {
    assert.equal(capture.env[key], undefined, key);
  }
  assert.doesNotMatch(result.stdout + result.stderr, /canary/);
});

test('nonzero engine exit fails the action without disclosing child output', (t) => {
  const {env} = fixture(t);
  env.INPUT_NAME = 'fail';
  const result = spawnSync(process.execPath, [path.join(__dirname, 'index.cjs')], {env, encoding: 'utf8'});
  assert.equal(result.status, 1);
  assert.doesNotMatch(result.stdout + result.stderr, /canary/);
});

test('missing runtime/REST context and missing inputs fail before execution', (t) => {
  const {env, root} = fixture(t);
  for (const key of ['ACTIONS_RESULTS_URL', 'ACTIONS_RUNTIME_TOKEN', 'INPUT_TOKEN', 'INPUT_NAME', 'INPUT_DIR', 'INPUT_BLOB-STORE']) {
    assert.throws(() => invocation({...env, [key]: ''}));
  }
  assert.throws(() => invocation({...env, GITHUB_SERVER_URL: 'https://ghe.invalid'}));
  assert.equal(fs.existsSync(path.join(root, 'capture.json')), false);
});

test('does not fall back to PATH or accept a symlink launcher', (t) => {
  const {env, launcher} = fixture(t);
  fs.renameSync(launcher, launcher + '-other');
  assert.throws(() => invocation(env));
  fs.symlinkSync(launcher + '-other', launcher);
  assert.throws(() => invocation(env));
});
