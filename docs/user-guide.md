# FFUUZZ User Guide

- [Start and configure](#start-and-configure)
- [Collect HTTP traffic](#collect-http-traffic)
- [Run a campaign](#run-a-campaign)
- [Inspect findings](#inspect-findings)
- [Batch LLM analysis](#batch-llm-analysis)
- [Local AI](#local-ai)
- [Autopilot](#autopilot)
- [CLI and API reference](#cli-and-api-reference)

## Start and configure

Open the packaged FFUUZZ app on Apple Silicon macOS 14 or later. It starts its
own local PostgreSQL and opens the workspace. For a source build, follow the
[README quick start](../README.md#quick-start) and open
`http://localhost:8081/ui/` with the default settings.

Opening the app again returns to its current window. To launch with an explicit
`--profile-dir`, close the running FFUUZZ first. If another instance is found,
the new launch explains this and exits after you dismiss the message; it does
not switch the running workspace to a different profile.

Use **Settings** to edit supported settings. Save and restart to apply
startup settings. If a saved value differs from the running value, check whether
an environment variable or CLI flag overrides it. See the
[configuration reference](../specs/infrastructure/config.md) and
[.env example](../.env.example) for individual options.

The header's status control shows activity observed in open workspaces. Open it
for activity links and server connection information. **No activity observed**
means that this view has no reported activity; other background work may still
be running. Connection or update failures remain explicit.

## Collect HTTP traffic

Use **Traffic capture** in the HTTP header to choose a collection method. All four
methods stay visible; the selected workspace has a soft plum accent. Collect and
test traffic only from targets you are authorized to test.

- **Test browser.** Select **Browser**.
  Enter the target URL and allowed origins, then choose **Open browser and start
  recording**. On supported macOS systems, FFUUZZ opens an isolated profile in
  an installed Google Chrome. Browse the target and perform the actions you
  want to record. Choose **Stop recording and close browser** in FFUUZZ and
  wait for saving to finish. When recording HTTPS, Chrome may warn about the
  startup flag that lets the temporary profile accept the capture proxy's
  certificates. System proxy and CA settings do not need to change.
  See [browser capture](../specs/domains/manual-browser-capture.md).
- **Crawling.** Select **Crawl**.
  Set the target URL, allowed scope and request limits, then choose **Start
  crawl**. Use HTTP mode for ordinary links and browser mode for JavaScript-driven
  pages. On macOS, automatic detection accepts installed Google Chrome only after
  checking its publisher signature and compatibility. To use your own trusted
  Chrome/Chromium, set `FFUUZZ_CHROME_PATH` to its absolute executable path before
  startup; its publisher is not verified. Other platforms retain Chrome/Chromium
  detection through `PATH`, also without publisher verification. The override
  applies to crawling; manual browser capture still requires verified Chrome.
  Follow the crawl status and open its saved recordings. See
  [crawl behavior](../specs/contracts/api-engine.md#crawl-acceptance).
- **HAR or OpenAPI import.** Select **Import**, then **Choose file**. Choose a
  HAR to load requests captured elsewhere, or OpenAPI 3.0/3.1 or Swagger 2.0 to
  generate request examples from an API description. HAR requests are imported
  as independent examples. For OpenAPI, use **Base URL override** if the spec
  points to another environment. Generated responses are examples. The campaign
  measures a fresh baseline against the target. Review the source file for
  credentials before importing or sharing it. Selecting the file detects its
  format; **Import** submits it. The result shows imported, skipped,
  failed and filtered counts and stays visible until an explicit reset.
- **Main proxy.** Select **Proxy**. Point your test client at `127.0.0.1:8080` with the default
  server settings. For HTTPS interception, trust the instance's public CA
  certificate in the test client, typically `certs/ca.pem` for a source install
  with disk certificates. See [certificate generation](../specs/architecture/security-model.md#root-ca-and-certificate-generation).

The saved requests appear in **Saved requests**, available in the header and
from each collection workspace. Choose **Autopilot** to define a task, select
inputs and scope, and approve its plan; choose **Set up a campaign** to configure a
campaign yourself. Opening either mode does not start testing. Independent requests
are tested separately. Use a scenario only when its requests form a deliberate,
ordered sequence. If an older recording has an unspecified purpose, select its
purpose before starting a campaign.

## Run a campaign

1. From **Saved requests**, choose **Set up a campaign** and select the saved inputs. Confirm the target, limits and mutation and detection settings in the wizard.
2. Create the campaign, or select **Create and Start** to begin after creation. Watch progress in **Execution** and review earlier runs in **Runs**.
3. Use **Stop** to request cancellation. Wait for the current run's status to settle before treating it as stopped.

The recording picker in campaign setup and Autopilot searches the currently
loaded recordings by ID, host, path or source. Its counts show that scope; use
**Load more recordings** to extend it. Filtering keeps previously selected
recordings selected, including choices hidden by the current search.

In the campaign wizard, return to an already visited step or use an **Edit**
button in Review to change its settings. A change invalidates the old review;
FFUUZZ validates the configuration again before creation. Navigating to another
page in FFUUZZ asks for confirmation before discarding an edited draft.
Leaving an already submitted command does not cancel its server-side work or
change the identity used to check/retry it.

The saved campaign editor also asks before navigating away with an edited draft.
Moving between its sections keeps your changes. Leaving does not cancel a save already
sent to the server. If that save finishes while the confirmation is open, you
still choose whether to stay or leave; further edits after staying are protected
again.

Draft warnings cover navigation within FFUUZZ and browser refresh or page
closure where the browser supports them. Drafts are held in memory and are not
autosaved. Save needed edits before reloading or quitting the macOS app; do not
rely on a draft prompt when closing the app.

See the [mutation operators](../specs/domains/fuzzing-engine/mutate.md),
[anomaly detectors](../specs/domains/anomaly-detection.md) and
[campaign controls](../specs/contracts/api-engine.md#commands-and-observations)
for the detailed rules and settings.

## Inspect findings

Open **Findings**, filter by type or status, and select a finding to see the
request, observed behavior and available evidence. Use **Reproduce (3 runs)**
when available to check whether the behavior repeats. A confirmed finding means
the tool reproduced the observation. Review its evidence to assess impact.

Global and campaign finding lists can also filter by severity, latest human
review and human priority. These filters apply to the complete saved set before
pagination. **Not reviewed** differs from an explicit **Unknown** review;
priority **0** is the lowest assigned priority, while **Not assigned** includes
unreviewed findings. Returning from a finding restores the list's filters and
page. The campaign Timeline retains its own page and shows all campaign findings
independently of the retained table filters.

The finding card shows formal confirmation, manual reproduction and the latest
human review separately. The evidence summary distinguishes measured live
controls/candidates from historical responses and unavailable trials. Expand
**Technical source and capture details** for schemas, original sources and
capture data. Missing controls and other evidence limitations stay visible.

An edited human-review draft asks for confirmation before navigating away from
the finding. Switching its workspace tabs preserves the draft without a warning. Leaving
does not cancel a review request already sent; check the saved review history
when its response is uncertain. Drafts remain in memory rather than browser storage.

### Export findings and campaign reports

**Export findings** downloads up to 50 matching findings per file. Each batch
reads the current saved selection; separate batches are not one immutable
snapshot. Changing the filters closes the previous export session. Start a new
export explicitly to download the new selection from its first batch.

**Export report** on an HTTP or gRPC campaign downloads one complete snapshot
of the selected sections. Campaign reports also support PDF.

While a report is being prepared, **Cancel export**, Escape or the dialog
backdrop cancels the pending export request and closes the dialog. This does
not stop a campaign or model task. Once the file reaches the browser's save or
download controls, use those controls to cancel saving it. Report options stay
available when the dialog is temporarily hidden for API authentication or a
campaign refresh; access changes still require fresh consent for raw artifacts.

## Batch LLM analysis

1. Configure [Local AI](#local-ai). On an HTTP campaign, open **Analysis**,
   choose **Batch jobs** if the view switcher is shown, then select
   **Batch LLM analyze**.
2. Use **Missing assessments only** to fill gaps or **Reanalyze selected findings**
   to request fresh model calls. Leaving **Finding IDs** blank selects eligible
   `UNCONFIRMED` findings. Enter IDs to select specific findings from this
   campaign, including other formal statuses. For **Reanalyze selected findings**,
   check the confirmation for new model calls before submitting.
3. Select **Create analysis job**. Follow progress, counts and item results in
   **Batch analysis jobs**. Reopen a saved job after leaving the page. Cancel an
   active job from its detail, or use **Retry unsuccessful items** on a finished
   job to create a separate retry.

If a submission response is lost, check saved jobs before starting a new
submission. API clients can use the [API submission details](#batch-llm-analysis-for-api-clients).

## Local AI

Open **Settings → Models**. On Apple Silicon macOS, select **Enable AI** and choose
**FFUUZZ engine (recommended)** and the listed Qwen model. Save and restart to
activate the profile. In **Models**, select an existing verified GGUF or choose
to download the reviewed assets. A prepared model loads when an AI action needs it.

For **External server**, supply a local or cloud OpenAI-compatible endpoint
and the exact model name. Start and manage a local server separately;
for a cloud provider, configure its API credentials. See the
[managed model guide](../specs/infrastructure/local-model-runtime.md) and
[advanced context settings](../specs/infrastructure/llm-providers.md#exact-native-context-preflight-and-bounded-terminal-reads).

## Autopilot

The Autopilot workspace is enabled by default. Use **Set up AI connection**
if you need to prepare a model. To turn off the workspace, set
`FFUUZZ_AUTOPILOT_ENABLED=false` in the server environment or `.env` and restart,
or start with `ffuuzz serve -autopilot-enabled=false`.

1. Open **Autopilot**, enter a **Task goal**, choose a **Model profile** and
   **Planning mode**, and review the budgets.
2. Choose **Create task**, then continue on the created task's card.
3. In **Inputs, scope and permissions**, select saved recordings and define the
   allowed origins, paths, methods and permissions for the intended work. Choose
   **Save inputs and scope**.
4. Choose **Prepare plan** and answer Planner's questions if requested.
5. Review the saved plan, scope and budgets, then choose **Start approved plan**.
   Unsaved scope edits are not included in that approval.

**Saved-data analysis** limits Recon to selected saved inputs and grants no HTTP
permissions. FFUUZZ prepares Reporter after analysis.

Enter allowed and excluded path prefixes one per line. A comma is part of the
path, so `/api/a,b` remains one prefix. HTTP methods can be separated by commas
or line breaks.

**Task team** shows one role portrait and a compact role list. Select a role to
inspect its details; **Follow activity** returns to automatic focus. Selecting
a role does not change the activity reported in the header or start work.

Planner's **Idle** label means it has no observed active interaction; other
roles may still be working. **Plan ready** describes a saved plan available
for review before Start. A role's **Ready** label does not mean the whole task
is complete. **Saved state** and **Saved: ...** identify retained observations
whose current activity is not confirmed.

If a role requests input, send answers to its questions. If prompted, confirm
that continuing may repeat earlier HTTP checks or reproductions, then choose the
button named for that role, such as **Continue Recon**.
Use **Stop task** to request cancellation. Reloading the page observes
the saved task. A server restart interrupts uncertain work and does not replay
it automatically. See the [Autopilot guide](../specs/domains/autopilot.md).

## CLI and API reference

- `ffuuzz serve` starts the server, proxy and web UI. Run `ffuuzz serve -h` for current flags.
- `ffuuzz proxy -port 8080 -out log.jsonl` runs a standalone recording proxy. `ffuuzz record -in log.jsonl` prints a JSON summary.
- See the [Control API contract](../specs/contracts/control-api.openapi.json) for routes and schemas, or the [backup and restore guide](backup-restore.md) to preserve a workspace.

### Batch LLM analysis for API clients

Submit `POST /api/v1/campaigns/{id}/analyze` with an `Idempotency-Key` and a
selection such as `{"mode":"missing"}`. HTTP `202` returns a job with `job_id`.
Read `GET /api/v1/analysis-jobs/{job_id}` for status and counts and
`GET /api/v1/analysis-jobs/{job_id}/items` for item results. If the submission
response is lost, check saved jobs or retry with the original key and body.
See the [Control API contract](../specs/contracts/control-api.openapi.json).
