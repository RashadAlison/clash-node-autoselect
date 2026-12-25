# clash-node-autoselect project rules

Read `README_CN.md` for development, architecture, and deployment constraints. Keep this project independent of the proxy core, subscription data, and any local API gateway. Keep host-specific operations and credentials outside this repository.

## Source and runtime

- The active Linux implementation lives in `native/`. Read `native/README_CN.md` and `native/FEATURES_CN.md` before changing it. Use `deploy.sh --native` only for a complete existing native installation. Rollback is limited to the previous Go release. Keep retired services and timers stopped and disabled. Never install or reactivate retired selectors or monitors.
- Keep scheduling, policy, switching, recovery and desktop commands in the shared Go backend. Read `native/DESKTOP_CN.md` before changing the v1 client protocol or platform hosts. Platform-specific UI code must not read controller credentials or own a second selector. Run the portable suite with `CGO_ENABLED=0 go test -timeout 90s ./...` from the repository root.
- For native changes run `go vet ./...` and `go test ./...` including the 400 synthetic decisions and Go state compatibility tests. For Linux service changes also run `go test -tags linuxservice -race -timeout 90s ./...` with cgo and the applicable isolated desktop or release tests. Keep the replay offline and use only synthetic fixtures. Store staging releases and evidence outside the worktree. Do not expose controller credentials to the desktop or enable manual speed tests.

- Compare the selector, monitor, gateway watchdog and profile script to any existing installation before deploying. Preserve production fixes and verify site-specific configuration separately.
- The agent and guard use the same executable under `/opt/clash-node-autoselect/releases/<version>/`. Service units live under `/etc/systemd/system/`.
- Keep actual configuration under `~/.config/clash-node-autoselect/` and private state/backups under `~/.local/state/clash-node-autoselect/`.
- Preserve lock ownership, guarded deployment, idle checks, rollback behavior, and the existing service execution limits.
- Treat configuration templates and service files in this repository as templates, not as evidence of the current installed configuration.
- Render service templates for the verified non-root deployment account. Keep account, group and home-directory checks in place. Never bake personal identities, local workspace layouts, real supplier names or gateway aliases into source or fixtures. Select profile destinations explicitly and never hardcode a profile UID.

## Verification and deployment

Use Go 1.25+ and the standard library for the Linux deployment tool and its tests. Run `go test -count=1 ./native/release/deploy` for deployment changes. Preserve the mandatory deployment tests before an upgrade or a desktop release and the additional `node --test test_provider_profile.js` check before an upgrade. Run the Node.js tests when changing the profile or related behavior. Check shell syntax with `bash -n deploy.sh` and JSON templates with `go test ./tools/check-public`.

Keep the deployment package’s `TestMain` isolation for HOME, XDG, temporary files, working directory, command search path and desktop session variables. Use `testHost` with temporary installation paths and fake commands, signals and sockets. This isolation does not block arbitrary system access. Never access real configuration, services or network endpoints in deployment tests. Run GTK automation in its own Xvfb and D-Bus session. Use focused regression tests for behavior changes. Validate documentation links and commands without probing production.

Only perform explicitly authorized maintenance. Follow `native/README_CN.md` for the matching preflight and operation. Use simulated installations in offline tests. Never run preflight against a live system for test coverage. Use the deployment script to preserve locking, maintenance gates, atomic file replacement, verified backups, and prior service-state restoration. Real fault injection requires separate explicit authorization.

If the installation still uses a `backup-native-*` transaction, migrate its record once before upgrading. Keep the private `native-releases/manifest.json` under the state directory and preserve the referenced release and desktop files. By default keep the current and immediately previous Go releases. After a successful rollback, no earlier release is available for a second rollback. Respect the host's `current-only` setting. Always keep the original release available for recovery until the upgrade has committed. Never treat migration as permission to remove installed files or private backup material.

## Secrets and version control

Keep credentials, live config, tokens, logs, state, backups and test caches out of commits. Never print secret-bearing configuration. Check `git status` before editing and preserve unrelated changes. Before publishing, run `git diff --cached --check` and `go run ./tools/check-public`, then review the staged changes. Use English for new code comments and preserve the existing language of user-facing messages. Do not configure remotes, push, or publish unless the user requests it.

Keep `README_CN.md` as the main project documentation entry. Update current sections when behavior changes; put cross-project operations in the shared manuals and keep temporary incident reports outside the active documentation tree.
