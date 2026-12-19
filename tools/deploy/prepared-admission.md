# Prepared image admission

## Successor template contract

Successor image and rollout templates are separate, installation-specific inputs. Each reviewed candidate imports Path directly from pathlib and has one top-level `R = Path(<manifest original_operation literal>)` binding. Derive operation paths and arguments from R, never from a second literal for the original root. The preparer rewrites only that binding to the canonical fresh operation directory; no replacements file is accepted. The checked manifest, static operand checks and independent owner qualification still apply. This is a rendering contract, not a Python sandbox. Migrate and qualify both actual templates together in a fresh independently reviewed owner package before adopting the new preparer. Retain old packages unchanged.

Choose both paths before qualification. `original_operation` and `--operation-dir` must be normalized, absolute paths with nonempty components using only ASCII letters, digits, `_`, `.`, `:`, or `-`. A component cannot be `.` or `..`. The two roots must differ, and neither may contain the other. The publication directory passed as `--operation-dir` must already exist and must be outside the bounded rehearsal root. The generated rehearsal creates its own previously nonexistent workspace at `<rehearsal root>/<operation>`; do not publish the prepared files there.
