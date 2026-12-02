# InstaBox watchdog operations

The external watchdog is now **manual-dispatch only**. It no longer runs on a five-minute cron schedule or on pushes to the default branch. This avoids scheduled public health probes and automated pause/resume cycling on the Free plan.

## Normal Free-plan behavior

- InstaBox native wake-on-request handles genuine requests to published application ports when the provider idle-pauses the machine.
- Do not run scheduled health checks against the public app as a keepalive.
- Do not run automated `resume` or `start` cycles to defeat idle pause or maximum runtime.
- Use the separate read-only machine metadata workflow only when an operator deliberately requests a status check.

## Operator-dispatched recovery

The `Instabox VPS Watchdog` workflow can be started manually from GitHub Actions. It defaults to dry-run and `WATCHDOG_AUTO_RECOVERY_ENABLED=false`.

1. Read the exact provider state, `desiredState`, `autoSuspendedAt`, active operation and `cooldownUntil` fields.
2. Ordinary idle auto-pause should normally recover through genuine Testagram traffic and the provider's native wake-on-request. Do not wake it just to keep it warm.
3. Run the workflow manually with dry-run enabled first.
4. For an explicitly approved automatic-pause wake only, set both `WATCHDOG_AUTO_RECOVERY_ENABLED=true` and `WATCHDOG_RESUME_SUSPENDED_ENABLED=true`, then dispatch with dry-run disabled. The watchdog requires `desiredState=running` and a valid provider `autoSuspendedAt` marker, and calls `POST /wake`. It never calls `/resume` on a manually paused machine.
5. An unexpected stopped machine is started only when `desiredState=running`; a manual stop/pause is respected. Provider cooldowns are never bypassed.
6. Verify the provider operation result, public application liveness, PostgreSQL recovery, and durable-work reconciliation. Do not interpret provider state alone as application readiness.

The workflow uses the existing InstaBox credential stored in GitHub Actions secrets. Never print, paste, commit, or place that credential in Flutter, browser code, or public configuration.

## Scope and limits

- Running machines are never restarted by this watchdog.
- Active provider operations and provider cooldowns are respected.
- Machine identity is resolved by exact ID/name and lifecycle operations carry idempotency keys.
- A successful provider resume does not prove PostgreSQL, API, CDN, Federation, media replication, or wallet reconciliation are healthy.
- Free-plan idle pause and maximum-run limits remain in force. A paid always-on tier is an optional cold-start/availability choice, not a prerequisite for native wake-on-use. External monitoring, off-machine encrypted backups, and tested restore procedures remain required.
