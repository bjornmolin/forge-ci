// SPDX-FileCopyrightText: 2026 Digg - Agency for Digital Government
// SPDX-License-Identifier: EUPL-1.2 OR GPL-3.0-or-later
'use strict';
const {test} = require('node:test');
const assert = require('node:assert/strict');
const {mkdtempSync, mkdirSync, writeFileSync, readFileSync, rmSync} = require('node:fs');
const {tmpdir} = require('node:os');
const {join} = require('node:path');
const {spawnSync} = require('node:child_process');
const {invocation, diagnostic} = require('./index.cjs');

test('actual action process retains bounded failure stages, never child output', (t) => {
  const root = mkdtempSync(join(tmpdir(), 'blob-action-'));
  t.after(() => rmSync(root, {recursive: true, force: true}));
  mkdirSync(join(root, 'forge-ci-canonical-bin'));
  const launcher = join(root, 'forge-ci-canonical-bin', 'forge-ci');
  const env = {
    RUNNER_TEMP: root, GITHUB_WORKSPACE: root,
    GITHUB_SERVER_URL: 'https://github.com', GITHUB_REPOSITORY: 'owner/repo',
    GITHUB_RUN_ID: '123', GITHUB_RUN_ATTEMPT: '1',
    ACTIONS_RESULTS_URL: 'https://SECRET.invalid', ACTIONS_RUNTIME_TOKEN: 'SECRET-runtime',
    INPUT_TOKEN: 'SECRET-job', INPUT_NAME: 'layout', INPUT_DIR: 'input',
    'INPUT_BLOB-STORE': 'blob', 'INPUT_RETENTION-DAYS': '7', GITHUB_RETENTION_DAYS: '1',
    UNRELATED_SECRET: 'SECRET-unrelated',
  };
  const run = (values = env) => spawnSync(process.execPath, [join(__dirname, 'index.cjs')], {env: values, encoding: 'utf8'});
  const check = (result, expected) => {
    assert.equal(result.status, 1);
    assert.equal(result.stdout, '');
    assert.equal(result.stderr, `Blob-store upload failed; ${expected}.\n`);
    assert.ok(!result.stderr.includes('SECRET'));
  };
  check(run(), 'stage=launcher code=unavailable');
  writeFileSync(launcher, '#!/bin/sh\nprintf "SECRET-child-output\\n"\nprintf "::error::SECRET-child-error\\n" >&2\nexit 78\n', {mode: 0o700});
  check(run(), 'stage=child code=exit-78');
  for (const key of ['ACTIONS_RESULTS_URL', 'ACTIONS_RUNTIME_TOKEN', 'INPUT_TOKEN', 'INPUT_DIR']) {
    const values = {...env}; delete values[key];
    check(run(values), 'stage=input code=missing-' + key.toLowerCase().replaceAll('_', '-'));
  }
  const call = invocation(env);
  assert.equal(call.options.env.GH_TOKEN, env.INPUT_TOKEN);
  assert.equal(call.options.env.ACTIONS_RUNTIME_TOKEN, env.ACTIONS_RUNTIME_TOKEN);
  assert.equal(call.options.env.GITHUB_RETENTION_DAYS, '1');
  assert.equal(call.options.env.UNRELATED_SECRET, undefined);
  assert.equal(call.options.stdio, 'ignore');
  assert.equal(call.options.shell, false);
  writeFileSync(launcher, '#!/nonexistent/SECRET-interpreter\n');
  check(run(), 'stage=spawn code=failed');
  writeFileSync(launcher, '#!/bin/sh\nkill -TERM $$\n');
  check(run(), 'stage=child code=signalled');
  writeFileSync(launcher, '#!/bin/sh\nexit 0\n');
  const success = run();
  assert.equal(success.status, 0);
  assert.equal(success.stderr, '');
  assert.equal(success.stdout, 'Blob-store upload completed.\n');
  assert.equal(diagnostic(new Error('SECRET-raw-exception')), 'stage=internal code=unexpected');
});

test('real action subprocess receives actual runtime retention, not a workflow env declaration', (t) => {
  const root = mkdtempSync(join(tmpdir(), 'blob-retention-'));
  t.after(() => rmSync(root, {recursive: true, force: true}));
  mkdirSync(join(root, 'forge-ci-canonical-bin'));
  // A real child process captures only policy and argv. No spawn mock and no
  // dependency on a hosted runner, token or network. Runner precedence itself
  // is not simulated: each case supplies the actual action-process environment.
  writeFileSync(join(root, 'forge-ci-canonical-bin', 'forge-ci'),
    `#!${process.execPath}\nrequire('node:fs').writeFileSync(process.env.RUNNER_TEMP + '/capture.json', JSON.stringify({retention: process.env.GITHUB_RETENTION_DAYS, args: process.argv.slice(2), unrelated: process.env.UNRELATED_SECRET}));\n`, {mode: 0o700});
  for (const policy of [undefined, '1', '90']) {
    const env = {
      RUNNER_TEMP: root, GITHUB_WORKSPACE: root,
      GITHUB_SERVER_URL: 'https://github.com', GITHUB_REPOSITORY: 'owner/repo',
      GITHUB_RUN_ID: '123', GITHUB_RUN_ATTEMPT: '1',
      ACTIONS_RESULTS_URL: 'https://unused.invalid', ACTIONS_RUNTIME_TOKEN: 'unused',
      INPUT_TOKEN: 'unused', INPUT_NAME: 'layout', INPUT_DIR: 'input',
      'INPUT_BLOB-STORE': 'blob', 'INPUT_RETENTION-DAYS': '7',
      UNRELATED_SECRET: 'must-not-cross',
    };
    if (policy !== undefined) env.GITHUB_RETENTION_DAYS = policy;
    const result = spawnSync(process.execPath, [join(__dirname, 'index.cjs')], {env, encoding: 'utf8'});
    assert.equal(result.status, 0, result.stderr);
    const child = JSON.parse(readFileSync(join(root, 'capture.json'), 'utf8'));
    assert.equal(child.retention, policy);
    assert.equal(child.args[child.args.indexOf('--retention-days') + 1], '7');
    assert.equal(child.unrelated, undefined);
  }
});
