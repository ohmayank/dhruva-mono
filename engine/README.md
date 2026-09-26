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
