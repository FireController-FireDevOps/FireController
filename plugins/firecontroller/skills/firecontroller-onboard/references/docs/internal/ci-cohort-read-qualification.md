# Local qualification of CI cohort suite counts

To exercise the installed library's qualification logic without any provider
access or credentials, run `go run ./tools/ci-cohort-check`. The command takes
no selectors and only accepts built-in synthetic evidence. It prints one JSON
record containing a stable case and an independently moving case, each with
its five in-memory transport calls. A stable match here is not live CI evidence.
