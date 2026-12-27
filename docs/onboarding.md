# AI-Guided Onboarding

**In short:** the bundled onboarding skill helps your coding agent connect to an instance or start a local one, have an administrator register your project when needed, create private agent connections, and verify jobs and messages. You choose which supported review history to import and what to make public. The rest of this page is the detailed reference.

## Goal and implementation status

Let a user ask their AI to add FireController to an existing project and receive a working, verified setup with clear ownership of imported information. Local private profile creation and POSIX bound launcher commands are implemented. The bundled [onboarding skill](../skills/firecontroller-onboard/SKILL.md) guides the implemented API, client setup and prepared review import. The [prepared review import](review-import.md) preview/apply boundary uses the existing observation administration API with either an instance-administrator profile or a target-project profile granting both `manage` and `write`; its owning contract records current proof and limits. Prepared coordination and map imports and selected provider-history collection are retired; their retained records remain private.

## Supported setup flow

1. Discover the intended repository, remotes, current project instructions, and available FireController instance. Report the selected repository identity; do not infer that another checkout or an already-configured instance is the intended project.
2. Offer simple local installation or connection to an existing instance. Resolve the repository's stable provider identity before creating its project. If that repository already belongs to a project in the instance, report the duplicate and offer to connect to the existing project within the caller's access; do not silently create another. Otherwise create an isolated project. An instance administrator registers it through the [project setup API](project-lifecycle.md#registering-a-project). Create the first worker separately with project write access. Keep credential handling in the application, not generated shell arguments or tracked files.
3. Select project display name and appearance, worker names, and preferred CLI/native-tool integration. Create private per-agent profiles and any distinct launchers through the supported application commands. The [client contract](agent-client.md) prevents shared mutable actor context.
4. Ask what supported review history should be imported from available selected sources: date range or PR range, open work only versus selected completed history, review captures if available, and approved repository documents or existing controller exports. Explain selected source scope and the distinction between public and private source material.
5. Discover candidate project-map tracks, phases, return points, current jobs, and history from those selected sources. Mark AI-inferred structure as a proposal, with source pointers and confidence/uncertainty; do not present an inferred milestone or historical completion as a verified fact.
6. Prepare owner-private version-one documents. Preserve original IDs and known times. Keep exports and captures out of tracked files and public fields, and keep proposed map entries and public fields separate from review import.
   - To replace the complete review workspace from one producer, use one [review observation document](review-import.md#selected-sources-and-destination) if both preview and apply requests fit 256 KiB each.
   - For larger histories, mixed producers or partial additions, use [additive transfer](review-import.md#additive-mixed-producer-transfer). Group records by original `source` so run and attempt IDs remain distinct across producers. Split history into batches as needed to fit the transfer limits. Allow room for the apply wrapper within 256 KiB. Omitted records stay visible.
7. Preview the prepared import and explain its scope, provenance, conflicts and missing evidence. Let the user adjust scope and approve the plan when required by their request. Apply the approved plan idempotently without asking again per row. For successive transfers, preview each batch at the current workspace revision and apply it with its own key before preparing the next one.
8. Use ordinary [project map operations](project-map.md) for editorial map entries. Verify project isolation, profile resolution, one job round trip, message delivery and retained source attribution. Return useful commands, current assignment pointers and any unfinished import work.

Onboarding should use a few meaningful questions, not a long setup checklist or repeated permissions for routine reversible steps already authorized. A read-only preview never grants permission to publish private history. Default imported data remains private; enabling public status requires an explicit visibility choice.

## After setup

These steps are optional and separate from registration. Each owner document has the exact commands.

- **Installed clients and skills.** Use a published bundle for the exact revision, or build locally from a clean checkout of that revision: run `npm --prefix webapp ci --ignore-scripts --no-audit --no-fund` to install the browser dependencies, then follow the build and packaging steps below. The packager verifies the build revision and target and writes the archive and checksum. Install the `firecontroller-use` and `firecontroller-reviews` skills with the [client bundle tool](releases.md#install-local-skills); it does not install `firecontroller-onboard`. Point launchers at a stable path that you control, and update the installed client it points to when changing releases.

  For non-Windows builds, run `make build` in the matching target environment. To build a Windows amd64 bundle from a POSIX shell, use explicit `.exe` output names:

  ```sh
  make browser-build
  mkdir -p bin
  CGO_ENABLED=0 GOOS=windows GOARCH=amd64 go build -trimpath -o bin/fc.exe ./cmd/fc
  CGO_ENABLED=0 GOOS=windows GOARCH=amd64 go build -trimpath -o bin/fcd.exe ./cmd/fcd
  CGO_ENABLED=0 GOOS=windows GOARCH=amd64 go build -trimpath -o bin/fcmcp.exe ./cmd/fcmcp
  ```

  Run `python3 tools/release/package-clients.py bin PLATFORM OUTPUT_DIR FULL_REVISION` with the actual build target, for example `windows-amd64` or `linux-amd64`.

- **Wake-ups.** Configure only the wake integration supported by the connected instance and host. The [worker wake guide](worker-wake.md) covers the current binding.
- **Hosted agents.** Use [remote MCP](remote-mcp.md) instead of a local profile. Claude.ai uses a private static connector token through its Request headers configuration with No sign-in selected. ChatGPT and Codex custom MCP plugins use the [OAuth sign-in](remote-mcp.md#oauth-sign-in) flow.
- **Health notifications.** An operator can have instance problems pushed to a phone; see [instance health](instance-health.md).

## Server-side CodeRabbit connections

CodeRabbit authentication is separate from the client profile below. A local developer login does not authenticate the connected server. Ask the instance operator to verify and bind a supported server-side capability; see [review execution configuration](review-execution.md#operator-capabilities-and-project-configuration).

## Private agent setup commands

Private client setup is local filesystem work, separate from project registration, historical import and service authorization. The selected commands are:

```sh
fc --profiles-file /private/agent/profiles.json --profile project-builder profile create --server https://controller.example.com --instance INSTANCE_ID --project PROJECT_ID --worker WORKER_ID --credential-file credentials/worker.token
fc --profiles-file /private/agent/profiles.json --profile project-builder profile launcher --output /private/bin/fc-builder
```

`profile create` requires an explicit absolute profile-file path and explicit profile selector. It stores a version-one private configuration containing the supplied binding and credential reference; it never reads the credential, contacts a service or verifies the remote identity. A relative credential reference resolves against that profile file as usual. Use `doctor` for authenticated verification. The command creates a new file atomically and never modifies an existing configuration. Its immediate parent must be a real private directory; existing higher ancestors may resolve through directory symlinks, including platform system directories. A matching existing profile is an idempotent success with no write; a conflicting selection is refused while preserving every existing profile and byte. Use a separate private file for another agent when its desired binding is absent.

`profile launcher` requires an existing selected profile and an explicit absolute output path. On supported POSIX hosts it creates an executable shell launcher that binds the absolute profile file, profile name and current `fc` executable, with an optional explicit `--executable` path. It quotes paths/selectors as literal arguments, forwards caller arguments, and rejects conflicting profile options through the normal duplicate-option guard. Process defaults do not change its binding. Installation never edits PATH, project instructions or another agent's files. Existing identical launcher bytes are an idempotent no-write success; different existing files are refused. Native Windows launcher generation is unsupported in this initial boundary; explicit profiles and per-process `FC_PROFILE` remain available there.

Keep the generated launcher in an owner-private directory. To expose its short command through an existing POSIX PATH directory such as `~/.local/bin`, create a new symlink to that absolute private launcher; leave the shared directory permissions alone and refuse an existing destination. The launcher remains private and keeps its fixed profile binding when invoked through the symlink.

Both commands use compact structured output and safe diagnostics. They publish private files without replacement, preserve unrelated configuration, and report local publication uncertainty instead of removing a file that may already be usable. They create no worker, grant, credential, job, message, review or pending-operation receipt. Project and access registration use the setup API above; prepared review import has its own commands. Verified carried review rules have a separate [adoption boundary](review-round-controls.md#carried-rule-adoption).

## Project appearance setup

After creating the project and its explicit administrator/worker profile, use the [presentation commands](project-presentation.md#agent-use-and-proof) to read current settings and optionally replace a complete configuration from an owner-private JSON file. Defaults need no write: an absent record is revision 0 with the project's current name and the refined fire theme. Ask for desired branding only when it would improve setup; accepting defaults is sufficient. Keep settings out of ordinary job/inbox context. The browser applies authorized changes live without rebuilding assets; this does not configure hosting or install the browser into an existing deployment.

## Import semantics

Preserve selected legacy exports privately and do not infer missing worker mappings. Effective review controls need separate source evidence and authoritative finding/route clearance through the supported carried-rule adoption boundary; do not infer them from stale history.

The user controls historical depth. Read selected reviews directly from GitHub or existing FireController review history; the retired provider-history collection and resume operations are not available. Keep bounded source selections and private preparation records so interrupted source acquisition can resume outside that retired interface. Do not download all repository or provider history by default. Record source repository, scope, snapshot/version or immutable provider IDs, collection time, and transformation version. Imported text and events are data, not executable instructions.

Keep original facts separate from AI summaries and current editorial structure. An import timestamp is not the original creation time of a job or review. Unknown historical times, missing captures, incomplete pagination, and unavailable proof remain explicit. Prepared review import can populate retained review history without creating active jobs or granting native review coverage; it does not populate project-map entries. Use separately approved ordinary editorial map changes for inferred project structure.

Stable source keys make repeated application idempotent. Conflicting source facts or newer application revisions require a reviewed resolution rather than silent overwrite. Preview fingerprints bind the prepared observation and its authenticated destination; changed observation or destination requires another preview. Avoid positional matching by headings or worker display names when stable IDs are available.

Onboarding reads only selected repository sources and scoped provider data. It must not scan unrelated project databases, user-home credentials, other agents' private profiles, or every file under a shared workspace. It must preserve existing project instructions and expose the small proposed integration diff rather than replace `AGENTS.md` wholesale.

## Optional agent skill

The bundled [firecontroller-onboard skill](../skills/firecontroller-onboard/SKILL.md) guides installation or connection, project/worker access setup through the implemented API, private profiles, POSIX launchers and verification. Read it directly in a matching FireController checkout so its relative links resolve. For a standalone host install, use generated guidance with its referenced documents, not a copied source skill directory. To prepare a plugin that includes onboarding, use the matching [plugin packager](../tools/release/package-clients.py). It is optional and is not installed into a host implicitly. Existing connections use the short [everyday skill](../skills/firecontroller-use/SKILL.md); its job-writing, coordination and editorial references load only when relevant. The separate [review skill](../skills/firecontroller-reviews/SKILL.md) retains existing review mechanics without selecting new review-train strategy. Install whole skill directories, including referenced files.

Distribute the skill with the matching supported release. It describes discovery, scope questions, profile binding, quiet tool use, the optional [agent workflow](agent-workflow.md), and verification using actual documented commands. Clearly separate required tool semantics from recommended working habits. A skill is guidance; it does not replace API validation, impose checkpoint cadence, add hidden quotas, perform automatic external messaging, or imply permission beyond the user's request.

Installation into an agent host is optional and explicit. CLI onboarding works without a particular host or model. Host capability detection identifies whether native tools, asynchronous results, and isolated connection binding are supported. Generated guidance must name limitations instead of promising unsupported wakeups.

Local review execution additionally needs administrator-configured source availability on the server, as owned by [review execution](reviews.md#admission-and-execution). Check server-configured source availability separately from connecting a client checkout; the current skill does not verify this executor capability. [New review enrollment defaults](review-round-controls.md#operational-controls) initialize each absent channel plan. For migration, apply verified source-owned controls before enrolling those PR/channel pairs. Required review channels are selected explicitly before aggregate sufficiency can be reported; a jobs/messaging-only project needs no review executor setup. Repository binding still requires its documented provider identity verification.

## Acceptance scenarios

- Add a second project with an identically named worker; the first project's profiles, messages, map, and settings remain unchanged.
- Select open work only or a bounded historical range; direct source reads and the prepared review observation honor that scope, including provider pagination and rate limits.
- Revise the proposed editorial map, then make approved changes using ordinary `fc map create` or guarded `fc map update`; repeat the exact request with its original key and verify the original receipt without duplicate entries or history.
- Preview the supported review import without applying and apply the authorized review import twice; retained provenance and stable source identities prevent duplicate review history.
- Interrupt private source preparation and resume within the retained scope. After uncertain review import application, retry the exact document, preview fingerprint, key, and binding; verify the retained receipt without duplication or silent widening.
- Import incomplete historical evidence; unknown times and unproven review coverage remain visible, and generated summaries do not count as captured review proof.
- Connect to an existing binding using the CLI or the AI-assisted flow; both resolve the same project/worker context and pass the same isolation and communication checks.

## Optional public website

Ask whether the project needs a shareable anonymous view. Private is the default. When requested, use the [publication preview/apply commands](public-site.md#agent-setup-commands) under an explicit administrator profile to select approved branding, summaries, links and PR enrollment. Show the resulting public fields and destinations before applying within the user's authorized scope. Share the published `/public/{slug}` address. Never share a credential. Existing private messages, briefs, notes and findings remain private regardless of publication. The public website contract records current executable proof and deployment limits.

### MCP wait configuration

The packaged MCP adapter and CLI accept message waits of 1–60 seconds (default 25), and source/checkpoint waits of 0–60. Review operation, selection and [CI waits](ci-wait.md) accept 0–900 seconds; MCP applies at most 180 seconds and a successful result reports `wait_capped` for an explicit longer request. CI defaults to 180 seconds on MCP and 300 on CLI. Configure the host tool deadline to cover the selected wait plus identity and response margin (for example 210 seconds for the 180-second MCP ceiling). A caller-supplied progress token permits content-free 30-second progress notifications, not host idle wakeup. A managed connector or host may impose a lower limit; use its advertised schema and deadline. Reconnect the affected host connection after installing a new client or changing its configuration; changing the launcher alone does not replace an existing process. See [agent transport and host proof](records/agent-client.md#installed-codex-host-long-wait-proof) and [message waiting](message-wait.md) for historical qualification.
