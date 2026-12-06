# Contributing to vision

Read [AGENTS.md](AGENTS.md) first. Changes must serve vision's single purpose: taking a picture
of what was built, keeping it honestly, and putting it in front of a human.

The Go module is in `cli/`, standard library only. Keep the camera a camera: no navigation, no
click scripting, no data seeding, no authentication, no dev-server lifecycle, and no model
verdict stored as approval. Those belong to the agent driving the browser, and every one of them
that lands here makes vision worse at the one thing it does.

Before completion run:

```bash
cd cli
gofmt -l .
go vet ./...
go test ./... -count=1
cd ..
git diff --check
scripts/check-comments.sh origin/main
```

A change to `cli/internal/capture` also runs the live PinchTab contract test against your own
instance (`eval "$(pt claim --allow-domain 127.0.0.1)" && VISION_LIVE_PINCHTAB=1 go test
./internal/capture -run Live -count=1` from `cli/`). CI has no PinchTab, so it skips there.

New Go comments are refused unless they are a file header, a directive, a constraint we cannot
change with a link to it, or a ponytail shortcut marker
(`shortcut: <the limit>, <when to upgrade>`). Say what with names, types and tests; put why in the commit
message.

Add focused tests for new behavior. Do not add repo-local state or `vision` entries to
`.gitignore`; tests use `VISION_STATE_HOME`.

Two rules that are not negotiable, because they are the point: nothing rewrites or deletes a line of
the ledgers (`index.jsonl`, `notes.jsonl`, `withdrawn.jsonl`), and no approve-all shortcut is
ever added to the gallery. Shot and baseline files are reclaimed only once nothing needs them.
