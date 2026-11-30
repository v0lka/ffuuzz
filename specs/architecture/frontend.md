# Frontend state and navigation

## Overview

The embedded React SPA separates page and command ownership from display
components. This specification owns the current cross-page state, navigation
and presentation guarantees. The distribution decision remains in
[ADR-001](../decisions/001-go-monolith-embedded-spa.md).

## Interface language

The current product interface uses English for static labels, explanations,
confirmations and accessibility text. HTTP and gRPC use the same names for shared
concepts, including campaigns, runs and findings. User-provided text, captured
traffic, saved model output, API codes and identifiers retain their original
values. Native system dialogs and host-provided formatting may follow operating
system preferences. An application language selector is not currently available.

## Navigation and state ownership

Internal section links use React Router navigation and preserve the current query
parameters. Pages scroll to their hash target after the section becomes visible;
background data refreshes do not repeat that scroll. Keeping section entries in
router history lets unsaved-form guards also block browser Back/Forward.

Pages and command hooks retain their draft state, query subscriptions, command
identity and cancellation. Display components receive those values and handlers:
campaign header/activity/panels, the recordings table, settings fields, and the
endpoint row/menu have separate modules. Campaign report export remains mounted
while campaign data is temporarily unavailable. Hidden wizard steps and traffic
collection workspaces retain their existing mounted state. Config model fields,
wizard review and browser history have separate display functions under their
existing form/session owner.

`CampaignWizardReview.tsx` holds the wizard's review display and step labels;
the wizard retains its draft, validation and submission. `AutopilotScopeForm.tsx`
holds the existing scope form and its list parsers; `AutopilotForm.tsx` retains
task creation and re-exports the scope form for existing callers. These file
boundaries do not introduce additional state or command owners.

Model settings and browser session panels now live in `ConfigModelsSection.tsx`
and `BrowserCapturePanels.tsx`. The form draft and browser command/session owner
stay in their parent components; the existing recordings panel retains its own
query and pagination state when moved. Display contracts expose consumed values
and purpose-specific actions instead of whole query/mutation controllers.
Campaign and finding workspaces share manual tab-focus navigation: arrow keys,
Home and End move focus without selecting a tab or starting work.

## Finding list context

Finding investigation keeps list filters and pagination in the route query.
Global lists use their API filter names; campaign lists use `finding_`-prefixed
keys, and timelines retain `timeline_offset`. Row, action-dialog and timeline
links carry their exact source view back to the finding page. Returning restores
the saved page and focuses the source row/event. Finding pagination stops at the
API's one-million offset bound rather than wrapping to the first page.

## Campaign forms and command identity

The campaign wizard protects an edited, discardable draft on route/unload
navigation. Its parent creation owner distinguishes that draft from submitted,
accepted or unknown-outcome work. Successful creation navigates normally;
leaving a page does not cancel an accepted command. Previously visited steps and
review Edit actions retain fields but invalidate the old normalized review.
Returning to Review repeats local checks and server validation before submission.
Campaign and Autopilot input forms share a display-only recording picker; its
search is explicitly limited to loaded pages and never clears selected IDs.

The campaign editor uses the same route/unload warning mechanism. Its form owns
the raw draft and acknowledged baseline; the page owns save and navigation.
Background query refreshes do not acknowledge edits. A completed save does not
proceed a departure awaiting confirmation. Staying retains an acknowledged,
editable form, and later edits become dirty again. Configuration writes after
an acknowledgement use the revision returned by that config-write response.
If a legacy response omits this revision, a background refresh alone cannot
authorize later config changes. Reopening the editor, or explicitly saving a
config that already matches the current snapshot, can establish the current
baseline when that snapshot supplies a revision. Such a save does not post
the unchanged config.

## Autopilot input and stage presentation

Autopilot path-prefix fields split on line breaks and retain literal commas.
Their input and synchronization use the same parser mode; other list fields
retain comma/line separators.

Autopilot sections retain stable keyed identities when their stage changes their
reading order. Plan and saved effective scope precede approval; saved results
lead a completed task. Start still approves the exact saved plan/constraints,
independently of unsaved scope edits. Stop and its unknown-Start behavior remain
with the existing command owner.

## Observed activity and role portraits

The header has one activity control. Its details retain the server connection
check and links to observed work. It reads the existing health and collection
queries; mounted progress indicators and the Autopilot role panel publish their
existing presentation states through a local context. This adds no requests,
polling, commands or server-wide task discovery. Unmounting an observation removes
it from this view and never cancels the underlying work. An empty view says
"No activity observed", not that all background work has stopped. Read failures
and saved working states remain explicitly unavailable or historical.

The Autopilot panel retains one static portrait for the selected role and compact
markers with labels for its role list. Manual inspection remains independent of
the role reported in the header. The header's Autopilot sparkle animates only for
observed active work with available observation, and respects reduced motion.
Saved working role states display a saved label and never animate the portrait.
Planner displays `Idle` when its snapshot has no active turn, question, failure,
unknown work or task transition. A prepared plan belongs to the task's pre-Start
`Plan ready` header state; it does not keep Planner ready during child execution.
Saved idle snapshots remain labeled as saved, and an idle Planner alone does not
assert that the task or application is idle.
Planner timers and capture/crawl progress do not publish duplicate observations;
their task or collection presentation already owns that header entry.

## Finding evidence presentation

The finding summary distinguishes formal confirmation, an explicit manual
repeat and the latest human review. Its evidence summary counts only measured
live trials: responses with a status, timeouts or transport errors. Cancelled
and unreached trials remain retained details, not measurements. Historical
artifact responses are not presented as fresh controls. Missing controls,
minimization boundaries and substantive evidence limitations stay visible while
schema and capture-source details can be expanded separately.

## Draft warning boundary

An unsaved draft consists of form edits that have not been acknowledged by a
successful save. Route/unload warnings do not persist those edits. The shared
[UnsavedChangesWarning](../../web/src/components/UnsavedChangesWarning.tsx)
guards router departures and registers browser `beforeunload`; this is not a
separate guarantee for native application Quit. See the
[user guide](../../docs/user-guide.md) and
[desktop lifecycle](../infrastructure/desktop-runtime.md) for the respective
user workflow and host ownership.

## Related

- [Application boundaries](layers.md) — service and runtime ownership
- [Campaign management](../domains/campaign-management.md) — saved campaign and run lifecycle
- [Autopilot](../domains/autopilot.md) — task workflow and effective scope
- [Finding evidence](../contracts/finding-evidence.md) — evidence projection and limits
- [Contributor checks](../../docs/contributing.md#checks) — verification by change scope
