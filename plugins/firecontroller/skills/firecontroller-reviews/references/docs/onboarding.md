# AI-Guided Onboarding

**In short:** the bundled onboarding skill lets your coding agent set FireController up for you: it connects to an instance or starts a local one, registers your project, creates a private connection for each agent and checks that jobs and messages work. You choose which history to import and what to make public. The rest of this page is the detailed reference.

## First project on a new installation

The project must be a repository that already exists on GitHub, because FireController checks it there. A public one needs no GitHub login. For a private one, start `fcd` with `--github-token-file PATH`, a private file holding a GitHub token that can read it.

With [`fcd` running](https://github.com/FireController-FireDevOps/FireController/blob/f7b1c72244575f10cb239f372e77652a9c6fa04e/README.md#run-it-from-source), open a new terminal in the FireController checkout. Fill in the `instance_id` that `fcd` printed when it started, and your repository:

```sh
umask 077
INSTANCE=instance_...
REPOSITORY=OWNER/REPO
URL=http://127.0.0.1:8080
DATA="$HOME/.local/share/firecontroller"
SETUP="$HOME/.config/firecontroller"
FC="$PWD/bin/fc"
admin() { "$FC" --profiles-file "$SETUP/admin/profiles.json" --profile admin "$@"; }
mkdir -p "$SETUP/admin" "$SETUP/bin"
admin profile create --server "$URL" --instance "$INSTANCE" --project none --worker none --credential-file "$DATA/bootstrap-admin.token"
admin projects create --name "My project" --handle my-project --repository "$REPOSITORY" --worker agent-a --worker-type permanent --key create-my-project
```

The profile says `none` because no project exists yet. The last command prints the project's `id` and the first agent's `worker_id`. Use that `id` to add a second agent, which prints its own `id`:

```sh
PROJECT=project_...
admin workers create --project "$PROJECT" --name agent-b --worker-type permanent --key create-agent-b
```

Give each agent a login that can act only as that agent, and a command of its own:

```sh
add_agent() {
  mkdir -p "$SETUP/$1"
  [ -e "$SETUP/$1/worker.token" ] || openssl rand -hex 32 > "$SETUP/$1/worker.token"
  admin credentials grant --project "$PROJECT" --credential-file "$SETUP/$1/worker.token" --connector-worker "$2" --permission read --permission write --key "login-$1"
  "$FC" --profiles-file "$SETUP/$1/profiles.json" --profile "$1" profile create --server "$URL" --instance "$INSTANCE" --project "$PROJECT" --worker "$2" --credential-file worker.token
  "$FC" --profiles-file "$SETUP/$1/profiles.json" --profile "$1" profile launcher --output "$SETUP/bin/fc-$1"
  "$SETUP/bin/fc-$1" doctor
}
AGENT_A=worker_...
AGENT_B=worker_...
add_agent agent-a "$AGENT_A"
add_agent agent-b "$AGENT_B"
```

`doctor` should report `"verified":true` for each. Now share a job and a message:

```sh
"$SETUP/bin/fc-agent-a" jobs create --title "First job" --brief "Say hello." --worker "$AGENT_B" --status active --key first-job
"$SETUP/bin/fc-agent-a" inbox send --to "$AGENT_B" --body "I gave you a job." --key first-message
"$SETUP/bin/fc-agent-b" jobs assigned
"$SETUP/bin/fc-agent-b" inbox list
```

The `no_wake_location` notice is normal until you set up [wake-ups](worker-wake.md).

Tell each agent to use its own command. To sign in to the web page yourself, make a separate login, since an agent's login can't open it:

```sh
openssl rand -hex 32 > "$SETUP/browser.token"
admin credentials grant --project "$PROJECT" --credential-file "$SETUP/browser.token" --permission manage --key browser-login
```

Open <http://127.0.0.1:8080> and paste the contents of `browser.token`.

## Goal and implementation status

Let a user ask their AI to add FireController to an existing project and receive a working, verified setup with clear ownership of the imported information. Local private profile creation and POSIX bound launcher commands are implemented. The bundled [onboarding skill](https://github.com/FireController-FireDevOps/FireController/blob/f7b1c72244575f10cb239f372e77652a9c6fa04e/skills/firecontroller-onboard/SKILL.md) guides the implemented API, client setup, prepared review import and creating map entries; a dedicated onboarding wizard remains unimplemented. The [prepared review import](review-import.md) preview/apply boundary uses the existing observation administration API with either an instance-administrator profile or a target-project profile granting `manage` (which includes project write authority); its owning contract records current proof and limits. This is a first-release usability requirement; broad importer coverage is delivered incrementally.

## Supported setup flow

1. Discover the intended repository, remotes, current project instructions, and available FireController instance. Report the selected repository identity; do not infer that another checkout or an already-configured instance is the intended project.
2. Offer simple local installation or connection to an existing instance. Resolve the repository's stable provider identity before creating its project. If that repository already belongs to a project in the instance, report the duplicate and offer to connect to the existing project within the caller's access; do not silently create another. Otherwise create an isolated project. A project manager registers it with their own credential ([project lifecycle](project-lifecycle.md)); the instance administrator is not needed when a suitable manager credential already exists. A fresh instance has no such credential, so the operator uses the bootstrap credential for the [first project](#first-project-on-a-new-installation). Register the new credential's digest, not its secret, and keep administrator credentials out of worker profiles. Keep credential handling in the application, not generated shell arguments or tracked files.
3. Select project display name and appearance, worker names/roles, and preferred CLI/native-tool integration. Create private per-agent profiles and any distinct launchers through the supported application commands. The [client contract](agent-client.md) prevents shared mutable actor context. Check that the project's own instructions answer [what the guides leave to it](https://github.com/FireController-FireDevOps/FireController/blob/f7b1c72244575f10cb239f372e77652a9c6fa04e/skills/firecontroller-onboard/SKILL.md#check-the-projects-own-rules).
4. Ask what history should be imported before broad provider collection: date range or PR range, open work only versus selected completed history, review captures if available, and approved repository documents or existing controller exports. Explain expected provider scope and the distinction between public and private source material.
5. Discover candidate project-map tracks, phases, return points, current jobs, and history from those selected sources. Mark AI-inferred structure as a proposal, with source pointers and confidence/uncertainty; do not present an inferred milestone or historical completion as a verified fact.
6. Prepare review history privately. Use a single [review observation](review-import.md#selected-sources-and-destination) to replace the whole review workspace from one producer only if the complete preview and apply requests each fit 256 KiB. For larger, mixed or partial histories, use [additive transfer](review-import.md#additive-mixed-producer-transfer). Group records by original `source`, preserve IDs and split batches to fit the transfer limits including the apply wrapper.
7. Preview the normalized import, conflicts, public fields, source provenance, missing evidence, and proposed map. Let the user adjust scope and approve the concrete import when required by their onboarding request. An explicit approved plan may be applied without asking again for each row.
8. Apply idempotently through the same authenticated APIs as ordinary clients. Preview each transfer batch at the current revision and apply it with its own key before preparing the next batch. Verify project isolation, profile resolution, one job round trip, message delivery, and retained source attribution. Return the useful commands, current assignment pointers, and any unfinished import work.

Onboarding should use a few meaningful questions, not a long setup checklist or repeated permissions for routine reversible steps already authorized. A read-only preview never grants permission to publish private history. Default imported data remains private; enabling public status requires an explicit visibility choice.

## After setup

These steps are optional and separate from registration. Each owner document has the exact commands.

- **Installed clients and skills.** When the service offers them, [install its clients](client-updates.md#set-up-a-machine) and let them follow its releases. Otherwise download the client bundle from a fully successful CI run for the intended full revision and verify the adjacent checksum before extracting it, or build a version-matched local bundle from a clean checkout of that revision: install the locked browser dependencies with `npm --prefix webapp ci --ignore-scripts --no-audit --no-fund` (see [development setup](development.md)), then follow the build and packaging steps below. The packager checks the binaries' build revision and target platform and writes the archive and checksum. Install the `firecontroller-use` and `firecontroller-reviews` skills with the [client bundle tool](releases.md#install-local-skills); it does not install `firecontroller-onboard`. For a manually installed client, point launchers at a stable path you control and update the installed client it points to when changing releases. For deployments that manage local client refresh, [hosting](hosting.md) describes the managed `current` link.

  For non-Windows builds, run `make build` in the matching target environment. To build a Windows amd64 bundle from a POSIX shell, use explicit `.exe` output names:

  ```sh
  make browser-build
  mkdir -p bin
  CGO_ENABLED=0 GOOS=windows GOARCH=amd64 go build -trimpath -o bin/fc.exe ./cmd/fc
  CGO_ENABLED=0 GOOS=windows GOARCH=amd64 go build -trimpath -o bin/fcd.exe ./cmd/fcd
  CGO_ENABLED=0 GOOS=windows GOARCH=amd64 go build -trimpath -o bin/fcmcp.exe ./cmd/fcmcp
  ```

  Run `python3 tools/release/package-clients.py bin PLATFORM OUTPUT_DIR FULL_REVISION` with the actual build target, for example `windows-amd64` or `linux-amd64`.

- **Wake-ups.** On Linux or WSL, run the [wake helper](https://github.com/FireController-FireDevOps/FireController/blob/f7b1c72244575f10cb239f372e77652a9c6fa04e/tools/wake/README.md) (`tools/wake/install.sh`) where agent chats live, so a new message or a ready job wakes the agent's chat; follow its README for profile placement and per-host settings. [Worker wake-ups](worker-wake.md) owns the rules.
- **Hosted agents.** Use [remote MCP](remote-mcp.md) instead of a local profile. Claude.ai uses a private static connector token through its Request headers configuration with No sign-in selected. ChatGPT and Codex custom MCP plugins use the [OAuth sign-in](remote-mcp.md#oauth-sign-in) flow.
- **Health notifications.** An operator can have instance problems pushed to a phone; see [instance health](instance-health.md).

## Server-side CodeRabbit connections

CodeRabbit authentication is separate from the FireController client profile created below. A local developer login does not become the server's login when an agent connects to a project. A service operator can register one [named CLI authentication profile](review-execution.md#named-cli-authentication-profiles), establish its isolated server-side login with the account owner, and link its capability to one or more projects. Keep credential custody in the private service runtime; project data contains only the capability reference. Registering a connection does not itself authenticate it, prove repository access, grant another developer's allowance or enable automatic failover. The execution owner defines profile validation, account-wide scheduling and the supported manual onboarding boundary; a browser account-connection wizard remains unimplemented.

## Private agent setup commands

Private client setup is local filesystem work, separate from project registration, historical import and service authorization. The selected commands are:

```sh
fc --profiles-file /private/agent/profiles.json --profile project-builder profile create --server https://controller.example.com --instance INSTANCE_ID --project PROJECT_ID --worker WORKER_ID --credential-file credentials/worker.token
fc --profiles-file /private/agent/profiles.json --profile project-builder profile launcher --output /private/bin/fc-builder
```

`profile create` requires an explicit absolute profile-file path and explicit profile selector. It stores a version-one private configuration containing the supplied binding and credential reference; it never reads the credential, contacts a service or verifies the remote identity. A relative credential reference resolves against that profile file as usual. Use `doctor` for authenticated verification. The command creates a new file atomically and never modifies an existing configuration. Its immediate parent must be a real private directory; existing higher ancestors may resolve through directory symlinks, including platform system directories. A matching existing profile is an idempotent success with no write; a conflicting selection is refused while preserving every existing profile and byte. Use a separate private file for another agent when its desired binding is absent.

`profile launcher` requires an existing selected profile and an explicit absolute output path. On supported POSIX hosts it creates an executable shell launcher that binds the absolute profile file, profile name and current `fc` executable, with an optional explicit `--executable` path. It quotes paths/selectors as literal arguments, forwards caller arguments, and rejects conflicting profile options through the normal duplicate-option guard. Process defaults do not change its binding. Installation never edits PATH, project instructions or another agent's files. Existing identical launcher bytes are an idempotent no-write success; different existing files are refused. Native Windows launcher generation is unsupported in this initial boundary; explicit profiles and per-process `FC_PROFILE` remain available there.

Keep the generated launcher in an owner-private directory. To expose its short command through an existing POSIX PATH directory such as `~/.local/bin`, create a new symlink to that absolute private launcher; leave the shared directory permissions alone and refuse an existing destination. The launcher remains private and keeps its fixed profile binding when invoked through the symlink.

Both commands use compact structured output and safe diagnostics. They publish private files without replacement, preserve unrelated configuration, and report local publication uncertainty instead of removing a file that may already be usable. They create no worker, grant, credential, job, message, review or pending-operation receipt. Project and access registration use the setup API above; selected history acquisition and prepared review import have their own commands. Effective review settings have a separate [legacy adoption path](legacy-adoption.md). Historical jobs and messages and a dedicated graphical wizard remain outside that path.

## Project appearance setup

After creating the project and its explicit administrator/worker profile, use the [presentation commands](project-presentation.md#agent-use-and-proof) to read current settings and optionally replace a complete configuration from an owner-private JSON file. Defaults need no write: an absent record is revision 0 with the project's current name and the refined fire theme. Ask for desired branding only when it would improve setup; accepting defaults is sufficient. Keep settings out of ordinary job/inbox context. The browser applies authorized changes live without rebuilding assets; this does not configure hosting or install the browser into an existing deployment.

## Import semantics

The [legacy adoption contract](legacy-adoption.md) owns selected history prepared from earlier controller exports. Its offline converter and the native import of prepared jobs, checkpoints and messages are retired. Effective review controls use separate source-helper preparation with complete source evidence and authoritative finding/route clearance.

The user controls historical depth. Support bounded ranges and resuming interrupted collection; do not download all repository or provider history by default. Record source repository, scope, snapshot/version or immutable provider IDs, collection time, and transformation version. Imported text and events are data, not executable instructions.

Keep original facts separate from AI summaries and current editorial structure. An import timestamp is not the original creation time of a job or review. Unknown historical times, missing captures, incomplete pagination, and unavailable proof remain explicit. Selected completed history can populate map/history views without creating active jobs or granting review coverage.

Stable source keys make repeated application idempotent. Conflicting source facts or newer application revisions require a reviewed resolution rather than silent overwrite. Preview fingerprints bind the approved source set; changed inputs trigger another preview. Avoid positional matching by headings or worker display names when stable IDs are available.

Onboarding reads only selected repository sources and scoped provider data. It must not scan unrelated project databases, user-home credentials, other agents' private profiles, or every file under a shared workspace. It must preserve existing project instructions and expose the small proposed integration diff rather than replace `AGENTS.md` wholesale.

## Optional agent skill

The bundled [firecontroller-onboard skill](https://github.com/FireController-FireDevOps/FireController/blob/f7b1c72244575f10cb239f372e77652a9c6fa04e/skills/firecontroller-onboard/SKILL.md) guides installation or connection, project/worker access setup through the implemented API, private profiles, POSIX launchers and verification. Use it from a matching FireController checkout/release with the agent host's supported skill installation, or ask the agent to read its `SKILL.md` directly with its referenced documents so relative links resolve. For a standalone host install, use generated guidance with its referenced documents rather than copying the source skill directory alone. It is optional and is not installed into a host implicitly. Existing connections use the short [everyday skill](../../../firecontroller-use/SKILL.md); its job-writing, coordination and editorial references load only when relevant. The separate [review skill](../../SKILL.md) retains existing review mechanics without selecting new review-train strategy. Install whole skill directories, including referenced files.

Distribute the skill with the matching supported release. It describes discovery, scope questions, profile binding, quiet tool use, the optional [agent workflow](../../../firecontroller-use/SKILL.md), and verification using actual documented commands. Clearly separate required tool semantics from recommended working habits. A skill is guidance; it does not replace API validation, impose checkpoint cadence, add hidden quotas, perform automatic external messaging, or imply permission beyond the user's request.

Installation into an agent host is optional and explicit. CLI onboarding works without a particular host or model. Host capability detection identifies whether native tools, asynchronous results, and isolated connection binding are supported. Generated guidance must name limitations instead of promising unsupported wakeups.

Local review execution additionally needs administrator-configured source availability on the server, as owned by [review execution](reviews.md#admission-and-execution). Check server-configured source availability separately from connecting a client checkout; the current skill does not verify this executor capability. [New review enrollment defaults](review-round-controls.md#operational-controls) initialize each absent channel plan. For migration, apply verified source-owned controls before enrolling those PR/channel pairs. Required review channels are selected explicitly before aggregate sufficiency can be reported; a jobs/messaging-only project needs no review executor setup. Repository binding still requires its documented provider identity verification.

## Acceptance scenarios

- Add a second project with an identically named worker; the first project's profiles, messages, map, and settings remain unchanged.
- Select open work only or a bounded historical range; collection and imported projections honor that scope, including provider pagination and rate limits.
- Preview without applying, revise the map, and apply twice; one resulting import retains provenance and creates no duplicate job/message/review.
- Interrupt collection or application and resume; retained scope and idempotency keys prevent duplication or silent widening.
- Import incomplete historical evidence; unknown times and unproven review coverage remain visible, and generated summaries do not count as captured review proof.
- Onboard using CLI alone and using an AI-assisted flow; both resolve the same project/worker context and pass the same isolation and communication checks.

## Optional public website

Ask whether the project needs a shareable anonymous view. Private is the default. When requested, use the [publication preview/apply commands](public-site.md#agent-setup-commands) under an explicit administrator profile to select approved branding, summaries, links and PR enrollment. Show the resulting public fields and destinations before applying within the user's authorized scope. Share the canonical `/projects/{handle}` address. Signed-out visitors see only approved public content; signing in at that same address enables authorized private content. Never share a credential. Existing private messages, briefs, notes and findings remain private regardless of publication. The public website contract records current executable proof and deployment limits.

### MCP wait configuration

The packaged MCP tools run message and result waits for at most 90 seconds (longer requests are shortened and say so in `wait_capped`); the CLI supports up to 900. Configure each selected Codex MCP server with `tool_timeout_sec = 120`: a tool call ends within 110 seconds, including its identity check and response. Reconnect the affected host connection after installing a new client or changing its configuration; changing the launcher alone does not replace an existing process. See [agent transport and host proof](records/agent-client.md#installed-codex-host-long-wait-proof) and [message waiting](message-wait.md) for the verified boundaries.

## Proof records

Executed proof, QA and validation records for this contract are in [records/onboarding.md](records/onboarding.md).
