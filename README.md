# vision

> You drive the browser. vision takes the picture, keeps the film, and shows the human.

[![License: MIT](https://img.shields.io/badge/license-MIT-black)](LICENSE)
[![Site](https://img.shields.io/badge/site-vision.area--51.cloud-4338ca)](https://vision.area-51.cloud)
[![Ko-fi](https://img.shields.io/badge/Ko--fi-support-ff5e5b?logo=kofi&logoColor=white)](https://ko-fi.com/3li7alaki)

Your agent writes a screen, says it looks good, and commits. Nobody opened it. The code compiles,
the tests pass, and the primary button is sitting under the fold on a phone. You find out when a
user tells you, or you never find out.

The fix is not more automation. It is one human glance at the right moment, and the reason that
glance never happens is friction: start the app, find the route, log in, get the data into the
right shape, resize, look. vision removes every step except looking.

## Install

```bash
curl -fsSL https://raw.githubusercontent.com/3li7alaki/vision/main/install.sh | sh
vision on
```

One self-contained binary, no runtime dependencies, no root. Re-run the same line to update.
Capture is done through [PinchTab](https://pinchtab.com), which vision expects on your PATH.

## What a run looks like

The agent already has the browser open, so it puts the page in the state it wants and presses the
shutter:

```bash
pinchtab nav http://localhost:3000/checkout
pinchtab click "Empty the cart"
vision snap checkout/empty-cart --as mobile-dark
```

```text
✓ checkout/empty-cart@mobile-dark  changed  →  http://vision.test:4747
```

Then it keeps working. Nothing blocks.

Snaps record the agent session automatically: `VISION_SESSION_ID` overrides
`CLAUDE_CODE_SESSION_ID`, then `CODEX_THREAD_ID`. An empty or `about:blank` tab is refused;
point `PINCHTAB_SERVER` at your own instance and navigate first. Piping a PNG into `vision snap`
does not supply a screenshot.

You open that URL whenever you feel like it and get one card at a time, only for shots that
actually changed since you last approved something:

```text
  shop · feat/checkout · checkout/empty-cart @mobile-dark            3 of 7

        [ the screenshot ]

  [ok]  [flag]                                              j/k to move
```

`ok` accepts it and makes it the new baseline. `flag` needs a note. Later, in the session, the
agent reads what you said:

```bash
$ vision notes --unread
checkout/empty-cart @mobile-dark   flag   "CTA under the fold on 375"
settings/danger-zone @desktop      ok     "fine, but the spacing is tight"
```

It fixes the first, re-snaps, and the card closes.

## Commands

```bash
vision snap <key> [--as <variant>] [--note <text>]   take the picture
vision add <key> <file> [--as <variant>]           queue a recording or file
vision discard <key> [--as <variant> | --dim k=v...] [--json]     withdraw pending shots
vision retire <key|glob> [--as <variant> | --dim k=v...] --reason <text> [--json]
vision notes [--unread | --since <duration> | --open | --wait <duration>] [--flagged] [--session <id>]
vision status [--session <id>] [--json]            count pending reviews
vision on | off                                  the daemon
vision session join <thread>                     continue a handoff
vision session thread [--json]                    show current thread
vision --version                                  print the version
```

A key is `<feature>/<slug>`, the same shape as a spec's
requirement slug. A `#n` suffix marks a step
in a flow and the gallery lays those out as a filmstrip.

Use `vision notes --session <id> --unread` to read verdicts for your session's thread with its
own cursor, and `vision status --session <id> --json` for its `pending` and `openFlags` counts. Use the
same id resolved above. Without `--session`, notes keep the shared project cursor and status
keeps the project-wide count. A verdict for identical content captured by two sessions belongs
to both.

With `--session`, notes and status read every project where that session's thread has snaps,
plus the folder you run them from, so a verdict on work snapped in another repo still arrives.
Each project keeps its own cursor. JSON notes carry a `project` name, text lines start with it
when the notes span more than one project, and status adds `openFlagsByProject` when more than
one project has open flags.
Two projects with one name are told apart as `name (id8)`, the first 8 characters of their id.
A project that cannot be read is named on stderr while the others still print, so a verdict
whose cursor advanced is always delivered; the command fails only when no project could be read.

`vision notes --session <id> --open` returns the latest open flag per key and variant without
reading or advancing any cursor. It requires `--session` and cannot combine with `--unread`
or `--since`. Re-snapping the same key and variant on that thread closes the flag, even with
an unchanged digest; reading it does not.

Use `vision retire 'site/hero-lab-*' --reason 'Pages deleted'` for keys whose page no longer
exists. It closes open flags and pending shots on the current thread, across all variants
unless `--as` selects one. The reason is recorded permanently. A later snap of the key opens
normally. A retired key's baseline and shots are deleted from disk; the ledger keeps one line per shot.
Retire also works when a key has nothing open; retiring it again changes nothing.

`vision discard <key> --dim locale=x --dim vp=desktop` matches a subset of stored dimensions
and requires exactly one pending variant on this thread.
`vision retire <key|glob> --dim locale=x --reason 'Pages deleted'` covers every variant
containing those dimensions on this thread.
When discard misses, its error lists up to 10 sorted open entries for that key on this thread,
labelled `(pending)` or `(flag)`, then `and N more` if needed.

## Threads and handoffs

Each session starts on its own thread. Before a handoff, run `vision session thread` and
include `vision-thread: <thread>` in the handoff. The successor runs
`vision session join <thread>` inside the same project before capturing or reading notes.

`--session <id>` on notes and status follows that session's thread, including older snaps
without a thread field. The unread cursor follows the thread too, so a successor sees only
verdicts the predecessor has not read. Two live sessions on one thread share that cursor.
`vision session thread --json` reports the session, thread, and number of snaps on that thread.
Joining requires a current session id and changes no existing snap records.

At startup and every 24 hours, the daemon removes session mappings and thread cursors unused
for 30 days, matching Claude Code's default session retention. Notes/status session reads refresh
mapping mtimes; unread reads refresh cursors. Ledgers, the project cursor, shots and baselines
are untouched by this sweep. A missing thread cursor replays from the start; `--open` remains
independent of cursor delivery.

## The rules it will not bend

- **Unchanged shots never reach you.** Only what actually moved since your last approval enters
  the queue, so the normal case is three cards, not forty.
- **There is no approve-all button.** A queue you can clear without looking is a queue that
  manufactures false confidence, which is the problem this tool exists to solve.
- **A diff is never faked.** If the baseline was 375x812 and this shot is 390x844, vision says
  they are not comparable instead of showing you a screen of red pixels.
- **The ledger is permanent.** Snap and verdict records are append-only. Old judged images and
  expired session state can be reclaimed; no command exists to make a queue look clean.
- **Only you approve.** No model verdict is stored as approval.

## What it is not

- Not a browser driver. That is [PinchTab](https://pinchtab.com), and vision shells out to it.
- Not a completion verdict. vision produces evidence and certifies nothing.
- Not a dev server, a seeder, or a login manager. The agent already knows how to reach the page.

## More

- [AGENTS.md](AGENTS.md) is the contract for agents working on vision.
- [skills/vision/SKILL.md](skills/vision/SKILL.md) is the contract for agents using it.
- [docs/principles.md](docs/principles.md) covers the product boundaries.
- [vision.area-51.cloud](https://vision.area-51.cloud) is the overview, with the rest of the lab
  at [area-51.cloud](https://area-51.cloud).

## Support

vision is free and MIT licensed, and there is no pricing page. If it caught one broken screen
before a user did, that is worth about the price of a coffee.

[![ko-fi](https://ko-fi.com/img/githubbutton_sm.svg)](https://ko-fi.com/3li7alaki)

Need something like this built for your own stack? Commissions are open at
[ko-fi.com/3li7alaki](https://ko-fi.com/3li7alaki).

## License

MIT. See [LICENSE](LICENSE).
