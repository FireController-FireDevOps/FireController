# Local qualification of CI cohort observations

These provider-library routines compare evidence for a fixed cohort of two exact pull comparisons on the same repository and reader. Existing single-target CI reads, scheduler selection and the merge policy do not call the optional batched observer. The operator's existing read gate applies to every provider request; there is no new route, account selection, write or credential grant.

The optional path shares a first required-check and same-phase branch witness. A subsequent independent branch, result, required-check, Actions, and candidate recheck remains mandatory for every member. A paired suite count is only inventory consistency evidence; it is never a pass or permission to merge. Unknown, moving or incomplete evidence retains that distinction. Cross-target caches contain only validated immutable commit objects, not names, branches, PR metadata, CI status or admission.

Repository unit fixtures use injected round-trippers or loopback and synthetic records. Run:

```bash
go test ./internal/reviewprovider -run 'Test(CI|CIGate|Suite|GitHub)' -count=1
```

Compare each member with the existing sequential result before using any option outside local qualification. Count products may differ on conservative response-budget failure; passing fixtures do not establish actual provider request savings.

To exercise the installed library's qualification logic without any provider
access or credentials, run `go run ./tools/ci-cohort-check`. The command takes
no selectors and only accepts built-in synthetic evidence. It prints one JSON
record containing a stable case and an independently moving case, each with
its five in-memory transport calls. A stable match here is not live CI evidence.
