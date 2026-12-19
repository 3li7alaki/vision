---
name: vision
description: Photograph UI you built so a human can actually look at it. Use whenever you add or change a screen, component, widget, modal, empty state, error state or flow and nobody has seen it rendered; when asked to screenshot, capture, show, or get eyes on a UI change; and before calling any visual work done. Also use to read back the human's approvals and complaints with `vision notes --unread`.
---

# vision

You ship UI that nobody looks at. The human trusts the code and never walks the page, so a
clipped button or a modal that renders behind the overlay reaches production unseen.

vision fixes the looking, not the building. You drive the browser into the state worth seeing,
press the shutter, and keep working. The human reviews a queue on their own clock, and their
verdicts come back to you as text.

## Take the picture

Get the page into the exact state first, with PinchTab or whatever else you use. vision never
navigates, never clicks, never seeds, never logs in. Then:

```bash
vision snap checkout/empty-cart --as mobile-dark
```

That is the whole surface for a still. The shot is filed, compared against what the human last
approved, and pushed live to the gallery. If it is byte-identical to the approved baseline it is
archived silently and never bothers anyone.

Snap after the state is settled, not while something is still loading. `pinchtab capture` waits
for stability; do not race it.

To review one component rather than the page, clip to it: `vision snap wallet/balance-card
--selector '[data-testid=balance]'`. An element shot is its own picture and never diffs
against a viewport shot of the same key, so give it its own key or variant.

Snaps record your session automatically from the first non-empty `VISION_SESSION_ID`,
`CLAUDE_CODE_SESSION_ID`, or `CODEX_THREAD_ID`. An empty or `about:blank` tab is refused: point
`PINCHTAB_SERVER` at your own instance and navigate first. `vision snap` captures the browser;
redirecting a PNG into stdin does not supply a screenshot.

## Record a flow

A still cannot show motion or order: a toast that appears and leaves, a transition, a flow
whose bug is in the sequence. Record it with PinchTab and hand the file to vision:

```bash
pinchtab record start /tmp/pay-flow.mp4 --fps 10
# drive the flow
pinchtab record stop
vision add checkout/pay-flow /tmp/pay-flow.mp4 --as desktop-dark
```

`vision add` takes mp4 or webm up to 15 MB and refuses a PNG: a still comes from `vision snap`.
A recording is never pixel diffed. A byte-identical one is archived silently like any shot;
any other reaches the human, who compares it by playing the approved recording at the same
moment. Keep a recording short and about one thing, because the human watches all of it.

## Keys and variants

A key is `<feature>/<slug>`, the same shape as a spec's requirement slug, so a screenshot and
the sentence it is meant to satisfy can find each other. Use the real slug when the repo has one.

A `#n` suffix marks a step in a flow, and the gallery lays those out as a filmstrip:

```bash
vision snap checkout/happy-path#1 --as desktop-light   # cart
vision snap checkout/happy-path#2 --as desktop-light   # payment
vision snap checkout/happy-path#3 --as desktop-light   # confirmation
```

`--as` labels the condition you chose: `mobile-dark`, `desktop-light`, `loading`, `error`,
`long-content`. Each key and variant pair carries its own baseline.

**Keep a variant label meaning the same thing every time.** If `mobile-dark` is 375x812 today and
390x844 tomorrow, every diff under that label is noise, the human stops trusting the queue, and
the tool dies. vision refuses to diff across mismatched conditions and will tell you when you
have drifted.

**One capture size per `vp` bucket, and these are the sizes.** `vp=mobile` is every width under
600, so a 360 shot and a 430 shot encode to the same variant, claim the same baseline, and then
refuse to diff against each other. Pick the size from this table and do not improvise a new one:

| `vp` | capture | why this width |
|---|---|---|
| `mobile` | 360x700 | narrowest width still in real use, and the common Android one. Every current iPhone is 375 to 440, so a layout that survives 360 survives all of them. Breaks come from too narrow, never too wide. |
| `tablet` | 820x700 | iPad Air and iPad Pro 11 portrait, the middle of the 744 to 834 tablet cluster. |
| `desktop` | 1440x700 | common laptop. Avoid 1024: it is an iPad Pro 12.9 portrait, an iPad landscape, and Tailwind's `lg` edge all at once, so it sits exactly where layouts change. |

Two things to know about that table before you blame the page:

The height is 700 so every recorded baseline keeps one size, which means a phone shot shows the
top 700 px of the page, not a real phone's 844. Anything below that fold is unreviewed, and
shooting it means a second key, not a taller viewport. The real browser window does not limit
any of these sizes: PinchTab's carry build captures the emulated viewport itself, so a viewport
larger than the browser window still captures fully. An older PinchTab returns the window
surface instead, and vision refuses that snap and names `scripts/pinchtab-carry`.

Shooting two phone widths needs a second axis, not a second width. `--dim vp=mobile` cannot tell
them apart, so use `--dim case=narrow` alongside it or the two shots will fight over one baseline.

Shoot the states that actually break, not just the happy one: empty, loading, error, and content
long enough to overflow. Those are where generated UI fails, and a single desktop screenshot of
the ideal case hides all of them.

## Read the verdicts

```bash
vision notes --unread
```

Returns what the human said since you last looked, and advances the cursor. `ok` means it stands
and is now the baseline. `flag` always carries a note explaining what is wrong. Fix flagged items
before moving on, and re-snap the same key so the queue closes.

When sessions share a repo, use `vision notes --session <id> --unread` with the same session id
resolved above. It returns verdicts whose digest belongs to your thread's snaps and advances
that thread's cursor. `--since` and `--flagged` also work with `--session`. Identical content captured
by two sessions shares its verdict. Without `--session`, the cursor stays project-wide.
With `--session`, notes and status cover every project your thread snapped in, not only the
folder you run them from: each note carries its `project`, and `openFlags` is the sum, split
in `openFlagsByProject` when more than one project has open flags.
`vision status --session <id> --json` reports your thread's `pending` and `openFlags` counts
and includes the requested session id. Use `vision notes --session <id> --open` after context
loss to recover the latest open flag per key and variant without reading or moving a cursor.
`--open` requires `--session` and excludes `--unread` and `--since`. Only a later re-snap of
the same key and variant on your thread closes a flag, regardless of digest.

## Carry a thread across a handoff

Run `vision session thread` and put `vision-thread: <thread>` in your handoff. The successor
runs `vision session join <thread>` in the same project before taking snaps or reading notes.
A current session id
from the environment is required; `vision session thread --json` includes its thread and
that thread's snap count.

A session defaults to its own thread until it joins another. `notes --session <id>` and
`status --session <id>` follow the thread, including old snaps without a thread field.
The unread cursor follows too: two live sessions deliberately on one thread share one cursor.
Joining does not move existing snaps between threads.

The daemon sweeps session mappings and thread cursors unused for 30 days at startup and every
24 hours. Notes/status refresh mapping mtimes; unread reads refresh cursors. The sweep never
touches ledgers, the project cursor, shots or baselines. Missing thread cursors replay from 0;
open flags remain independent of cursor delivery.

## Wait for the verdict without blocking

```bash
vision notes --wait 30m        # run it in the background; it exits when the human answers
```

It returns as soon as a verdict lands on your thread, prints it like `--unread`, and exits
1 with `no new verdicts after 30m` if nobody answered. Background it and keep working; its
exit is what tells you the review is in. It shares the unread cursor with `--unread
--session`, so a verdict is delivered once, by whichever reads first. The ceiling is 24h.

The human can mark the picture instead of writing one note. Each mark comes back as its own
line naming the element under it, with a tone:

```text
flag wallet/top-up@desktop: [1] issue on button "Withdraw": too close to the edge
    [2] question at 120,40: is this the final copy?
    [3] praise (every step) on heading "Wallet": keep this spacing
```

`issue` asks for a change, `question` asks you to answer before changing anything, `praise`
says leave it. `(every step)` means the note applies to every step of that flow, not only
the one it was written on. With `--json`, the same marks are in `regions` with pixel
coordinates.

On a recording each mark also names its moment, `[1] issue 0:01.3 at 40,300: box should be
red`, and `regions` carries it as `t`, in seconds.

## Re-snap freely, withdraw what you abandoned

A new snap of the same key and variant replaces your older pending one: the human only ever
reviews the latest. Iterate without cleaning up.

A key you abandoned (renamed, or shot by mistake) does not get replaced, so withdraw it:

```bash
vision discard storefront/category-icon-sample --dim scheme=light --dim vp=desktop
```

`--dim` matches part of a variant, so you need not know the dims a snap added on its own
(`scheme`, `vp`). If two pending variants match, it refuses and lists them; pick one with
`--as`. A miss names what is open for that key on your thread. It withdraws only your own
thread's shots that nobody has judged yet, never approves, never moves a baseline, and is
recorded permanently.

When the page itself is gone (deleted, redirected, a rejected experiment), its flags can never
be fixed by a re-snap. Retire the key instead of faking a page to re-snap:

```bash
vision retire 'site/hero-lab-*' --reason "Pages deleted: lab variants lost to the v3 hero"
```

It retires every matching key on your thread, all variants unless `--as` or `--dim` narrows
it, whether or not anything is still open: open flags and pending shots close, and the key's
baseline and shot files are deleted from disk. Retiring it again changes nothing. The reason
is required and kept in the ledger: say what happened to the page, not what you did. A later
snap of the key starts fresh, with no baseline.

Retire only a key whose page no longer exists. A flag on a page that still exists is the
human asking for a fix: fix it and re-snap. Retiring it to clear the queue hides feedback,
which rule 3 forbids.

## Rules

1. Never block a turn waiting for the human to review. Snap and keep going.
2. Never mark your own work visually approved. The only thing that approves a shot is a human
   pressing ok in the gallery. Do not infer approval from silence.
3. Never delete or rewrite shots, notes, or baselines to make a queue look clean. `discard`
   is for keys you abandoned, never for a shot you would rather the human did not see.
4. If `vision snap` reports no daemon, say so and name `vision on`. Do not silently skip the
   capture and claim the UI was checked.
5. A screenshot proves a render happened, not that the interface is good. Do not cite one as
   evidence that a requirement is satisfied.
