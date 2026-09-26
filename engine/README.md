# Dhruva engine

Use one engine per delivery target. The module uses only the Go standard
library. The Maitri service imports it through a local replace directive.

## Integration

1. Define an immutable, comparable change with `ID()` and `Actor()`.
2. Implement `Store` for durable snapshots. Treat saved snapshots as read-only.
3. Implement `Adapter` to validate requests, stage an allowed change and
   publish a specific revision. Stage and publish must tolerate retries.
4. Call `Open`, then use `Submit` and `Decide` for the approval workflow.
   Authenticate the caller before accepting decisions or link changes.
   Reserve `ApplyApproved` for trusted, pre-approved changes.
5. Call `SetLink` when connectivity changes and `Retry` periodically.
   Report the delivered revision through the outcome action of `Decide`.

The engine holds one pending revision. Requests can share that revision.
The Maitri adapter refuses a conflicting approval until delivery succeeds.
The request stays pending for a later approval attempt.

Use one process per store. A Git commit and a state file update are separate
operations. If a save fails after staging, retry with the same request and
approver. Publication errors appear in `Snapshot().LastError`.

Run checks from this directory.

```sh
go test -race ./...
go vet ./...
(cd ../deploy/k8s && go test -race ./... && go vet ./...)
```

## Maitri service

Build the whole package with `go build .` from `deploy/k8s`.
[main.go](../deploy/k8s/main.go) handles HTTP, approval tokens, JSON storage
and the retry timer. [git_adapter.go](../deploy/k8s/git_adapter.go) checks
the demo role and capability, edits the schedule patch and publishes Git
revisions.

## Engine API

- `Submit(change)` returns the record and a creation flag. Reusing an ID
  with different input returns `ErrConflict`.
- `Decide(id, "approve", Decision{ApprovedBy: actor})` stages the change.
  Use `"reject"` with a reason to decline a pending request.
- `SetLink(true)` attempts delivery. `Retry()` repeats a pending delivery
  while the link is up.
- `Decide(id, "outcome", decision)` records a station report. Supply the
  revision, reporter and status (`confirmed` or `failed`). Include a reason
  for failure. Delivery alone does not confirm station reconciliation.
- `Snapshot()` returns a copy of the delivery state, requests and audit events.
