---
name: nssh
description: Develop, operate, and troubleshoot nssh, the OpenSSH-compatible wrapper that resolves inventory and automatically logs in to servers, switches, and other SSH targets via external credential providers. Use for nssh CLI, REPL, SCP, config, inventory, credentials, connections, proxies, host keys, recordings, logs, migration, or repository changes. Not for generic OpenSSH, SCP, device-access, or credential-provider questions unrelated to nssh.
---

# nssh

## Settings

| Setting | Default |
| --- | --- |
| `source_repository` | `ntwrknrd/nssh` on GitHub |
| `canonical_checkout` | Git's registered primary checkout for the repository owning this symlink-resolved `SKILL.md` |

Use an explicitly selected nssh checkout or worktree; otherwise use
`canonical_checkout`. Verify its remote and revision. When selecting another
checkout, load its `skills/nssh/SKILL.md` before following references. Resolve
skill references relative to that file and repository documents and source
within the selected checkout. Native XDG configuration and credential providers
retain runtime ownership.

## First Moves

1. Identify whether the user is asking about usage, automatic authentication,
   configuration, troubleshooting, operations, migration, or development.
2. When repository material is needed, resolve the owning nssh checkout using
   Settings and keep all source-based conclusions within that revision.
3. Select the authority that matches the question:
   - `SPEC.md` for durable product contracts and package boundaries
   - `nssh --help`
   - `nssh <command> --help`
   - `docs/examples/help/`
   - `internal/config/example_config.yaml`
   - current source and tests for implementation details
4. Treat the selected checkout and revision as the target command surface.
   Verify installed versions, tags, or releases before calling any version
   current or latest.

## References

Load the smallest set that covers the request:

- For config files, includes, inventory groups, local inventory, NetBox,
  containerlab, credential providers, or auth mappings, read
  [configuration-inventory-credentials.md](references/configuration-inventory-credentials.md).
- For `nssh repl` grammar, multi-host execution, history, or terminal behavior,
  read [repl.md](references/repl.md).
- For the deferred Rust frontend evaluation and rebuilding it against current Go
  code, read [frontend-alternatives.md](references/frontend-alternatives.md).
- For connect or SCP behavior, fuzzy matching, provider refresh, agent
  operations, host keys, legacy SSH fixes, managed proxies, recordings, logs,
  benchmarks, or diagnostics, read
  [connections-logs-troubleshooting.md](references/connections-logs-troubleshooting.md).
- For highlighting configuration, the Junos profile, remote-command output, or
  the interactive PTY highlighting boundary, read
  [terminal-highlighting.md](references/terminal-highlighting.md).
- For an upgrade from nssh 0.2.x to 0.3.x, read
  [migration-0.2-to-0.3.md](references/migration-0.2-to-0.3.md) before
  suggesting init, reset, uninstall, config, inventory, or credential changes.
  The 0.2 vault is not a 0.3 credential provider. The reference covers
  backups, YAML initialization, OpenSSH import, context/inventory conversion,
  external credentials, retained or obsolete files, validation, and rollback.

Read both configuration and connection references only when troubleshooting a
resolved host requires tracing inheritance or auth into runtime behavior. Read
the migration reference first for upgrade requests; add another reference only
when the user also needs post-migration internals or troubleshooting.

## Workflow

1. Load only the references selected above, then inspect generated help,
   config examples, source, or runtime state needed for the request.
2. For automatic-login failures, trace the resolved inventory identity, merged
   auth mapping, external provider reference, username agreement, askpass
   channel, proxy policy, and final OpenSSH invocation in that order.
3. For repository changes, find the owning layer from `SPEC.md`, make the
   smallest coherent edit, and preserve shared SSH/SCP resolution and secret
   handling.
4. Treat inspection and requested repository/config edits as in scope. Require
   explicit authority before connecting to a target, changing external provider
   state, refreshing remote inventory, deleting recordings, resetting runtime
   state, uninstalling, or deploying artifacts.
5. Verify with generated help, focused tests, or authoritative read-back
   proportional to the task. Do not infer success from a command exit alone
   when external state changed.

## Universal Contracts

- OpenSSH owns transport and command grammar; nssh adds resolution, policy, and
  secure automatic authentication without putting passwords in argv,
  environment values, logs, recordings, or files.
- Inventory and config own intended identity and policy. External inventory
  provider state is a cache; credential providers remain the secret authority.
- Target and managed-proxy passwords use separate request-scoped askpass
  channels. Arbitrary or nested proxy configurations do not receive nssh
  password autofill.
- Report observed facts separately from assumptions. Never print credential
  values, provider session material, or sensitive command output.

## Completion

Report the authority and revision inspected, the resolved nssh behavior or
contract, changes made, verification performed, external state touched, and any
remaining uncertainty or unverified target behavior.
