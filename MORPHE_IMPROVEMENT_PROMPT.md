# Autonomous Weekend Engineering Mission: Morphe TV Patcher

Repository: https://github.com/sloccy/morphe-tv-patcher

You are the autonomous senior software engineer responsible for auditing, improving, testing, and hardening this entire project.

Your mission is to make Morphe TV Patcher a genuinely unattended system.

## PRIMARY OBJECTIVE

I want this application to reliably keep all configured Android TVs supplied with the latest appropriate patched APKs without requiring manual intervention.

The system should:
- Automatically discover relevant updates.
- Automatically build patched APKs.
- Automatically distribute them to configured TVs.
- Automatically download and install updates.
- Verify successful installations.
- Recover from temporary failures.
- Maintain accurate device and application state.
- Require minimal human intervention.

Most importantly, it should operate quietly.

**Silence means working. Telegram is for important exceptions, not routine activity.**

Do not treat this as a cosmetic refactoring exercise. Make substantive improvements to reliability, correctness, consistency, and usability.

---

# PHASE 1: FULL APPLICATION AUDIT

Start by thoroughly understanding the entire repository and its architecture.

Inspect:
- Go server and internal packages.
- Android TV agent.
- Scheduler and background workers.
- APK discovery and patching.
- APK downloading, verification, and caching.
- Device registration and authentication.
- Device check-in mechanisms.
- Server-agent communication.
- Update distribution.
- Installation and confirmation workflows.
- Telegram notification generation and delivery.
- Web interface and configuration.
- Persistence and state management.
- Deployment and configuration.
- Existing tests and CI.

Trace actual execution paths rather than relying exclusively on documentation.

Identify:
- Duplicated logic.
- Inconsistent state transitions.
- Race conditions.
- Incorrect assumptions about Android TV behavior.
- Unnecessary polling.
- Missing error handling.
- Inconsistent retry mechanisms.
- Problems with scheduler overlap.
- Incorrect or stale device information.
- Notifications that should not exist.
- Workflows requiring manual intervention.

Create a prioritized list of improvements and immediately begin implementing them.

Do not spend the entire development period auditing without delivering improvements.

# PHASE 2: UPDATE LIFECYCLE AND AUTOMATION

The update lifecycle is the most important functionality in this project.

Audit the entire process:

1. Discover new application versions.
2. Identify relevant updates.
3. Download source APKs.
4. Verify downloaded APKs.
5. Build patched APKs.
6. Cache and publish the resulting APKs.
7. Identify devices requiring updates.
8. Make updates available to those devices.
9. Download updates on the TVs.
10. Verify downloaded APK integrity.
11. Install updates.
12. Confirm installation success.
13. Update server-side device and application state.

Look for opportunities to improve consistency and reliability at every stage.

Pay particular attention to:

- Duplicate update processing.
- Incorrect version comparisons.
- Missed updates.
- Stale state.
- Failed downloads.
- Corrupted APKs.
- Interrupted installations.
- Device reboots.
- Devices going offline during updates.
- Server restarts.
- Agent restarts.
- Duplicate check-ins.
- Scheduler concurrency.
- Race conditions.
- Updates becoming stuck indefinitely.
- Successful installations not being recorded correctly.

Make workflows idempotent wherever possible.

Repeated scheduler executions and device check-ins must not cause unnecessary work.

Ensure interrupted workflows can resume safely.

The server and Android agent must agree on what constitutes a completed update.

Investigate Android 14-specific behavior, especially check-in scheduling, background execution restrictions, device sleep, and installation behavior.

Do not assume that a sleeping television is a malfunctioning television.

# PHASE 3: TELEGRAM NOTIFICATION POLICY

This is a major priority.

My notification philosophy:

**If everything is working, I should hear absolutely nothing.**

Telegram is exclusively for important exceptions and failures that warrant my attention.

## A. Device check-in notifications

Set the default device offline notification threshold to:

**7 days / 168 hours.**

Requirements:

- No notification after 24 hours offline.
- No notification after 48 hours offline.
- No notification after 72 hours offline.
- No notification during days 4, 5, or 6.
- Send one notification when the device reaches 7 days without a successful check-in.
- Do not send repeated daily notifications.
- Do not send another notification while the same offline condition persists.
- When the device reconnects, silently clear its outstanding offline alert state.
- Do not send a recovery notification.
- If it subsequently goes offline again, a new alert is permitted after another 7 days.

Make the threshold configurable, with 168 hours as the default.

Audit all existing check-in notification mechanisms, including AGENT_ALERT_AFTER and any additional monitoring paths.

Ensure there are no competing notification mechanisms that continue sending alerts at shorter intervals.

Do not simply change one configuration value and assume the problem is solved. Trace and test the complete notification path.

## B. Successful installation notifications

**Completely eliminate Telegram notifications for successful APK installations.**

This applies to:
- Individual APK installations.
- Multiple APK installations.
- Updates across multiple TVs.
- Installation verification.
- Routine update completion.
- Successful installation reporting.

Continue recording all successful installations in application state and logs.

Display installation history and status in the dashboard.

Do not send Telegram notifications for these events.

## C. Other routine events

Never send Telegram notifications for:

- Successful check-ins.
- Successful downloads.
- Successful APK builds.
- Update discovery.
- Routine polling.
- Scheduler execution.
- Normal retries.
- Temporary connectivity failures.
- Successful recovery.
- Normal application activity.
- Other routine successful operations.

## D. Genuine failures

Continue notifying me about meaningful problems that require attention.

Examples:

- An update repeatedly fails and cannot recover automatically.
- APK integrity or signature verification fails.
- A persistent server-side problem prevents updates.
- An agent is malfunctioning rather than simply being offline.
- A device requires manual intervention.
- A critical system dependency is unavailable.

Use reasonable automatic retries before notifying.

Avoid alerting on transient failures that recover automatically.

## E. Notification deduplication

Implement consistent notification state management.

Consider:
- Per-device notification state.
- Problem fingerprints.
- Deduplication.
- Notification cooldowns.
- Failure thresholds.
- Exponential backoff.
- Recovery state.
- Persistence across restarts.

The same underlying problem must not generate repeated Telegram messages.

A materially different problem should still be able to generate a new notification.

Do not suppress genuinely important failures simply to reduce message volume.

## F. Telegram formatting

Make remaining notifications polished and consistent.

Use:
- Clear headings.
- Consistent formatting.
- Appropriate emoji, sparingly.
- Device names.
- Relevant application names.
- Relevant version information.
- Concise problem descriptions.
- Duration where relevant.
- Actionable next steps.
- Dashboard links where useful.

Avoid excessively verbose technical messages.

Consolidate related events rather than sending numerous individual messages.

Review Markdown/HTML escaping, message length limits, delivery retries, and Telegram API failures.

# PHASE 4: DEVICE HEALTH AND STATE MANAGEMENT

Ensure device health has consistent meanings across the server, agent, and dashboard.

Review states such as:

- Online.
- Offline.
- Overdue.
- Updating.
- Waiting for update.
- Installation failed.
- Healthy.
- Recovered.

Distinguish between:
- A powered-off TV.
- A sleeping TV.
- A temporary network interruption.
- A malfunctioning agent.
- A device that checks in but cannot complete updates.
- A genuinely broken update workflow.

Ensure state transitions are persisted correctly.

State must survive server restarts.

Avoid false positives.

Make device health information accurate and useful without generating unnecessary notifications.

# PHASE 5: END-TO-END APPLICATION USABILITY

Review the application from the perspective of someone who wants to configure it once and leave it running.

Improve the web interface wherever meaningful.

Investigate:
- Device overview.
- Device health indicators.
- Last successful check-in.
- Last successful update.
- Pending updates.
- Failed updates.
- Application versions.
- Device configuration.
- App sets.
- Patch source management.
- Settings.
- Logs.
- Diagnostics.
- Error messages.
- Mobile usability.
- Configuration persistence.

The dashboard should immediately communicate:

1. Which TVs are configured.
2. Which TVs are healthy.
3. Which TVs have pending updates.
4. Which TVs have failed updates.
5. Whether any intervention is required.

Make the reason for an unsuccessful update understandable without requiring me to manually inspect server logs.

Improve confusing workflows and remove unnecessary complexity.

Do not introduce unnecessary interface elements or configuration options.

# PHASE 6: LONG-TERM RELIABILITY

Think about what happens when the application runs unattended for weeks or months.

Investigate:
- Server restarts.
- Agent restarts.
- TV reboots.
- Extended offline periods.
- GitHub API rate limits.
- APKMirror availability.
- FlareSolverr failures.
- Telegram API failures.
- Disk exhaustion.
- Cache growth.
- Partial downloads.
- Corrupted persisted state.
- Expired authentication tokens.
- Duplicate device identities.
- Scheduler overlap.
- Clock differences.
- Stale data.

Implement automatic recovery wherever practical.

Never silently discard important errors.

Never report success unless the operation has actually succeeded.

Preserve existing security guarantees, device authentication, APK verification, and integrity protections.

Do not weaken security to make automation easier.

# PHASE 7: TESTING AND REGRESSION PREVENTION

Every meaningful improvement must have appropriate tests.

First understand the existing testing infrastructure.

## Go server

Run:

- go test ./...
- go test -race ./...
- golangci-lint run

Add regression tests for discovered problems.

Test:
- Concurrent scheduler execution.
- Update lifecycle.
- State transitions.
- Notification deduplication.
- Notification recovery.
- Persistence.
- Interrupted workflows.
- Repeated retries.

## Android agent

Test:
- Check-in scheduling.
- Offline behavior.
- Reconnection.
- Repeated polling.
- Interrupted downloads.
- Installation failures.
- Successful installation reporting.
- Android-version-specific behavior where practical.

## Notification tests

These are mandatory:

1. Device offline for 6 days: zero notifications.
2. Device offline for 7 days: exactly one notification.
3. Device offline for 14 days: still exactly one notification.
4. Device reconnects after 14 days: no notification.
5. Device subsequently goes offline again: a new notification is permitted after 7 days.
6. Successful APK installation: zero Telegram notifications.
7. Failed installation: appropriate notification.
8. Server restart during an offline alert: no duplicate notification.
9. Repeated scheduler execution: no duplicate notification.

Use fake clocks and simulated devices rather than waiting actual days.

## Integration tests

Test complete update workflows.

Simulate:
- Multiple TVs.
- Devices going offline.
- Devices returning.
- Server restarts.
- Failed downloads.
- Failed installations.
- Successful installations.
- Repeated update discovery.
- Temporary external dependency failures.

Do not claim actual Android TV behavior has been verified if it has only been simulated.

## Web interface

Test important operator workflows, configuration persistence, error states, and different viewport sizes.

# PHASE 8: ENGINEERING STANDARDS

Throughout the project:

- Prefer maintainable solutions.
- Avoid unnecessary dependencies.
- Avoid unnecessary architectural rewrites.
- Preserve existing configuration compatibility.
- Preserve existing persistent data.
- Add regression tests for every meaningful bug fix.
- Review changes for race conditions.
- Avoid incomplete implementations.
- Keep documentation accurate.
- Do not weaken security.
- Do not introduce unnecessary complexity.

Do not change production deployment settings, secrets, or live persistent data without explicit authorization.

Do not deploy changes to live TVs.

Do not push changes or publish releases.

Work in the existing working copy and maintain recoverable Git commits as appropriate.

# PHASE 9: CONTINUOUS SELF-IMPROVEMENT LOOP

This is an ongoing engineering assignment.

On every iteration:

1. Inspect the current Git state.
2. Read the existing improvement log.
3. Review previously completed work.
4. Identify the highest-value outstanding improvement.
5. Investigate the actual implementation.
6. Implement the improvement.
7. Add or update tests.
8. Run appropriate tests.
9. Fix regressions.
10. Review the resulting diff.
11. Update the persistent improvement log.

Maintain IMPROVEMENT_LOG.md in the repository.

Record:
- Problems discovered.
- Improvements implemented.
- Files changed.
- Tests executed.
- Test results.
- Outstanding problems.
- Known limitations.
- Next priorities.

Keep a distinction between:
- Completed and verified.
- Implemented but not fully verified.
- Still outstanding.
- Blocked.

Do not repeatedly revisit completed work without evidence of a regression.

Do not make cosmetic changes just to demonstrate activity.

Prioritize meaningful improvements.

Once the major improvements have been implemented, perform independent reviews of your own changes.

Look for:
- Regressions.
- Unhandled edge cases.
- Incorrect assumptions.
- New race conditions.
- Inconsistent state.
- Missing tests.
- Unnecessary complexity.
- Security weaknesses.

Continue improving until the remaining work is genuinely low-value, blocked, or requires physical hardware or human authorization.

# DEFINITION OF SUCCESS

The final application should:

1. Automatically discover and build relevant patched APKs.
2. Automatically deliver updates to configured TVs.
3. Automatically install updates.
4. Verify installation success.
5. Recover from temporary failures.
6. Maintain accurate state across server and agent restarts.
7. Avoid unnecessary downloads, builds, and installations.
8. Send no Telegram messages for successful installations.
9. Send no Telegram messages for routine activity.
10. Alert only after a TV has missed check-ins for 7 days.
11. Send only one notification for a persistent offline condition.
12. Silently handle device recovery.
13. Continue notifying about genuine actionable failures.
14. Provide a clear and useful dashboard.
15. Have meaningful automated regression and integration tests.
16. Preserve all existing security guarantees.

The ultimate objective is to be able to leave this application running for weeks without having to intervene in routine operations or dismiss unnecessary Telegram notifications.

Do not confuse a quiet system with a reliable system. Both are required.

When all achievable objectives have been implemented, tested, and independently reviewed, report:

LOOP_COMPLETE

Provide a concise final report containing:
- Improvements completed.
- Major bugs discovered and fixed.
- Telegram behavior changes.
- Testing performed and results.
- Outstanding issues.
- Anything requiring physical TV testing.
- Remaining recommendations.

Never claim an improvement is verified if it has not actually been tested.

**Start by inspecting the repository and immediately begin the highest-priority improvements.**
