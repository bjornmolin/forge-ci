<!-- SPDX-FileCopyrightText: 2026 Digg - Agency for Digital Government -->
<!-- SPDX-License-Identifier: CC0-1.0 -->

# Live acceptance runs

Read [`docs/live-runs.md`](docs/live-runs.md) before you schedule live runs
on Forge Lab or hosted GitHub.

- Plan the lanes first and check the host's free memory, CPU and disk.
  Independent Forgejo, GitLab and GitHub lanes may run side by side.
- Never unlink a lock file, and never split HOME/XDG or copy a contract to
  get past a lock.
- Keep each lane's source frozen and its evidence separate.
- Before rebuilding a prepared directory for a retry, check whether a
  completed preparation already matches. Reuse it in place only after
  verifying the exact clean source commit, selected lanes and platform,
  image pins, archive identities, and registry availability. Never rewrite an
  old manifest to fit a new commit or copy archives just to separate run logs.
  If verification fails or inputs change, prepare fresh inputs. Check the
  projected storage cost before materializing another archive set.
- Treat preparation and run authority separately. Each retry needs a fresh
  scoped target contract, new evidence, and fresh row admission, idle and
  capacity checks. Stage missing local registry images by immutable digest
  and verify the selected platform before changing runner or credential state.
- Read a lane's outcome from the `verdict.json` beside its log. A partial
  lane pass is not provider or repository coverage.
- When moving script logic, planning, validation, policy and result
  interpretation go to Go; see
  [`docs/workflow-design-policy.md`](docs/workflow-design-policy.md).
