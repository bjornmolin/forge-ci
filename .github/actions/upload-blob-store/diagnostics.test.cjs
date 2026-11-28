// SPDX-FileCopyrightText: 2026 Digg - Agency for Digital Government
// SPDX-License-Identifier: EUPL-1.2 OR GPL-3.0-or-later
'use strict';
const {test} = require('node:test');
const assert = require('node:assert/strict');
const {mkdtempSync, mkdirSync, writeFileSync, rmSync} = require('node:fs');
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
